// Package config handles gateway.toml parsing, validation, routing resolution,
// and atomic hot-reload via ConfigManager.
package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"

	"github.com/pelletier/go-toml/v2"
)

// AliasPattern matches valid instance/template/model-alias names: letters,
// digits, ".", "_", "-", with optional single interior spaces.
const AliasPattern = `[A-Za-z0-9_.-]+(?: [A-Za-z0-9_.-]+)*`

const (
	DefaultRetentionDays = 7
	UserAgent            = "shimmer-gateway/1.0"
)

var (
	genericReasoningLevels = []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	aliasRe                = regexp.MustCompile(`^` + AliasPattern + `$`)
	envNameRe              = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Settings is the [settings] table.
type Settings struct {
	DefaultAlias        string   `toml:"default_alias"`
	RequestPlugins      []string `toml:"request_plugins"`
	ResponsePlugins     []string `toml:"response_plugins"`
	LogPayloads         bool     `toml:"log_payloads"`
	UITheme             string   `toml:"ui_theme,omitempty"`
	PricingRefreshHours int      `toml:"pricing_refresh_hours,omitempty"`
}

// Template is a [providers.<name>] definition.
type Template struct {
	Name                  string              `toml:"-"`
	BaseURL               string              `toml:"base_url"`
	APIKeyEnv             string              `toml:"api_key_env"`
	Style                 string              `toml:"style,omitempty"`
	DecisionPath          string              `toml:"decision_path,omitempty"`
	OAuth                 bool                `toml:"oauth,omitempty"`
	Models                []string            `toml:"models"`
	DefaultPlugins        []string            `toml:"plugins,omitempty"`
	ModelReasoningOptions map[string][]string `toml:"model_reasoning_options,omitempty"`
	SessionHeader         string              `toml:"session_header,omitempty"`
	IdentityHeaders       map[string]string   `toml:"identity_headers,omitempty"`
	ModelStyles           map[string]string   `toml:"model_styles,omitempty"`
	Docs                  string              `toml:"docs,omitempty"`
}

// Instance is a concrete [[instances]] account of a template.
type Instance struct {
	Alias          string            `toml:"alias"`
	Template       string            `toml:"template"`
	APIKeyEnv      string            `toml:"api_key_env,omitempty"`
	Models         []string          `toml:"models,omitempty"`
	Plugins        *[]string         `toml:"plugins,omitempty"` // nil = inherit settings; empty = off
	ModelAliases   map[string]string `toml:"model_aliases,omitempty"`
	ModelReasoning map[string]string `toml:"model_reasoning,omitempty"`
	Disabled       bool              `toml:"disabled,omitempty"`
	Priority       int               `toml:"priority,omitempty"` // lower positive wins; 0 = unset
	Capture        *bool             `toml:"capture,omitempty"`  // nil = true
}

// Config is a parsed and validated gateway.toml.
type Config struct {
	ListenAddrs   []string
	Store         string
	RetentionDays int
	Settings      Settings
	Templates     map[string]*Template
	Instances     []*Instance
	Plugins       map[string]map[string]any

	userTemplates    map[string]bool
	instancesByAlias map[string]*Instance
}

func (c *Config) MarkUserTemplate(name string) {
	if c.userTemplates == nil {
		c.userTemplates = map[string]bool{}
	}
	c.userTemplates[name] = true
}

// Clone returns a deep copy safe to mutate before a ConfigManager.Swap.
func (c *Config) Clone() *Config {
	settings := c.Settings
	if c.Settings.RequestPlugins != nil {
		settings.RequestPlugins = append([]string{}, c.Settings.RequestPlugins...)
	}
	if c.Settings.ResponsePlugins != nil {
		settings.ResponsePlugins = append([]string{}, c.Settings.ResponsePlugins...)
	}
	out := &Config{
		ListenAddrs:   append([]string{}, c.ListenAddrs...),
		Store:         c.Store,
		RetentionDays: c.RetentionDays,
		Settings:      settings,
		Templates:     make(map[string]*Template, len(c.Templates)),
		Instances:     make([]*Instance, len(c.Instances)),
		userTemplates: maps.Clone(c.userTemplates),
	}
	if c.Plugins != nil {
		out.Plugins = make(map[string]map[string]any, len(c.Plugins))
		for k, v := range c.Plugins {
			out.Plugins[k] = maps.Clone(v)
		}
	}
	for name, t := range c.Templates {
		tc := *t
		if t.Models != nil {
			tc.Models = append([]string{}, t.Models...)
		}
		if t.DefaultPlugins != nil {
			tc.DefaultPlugins = append([]string{}, t.DefaultPlugins...)
		}
		if t.ModelReasoningOptions != nil {
			tc.ModelReasoningOptions = make(map[string][]string, len(t.ModelReasoningOptions))
			for k, v := range t.ModelReasoningOptions {
				tc.ModelReasoningOptions[k] = append([]string{}, v...)
			}
		}
		tc.IdentityHeaders = maps.Clone(t.IdentityHeaders)
		tc.ModelStyles = maps.Clone(t.ModelStyles)
		out.Templates[name] = &tc
	}
	for i, inst := range c.Instances {
		ic := *inst
		if inst.Models != nil {
			ic.Models = append([]string{}, inst.Models...)
		}
		if inst.Plugins != nil {
			cp := append([]string{}, (*inst.Plugins)...)
			ic.Plugins = &cp
		}
		if inst.Capture != nil {
			v := *inst.Capture
			ic.Capture = &v
		}
		ic.ModelAliases = maps.Clone(inst.ModelAliases)
		ic.ModelReasoning = maps.Clone(inst.ModelReasoning)
		out.Instances[i] = &ic
	}
	out.index()
	return out
}

func (inst *Instance) EffectiveModels(c *Config) []string {
	if len(inst.Models) > 0 {
		return inst.Models
	}
	if t, ok := c.Templates[inst.Template]; ok {
		return t.Models
	}
	return nil
}

func (inst *Instance) EffectiveAPIKeyEnv(c *Config) string {
	if inst.APIKeyEnv != "" {
		return inst.APIKeyEnv
	}
	if t, ok := c.Templates[inst.Template]; ok {
		return t.APIKeyEnv
	}
	return ""
}

func (inst *Instance) EffectivePlugins(c *Config) (request, response []string) {
	if inst.Plugins != nil {
		return *inst.Plugins, *inst.Plugins
	}
	return c.Settings.RequestPlugins, c.Settings.ResponsePlugins
}

func (c *Config) PluginConfig(name string) map[string]any {
	if c.Plugins == nil {
		return nil
	}
	return c.Plugins[name]
}

func (c *Config) AliasList() []string {
	out := make([]string, 0, len(c.Instances))
	for _, inst := range c.Instances {
		if !inst.Disabled {
			out = append(out, inst.Alias)
		}
	}
	return out
}

func (c *Config) Instance(alias string) (*Instance, bool) {
	inst, ok := c.instancesByAlias[alias]
	return inst, ok
}

func (t *Template) ReasoningOptions(model string) ([]string, bool) {
	if t == nil || t.ModelReasoningOptions == nil {
		return nil, false
	}
	options, ok := t.ModelReasoningOptions[model]
	return options, ok
}

func (inst *Instance) EffectiveReasoning(modelKey string) string {
	if inst.ModelReasoning == nil {
		return ""
	}
	r := inst.ModelReasoning[modelKey]
	if r == "default" {
		return ""
	}
	return r
}

func (c *Config) Addrs() []string {
	if len(c.ListenAddrs) > 0 {
		return c.ListenAddrs
	}
	return []string{"127.0.0.1:8787"}
}

func (c *Config) index() {
	if len(c.Instances) == 0 {
		c.instancesByAlias = nil
		return
	}
	c.instancesByAlias = make(map[string]*Instance, len(c.Instances))
	for _, inst := range c.Instances {
		c.instancesByAlias[inst.Alias] = inst
	}
}

type rawConfig struct {
	ListenAddrs   []string                  `toml:"listen_addrs"`
	Listen        string                    `toml:"listen"`
	Store         string                    `toml:"store"`
	RetentionDays *int                      `toml:"retention_days"`
	Settings      Settings                  `toml:"settings"`
	Providers     map[string]Template       `toml:"providers"`
	Instances     []Instance                `toml:"instances"`
	Plugins       map[string]map[string]any `toml:"plugins"`
}

func Parse(data []byte) (*Config, error) {
	var raw rawConfig
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse gateway.toml: %w", err)
	}
	return fromRaw(&raw)
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

func fromRaw(raw *rawConfig) (*Config, error) {
	templates := builtinTemplates()
	for name, t := range raw.Providers {
		templates[name] = t
	}
	tmap := make(map[string]*Template, len(templates))
	for name, t := range templates {
		t.Name = name
		tmap[name] = &t
	}
	cfg := &Config{
		ListenAddrs:   append([]string{}, raw.ListenAddrs...),
		Store:         raw.Store,
		RetentionDays: DefaultRetentionDays,
		Settings:      raw.Settings,
		Templates:     tmap,
		Instances:     make([]*Instance, len(raw.Instances)),
		Plugins:       raw.Plugins,
		userTemplates: make(map[string]bool, len(raw.Providers)),
	}
	if raw.RetentionDays != nil {
		cfg.RetentionDays = *raw.RetentionDays
	}
	if len(raw.ListenAddrs) == 0 && raw.Listen != "" {
		cfg.ListenAddrs = []string{raw.Listen}
	}
	if len(raw.ListenAddrs) > 0 && raw.Listen != "" {
		return nil, fmt.Errorf("set listen_addrs or listen, not both")
	}
	if len(cfg.ListenAddrs) == 0 {
		cfg.ListenAddrs = []string{"127.0.0.1:8787"}
	}
	for name := range raw.Providers {
		cfg.userTemplates[name] = true
	}
	for i := range raw.Instances {
		cfg.Instances[i] = &raw.Instances[i]
	}
	if err := Validate(cfg); err != nil {
		return nil, err
	}
	cfg.index()
	return cfg, nil
}

func (c *Config) toRaw() *rawConfig {
	retention := c.RetentionDays
	raw := &rawConfig{
		ListenAddrs:   append([]string{}, c.ListenAddrs...),
		Store:         c.Store,
		RetentionDays: &retention,
		Settings:      c.Settings,
		Instances:     make([]Instance, len(c.Instances)),
		Plugins:       c.Plugins,
	}
	for name, t := range c.Templates {
		if c.userTemplates[name] {
			if raw.Providers == nil {
				raw.Providers = map[string]Template{}
			}
			raw.Providers[name] = *t
		}
	}
	for i, inst := range c.Instances {
		ic := *inst
		if ic.Plugins == nil {
			if t, ok := c.Templates[inst.Template]; ok && t.DefaultPlugins != nil {
				seed := append([]string{}, t.DefaultPlugins...)
				ic.Plugins = &seed
			}
		}
		raw.Instances[i] = ic
	}
	return raw
}

func Marshal(c *Config) ([]byte, error) {
	return toml.Marshal(c.toRaw())
}

// WriteFile atomically persists c to path (temp file + fsync + chmod 0600 + rename).
func WriteFile(path string, c *Config) error {
	data, err := Marshal(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gateway.toml-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			os.Remove(tmpName) //nolint:errcheck
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	tmpName = ""
	return nil
}
