package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/amirzamli/shimmer-llmgateway/internal/plugins"
)

// ValidationError reports config problems found by Validate.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "invalid config: " + strings.Join(e.Problems, "; ")
}

// IsValidationError reports whether err is a config validation failure.
func IsValidationError(err error) bool {
	var ve *ValidationError
	return errors.As(err, &ve)
}

// ValidateBaseURL checks that baseURL is an absolute http(s) URL with a host.
func ValidateBaseURL(baseURL string) error {
	if baseURL == "" {
		return errors.New("base_url is required")
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return fmt.Errorf("invalid base_url: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("base_url %q must use scheme http or https", baseURL)
	}
	if u.Host == "" {
		return fmt.Errorf("base_url %q must include a host", baseURL)
	}
	return nil
}

// Validate enforces alias rules and config invariants, auto-naming instances
// with empty aliases in place.
func Validate(c *Config) error {
	var problems []string

	for name, t := range c.Templates {
		if t.Name == "" {
			t.Name = name
		}
		if !aliasRe.MatchString(name) {
			problems = append(problems, fmt.Sprintf("template name %q must match %s", name, AliasPattern))
		}
		if t.Style != "" && !isValidStyle(t.Style) {
			problems = append(problems, fmt.Sprintf("template %q: style must be openai, anthropic, responses, systemone, decisions, or empty", name))
		}
		if t.DecisionPath != "" {
			u, err := url.Parse(t.DecisionPath)
			if err != nil || !strings.HasPrefix(t.DecisionPath, "/") || strings.HasPrefix(t.DecisionPath, "//") || u.IsAbs() || u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
				problems = append(problems, fmt.Sprintf("template %q: decision_path must be an absolute path without host, query, or fragment", name))
			}
			if t.OAuth {
				problems = append(problems, fmt.Sprintf("template %q: oauth does not support decisions", name))
			}
		}
		for model, style := range t.ModelStyles {
			if model == "" {
				problems = append(problems, fmt.Sprintf("template %q: model_styles contains an empty model key", name))
				continue
			}
			if !isValidStyle(style) {
				problems = append(problems, fmt.Sprintf("template %q: model_styles for model %q must be openai, anthropic, responses, systemone, or decisions", name, model))
			}
		}
		if !IsCustomTemplatePlaceholder(name) {
			if err := ValidateBaseURL(t.BaseURL); err != nil {
				problems = append(problems, fmt.Sprintf("template %q: %v", name, err))
			}
		}
		if t.OAuth {
			if t.BaseURL != ChatGPTCodexBaseURL {
				problems = append(problems, fmt.Sprintf("template %q: oauth templates must use the fixed ChatGPT Codex base_url %q", name, ChatGPTCodexBaseURL))
			}
			if t.Style != StyleResponses {
				problems = append(problems, fmt.Sprintf("template %q: oauth templates must use style %q", name, StyleResponses))
			}
			if t.SessionHeader != ChatGPTCodexSessionHeader {
				problems = append(problems, fmt.Sprintf("template %q: oauth templates must use session_header %q", name, ChatGPTCodexSessionHeader))
			}
			if t.APIKeyEnv != "" {
				problems = append(problems, fmt.Sprintf("template %q: oauth templates cannot set api_key_env", name))
			}
			for model, style := range t.ModelStyles {
				if style != StyleResponses {
					problems = append(problems, fmt.Sprintf("template %q: oauth model_styles for %q must use style %q", name, model, StyleResponses))
				}
			}
		}
		for hname, hvalue := range t.IdentityHeaders {
			if hname == "" {
				problems = append(problems, fmt.Sprintf("template %q: identity_headers contains an empty header name", name))
			}
			if strings.ContainsAny(hname, "\r\n") || strings.ContainsAny(hvalue, "\r\n") {
				problems = append(problems, fmt.Sprintf("template %q: identity header %q must not contain CR/LF", name, hname))
			}
		}
	}

	for i, inst := range c.Instances {
		if _, ok := c.Templates[inst.Template]; !ok {
			problems = append(problems, fmt.Sprintf("instance %d: unknown template %q", i+1, inst.Template))
		}
		if IsCustomTemplatePlaceholder(inst.Template) {
			problems = append(problems, fmt.Sprintf("instance %d: template %q is a placeholder — an endpoint URL must be provided so it resolves to a concrete custom template", i+1, inst.Template))
		}
	}

	used := make(map[string]bool, len(c.Instances))
	for _, inst := range c.Instances {
		if inst.Alias != "" {
			if used[inst.Alias] {
				problems = append(problems, fmt.Sprintf("duplicate alias %q", inst.Alias))
			}
			used[inst.Alias] = true
		}
	}
	for _, inst := range c.Instances {
		if inst.Alias != "" {
			continue
		}
		base := inst.Template
		if t, ok := c.Templates[inst.Template]; ok {
			base = t.Name
		}
		name := base
		for i := 2; used[name]; i++ {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		inst.Alias = name
		used[name] = true
	}

	for _, inst := range c.Instances {
		if !aliasRe.MatchString(inst.Alias) {
			problems = append(problems, fmt.Sprintf("alias %q must match %s", inst.Alias, AliasPattern))
		}
		if inst.Priority < 0 {
			problems = append(problems, fmt.Sprintf("instance %q: priority must be >= 0", inst.Alias))
		}
		if inst.APIKeyEnv != "" && !envNameRe.MatchString(inst.APIKeyEnv) {
			problems = append(problems, fmt.Sprintf("instance %q: invalid api_key_env %q", inst.Alias, inst.APIKeyEnv))
		}
		for key, value := range inst.ModelAliases {
			if !aliasRe.MatchString(key) {
				problems = append(problems, fmt.Sprintf("instance %q: model alias key %q must match %s", inst.Alias, key, AliasPattern))
			}
			if value == "" {
				problems = append(problems, fmt.Sprintf("instance %q: model alias %q has an empty model value", inst.Alias, key))
			}
		}
		for key, value := range inst.ModelReasoning {
			if !aliasRe.MatchString(key) {
				problems = append(problems, fmt.Sprintf("instance %q: model reasoning key %q must match %s", inst.Alias, key, AliasPattern))
			}
			var advertised []string
			advertisedKnown := false
			if t, ok := c.Templates[inst.Template]; ok {
				model := key
				if mapped, ok := inst.ModelAliases[key]; ok {
					model = mapped
				}
				advertised, advertisedKnown = t.ReasoningOptions(model)
			}
			valid := false
			switch value {
			case "", "default":
				valid = true
			case "none":
				valid = !advertisedKnown || slices.Contains(advertised, value)
			default:
				if advertisedKnown {
					valid = slices.Contains(advertised, value)
				} else {
					valid = slices.Contains(genericReasoningLevels, value)
				}
			}
			if !valid {
				if advertisedKnown {
					problems = append(problems, fmt.Sprintf("instance %q: model reasoning for %q has invalid value %q (must be one of: %s)", inst.Alias, key, value, strings.Join(advertised, ", ")))
				} else {
					problems = append(problems, fmt.Sprintf("instance %q: model reasoning for %q has invalid value %q (must be one of: default, none, minimal, low, medium, high, xhigh, max, or a value advertised by the model)", inst.Alias, key, value))
				}
			}
		}
	}

	switch c.Settings.UITheme {
	case "", "dark", "light":
	default:
		problems = append(problems, fmt.Sprintf("settings.ui_theme %q must be \"dark\" or \"light\"", c.Settings.UITheme))
	}

	known := plugins.Known()
	checkPlugins := func(list []string, where string) {
		for _, name := range list {
			if !slices.Contains(known, name) {
				problems = append(problems, fmt.Sprintf("%s: unknown plugin %q; available plugins: %s", where, name, strings.Join(known, ", ")))
			}
		}
	}
	checkPlugins(c.Settings.RequestPlugins, "settings.request_plugins")
	checkPlugins(c.Settings.ResponsePlugins, "settings.response_plugins")
	for _, inst := range c.Instances {
		if inst.Plugins != nil {
			checkPlugins(*inst.Plugins, fmt.Sprintf("instance %q plugins", inst.Alias))
		}
		if t, ok := c.Templates[inst.Template]; ok && t.OAuth && inst.APIKeyEnv != "" {
			problems = append(problems, fmt.Sprintf("instance %q: oauth instances cannot set api_key_env", inst.Alias))
		}
	}
	for name, t := range c.Templates {
		if t.DefaultPlugins != nil {
			checkPlugins(t.DefaultPlugins, fmt.Sprintf("template %q plugins", name))
		}
	}

	if len(problems) > 0 {
		return &ValidationError{Problems: problems}
	}
	return nil
}

func isValidStyle(style string) bool {
	return style == StyleOpenAI || style == StyleAnthropic || style == StyleResponses || IsDecisionStyle(style)
}
