package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ErrBlocked is wrapped by plugins that refuse a request outright; the gateway
// maps it to HTTP 400 BLOCKED before forwarding anything upstream.
var ErrBlocked = errors.New("blocked")

const (
	simpleRedactDefaultMarker = "[REDACTED]"
	simpleRedactMaxNeedles    = 2000
)

// SimpleRedactConfig is the optional [plugins.simple-redact] TOML table.
type SimpleRedactConfig struct {
	Strings []string `json:"strings"`
	OnMatch string   `json:"on_match"`
	Marker  string   `json:"marker"`
}

type simpleNeedle struct {
	text   string
	source string
}

func buildSimpleRedactNeedles(cfg SimpleRedactConfig) ([]simpleNeedle, error) {
	seen := make(map[string]bool, len(cfg.Strings))
	var out []simpleNeedle
	for i, s := range cfg.Strings {
		if strings.TrimSpace(s) == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, simpleNeedle{text: s, source: fmt.Sprintf("string entry %d", i+1)})
	}
	if len(out) > simpleRedactMaxNeedles {
		return nil, fmt.Errorf("simple-redact: %d matchers exceeds the %d cap", len(out), simpleRedactMaxNeedles)
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].text) > len(out[j].text) })
	return out, nil
}

// simpleRedact is a literal-string request filter (redact or block mode).
type simpleRedact struct {
	needles []simpleNeedle
	marker  string
	block   bool
}

var (
	_ Plugin      = (*simpleRedact)(nil)
	_ RequestOnly = (*simpleRedact)(nil)
)

func init() {
	Register("simple-redact", func(o Options) (Plugin, error) {
		var cfg SimpleRedactConfig
		if o.Config != nil {
			b, err := json.Marshal(o.Config)
			if err != nil {
				return nil, fmt.Errorf("plugins: simple-redact config: %w", err)
			}
			if err := json.Unmarshal(b, &cfg); err != nil {
				return nil, fmt.Errorf("plugins: simple-redact config: %w", err)
			}
		}
		return NewSimpleRedact(cfg)
	})
	registerInfo(Info{
		Name:         "simple-redact",
		Kind:         "transform",
		Source:       "built-in",
		Configurable: true,
		Description:  "Removes exact literal strings from outbound requests (gateway -> provider). In redact mode, matches are replaced with the marker (default [REDACTED]); in block mode, matching requests are refused with HTTP 400 BLOCKED before reaching the provider. Request-only: streaming stays live.",
		ConfigFields: []ConfigField{
			{
				Name:        "strings",
				Kind:        "string_list",
				Description: "Exact case-sensitive substrings to strip or block at any JSON depth. Blank lines are ignored.",
			},
			{
				Name:        "on_match",
				Kind:        "select",
				Options:     []string{"redact", "block"},
				Description: "redact (default): replace matches with the marker and forward. block: refuse the request with HTTP 400 BLOCKED.",
			},
			{
				Name:        "marker",
				Kind:        "string",
				Description: "Replacement text in redact mode (default [REDACTED]).",
				Defaults:    []string{simpleRedactDefaultMarker},
			},
		},
	})
}

func NewSimpleRedact(cfg SimpleRedactConfig) (Plugin, error) {
	block := false
	switch cfg.OnMatch {
	case "", "redact":
	case "block":
		block = true
	default:
		return nil, fmt.Errorf("simple-redact: on_match must be \"redact\" or \"block\", got %q", cfg.OnMatch)
	}
	marker := cfg.Marker
	if marker == "" {
		marker = simpleRedactDefaultMarker
	}
	needles, err := buildSimpleRedactNeedles(cfg)
	if err != nil {
		return nil, err
	}
	return &simpleRedact{needles: needles, marker: marker, block: block}, nil
}

func (p *simpleRedact) Name() string      { return "simple-redact" }
func (p *simpleRedact) RequestOnly() bool { return true }

func (p *simpleRedact) FilterRequest(ctx context.Context, req *Request) error {
	if len(req.Body) == 0 || len(p.needles) == 0 || !json.Valid(req.Body) {
		return nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(req.Body))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	out, changed, err := p.transform(v)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	filtered, err := json.Marshal(out)
	if err != nil {
		return err
	}
	req.Body = filtered
	return nil
}

func (p *simpleRedact) FilterResponse(ctx context.Context, resp *Response) error { return nil }

func (p *simpleRedact) transform(v any) (any, bool, error) {
	switch t := v.(type) {
	case string:
		return p.transformString(t)
	case []any:
		changed := false
		out := make([]any, len(t))
		for i, e := range t {
			nv, ch, err := p.transform(e)
			if err != nil {
				return nil, false, err
			}
			out[i], changed = nv, changed || ch
		}
		if !changed {
			return v, false, nil
		}
		return out, true, nil
	case map[string]any:
		changed := false
		out := make(map[string]any, len(t))
		for k, val := range t {
			nv, ch, err := p.transform(val)
			if err != nil {
				return nil, false, err
			}
			out[k], changed = nv, changed || ch
		}
		if !changed {
			return v, false, nil
		}
		return out, true, nil
	default:
		return v, false, nil
	}
}

func (p *simpleRedact) transformString(t string) (string, bool, error) {
	if p.block {
		for _, n := range p.needles {
			if strings.Contains(t, n.text) {
				return "", false, fmt.Errorf("%w: request matched %s", ErrBlocked, n.source)
			}
		}
		return t, false, nil
	}
	// Allocate the span table lazily so non-matching strings incur zero allocations.
	var ends []int
	for _, n := range p.needles {
		for start := 0; start < len(t); {
			i := strings.Index(t[start:], n.text)
			if i < 0 {
				break
			}
			if ends == nil {
				ends = make([]int, len(t))
			}
			i += start
			ends[i] = max(ends[i], i+len(n.text))
			start = i + 1
		}
	}
	if ends == nil {
		return t, false, nil
	}
	var out strings.Builder
	for i := 0; i < len(t); {
		if ends[i] > i {
			out.WriteString(p.marker)
			end := ends[i]
			for i < end {
				end = max(end, ends[i])
				i++
			}
		} else {
			out.WriteByte(t[i])
			i++
		}
	}
	return out.String(), out.String() != t, nil
}
