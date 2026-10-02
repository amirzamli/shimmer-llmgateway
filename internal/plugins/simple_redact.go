package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrBlocked is the sentinel a plugin wraps when it refuses a request outright
// instead of transforming it. The gateway maps errors.Is(err, ErrBlocked) to
// HTTP 400 BLOCKED so the client sees a policy refusal, not a plugin crash —
// and, crucially, the refusal happens before anything is forwarded upstream.
var ErrBlocked = errors.New("blocked")

const (
	// simpleRedactDefaultMarker is what a redacted span is replaced with: the
	// model must SEE that text was removed (user requirement), so the marker
	// is explicit, not an empty string.
	simpleRedactDefaultMarker = "[REDACTED]"
	// simpleRedactDefaultMinLength is the shortest file-derived matcher kept.
	// File-derived matchers are derived mechanically (every line, plus the
	// value of KEY=VALUE lines), so a floor stops short values like "8080"
	// from redacting unrelated text. Explicit `strings` entries bypass it:
	// the user typed them on purpose.
	simpleRedactDefaultMinLength = 6
	// simpleRedactMaxFileSize caps one configured file: the file is read and
	// split into matchers on every config build, and every matcher is tested
	// against every string in the outbound body, so unbounded files would be
	// the computationally expensive case the user asked us to avoid.
	simpleRedactMaxFileSize = 4 << 20 // 4 MiB
	// simpleRedactMaxNeedles caps total matchers across all sources with the
	// same cost reasoning; a config that hits it must use line ranges or
	// fewer/smaller files.
	simpleRedactMaxNeedles = 2000
)

// SimpleRedactConfig is the optional [plugins.simple-redact] TOML table.
// Pointer fields distinguish "unset" from "explicitly zero" (MinLength).
type SimpleRedactConfig struct {
	// Strings are literal, case-sensitive substrings to match verbatim.
	Strings []string `json:"strings"`
	// Files are paths, optionally with a line spec: "path" selects the whole
	// file, "path:10-40" / "path:1-5,20-25" select 1-based line ranges.
	Files []string `json:"files"`
	// OnMatch selects the reaction: "" or "redact" replaces matches with the
	// marker and forwards; "block" refuses the whole request with HTTP 400
	// BLOCKED before anything reaches the provider.
	OnMatch string `json:"on_match"`
	// Marker is the redact-mode replacement (default [REDACTED]).
	Marker string `json:"marker"`
	// MinLength is the shortest file-derived matcher kept (default 6).
	MinLength *int `json:"min_length"`
}

// simpleNeedle is one literal matcher plus a source label used in block-mode
// errors (the label identifies WHERE the match came from without echoing the
// matched text back to the client).
type simpleNeedle struct {
	text   string
	source string
}

// simpleRedactFile is one cached file read: lines keyed by (modtime, size) so
// edits to a configured file apply on the next request without a reload, and
// an unchanged file costs one stat(2) per request.
type simpleRedactFile struct {
	mod   time.Time
	size  int64
	lines []string
}

// simpleRedactFiles is the process-wide file cache (plugins are rebuilt per
// request by buildChain, so the cache cannot live on the plugin instance).
var simpleRedactFiles sync.Map // path -> *simpleRedactFile

// simpleRedactRangeRE splits an entry into path + line spec. The suffix must
// be digits/commas/hyphens up to the end of the entry, so a path that merely
// contains a colon is never mistaken for a range.
var simpleRedactRangeRE = regexp.MustCompile(`^(.+):([0-9]+(?:[,-][0-9]+)*)$`)

type simpleRedactRanges [][2]int

func (ranges simpleRedactRanges) contains(line int) bool {
	for _, r := range ranges {
		if line >= r[0] && line <= r[1] {
			return true
		}
	}
	return false
}

// Keep intervals instead of expanding user-provided ranges into line sets.
func parseSimpleRedactRanges(spec string) (simpleRedactRanges, error) {
	var out simpleRedactRanges
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty line number in %q", spec)
		}
		lo, hi := part, part
		if i := strings.IndexByte(part, '-'); i >= 0 {
			lo, hi = part[:i], part[i+1:]
		}
		start, err := strconv.Atoi(strings.TrimSpace(lo))
		if err != nil {
			return nil, fmt.Errorf("invalid line number %q", lo)
		}
		end := start
		if hi != lo {
			if end, err = strconv.Atoi(strings.TrimSpace(hi)); err != nil {
				return nil, fmt.Errorf("invalid line number %q", hi)
			}
		}
		if start < 1 || end < start {
			return nil, fmt.Errorf("line range %q must be 1-based and ascending", part)
		}
		out = append(out, [2]int{start, end})
	}
	return out, nil
}

// simpleRedactReadLines returns the lines of path, cached by (modtime, size).
// Every error is a build-time (config) error too: a configured file that
// cannot be read fails the request closed rather than silently leaking — the
// whole point of the plugin is that it never fails open.
func simpleRedactReadLines(path string) ([]string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("simple-redact: cannot read %q: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("simple-redact: %q is not a regular file", path)
	}
	if fi.Size() > simpleRedactMaxFileSize {
		return nil, fmt.Errorf("simple-redact: %q is %d bytes (max %d); select a smaller file", path, fi.Size(), simpleRedactMaxFileSize)
	}
	if cached, ok := simpleRedactFiles.Load(path); ok {
		e := cached.(*simpleRedactFile)
		if e.mod.Equal(fi.ModTime()) && e.size == fi.Size() {
			return e.lines, nil
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("simple-redact: cannot read %q: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, simpleRedactMaxFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("simple-redact: cannot read %q: %w", path, err)
	}
	if len(data) > simpleRedactMaxFileSize {
		return nil, fmt.Errorf("simple-redact: %q exceeds the %d byte cap", path, simpleRedactMaxFileSize)
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	simpleRedactFiles.Store(path, &simpleRedactFile{mod: fi.ModTime(), size: fi.Size(), lines: lines})
	return lines, nil
}

// simpleRedactEnvValue extracts the value half of a KEY=VALUE line (also
// handling an "export " prefix and surrounding quotes), so a secret pasted
// WITHOUT its key still matches.
func simpleRedactEnvValue(line string) (string, bool) {
	l := strings.TrimSpace(strings.TrimPrefix(line, "export "))
	i := strings.IndexByte(l, '=')
	if i <= 0 || i == len(l)-1 {
		return "", false
	}
	val := strings.TrimSpace(l[i+1:])
	if len(val) >= 2 {
		if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
			val = strings.TrimSpace(val[1 : len(val)-1])
		}
	}
	if val == "" {
		return "", false
	}
	return val, true
}

// buildSimpleRedactNeedles compiles every configured source into the matcher
// list: explicit strings verbatim; file lines (whole file or the selected
// ranges), plus the value half of KEY=VALUE lines, subject to minLength.
// Longest matchers come first so a match never leaves a shorter matcher's
// residue behind in redact mode.
func buildSimpleRedactNeedles(cfg SimpleRedactConfig) ([]simpleNeedle, error) {
	minLength := simpleRedactDefaultMinLength
	if cfg.MinLength != nil {
		if *cfg.MinLength < 0 {
			return nil, fmt.Errorf("simple-redact: min_length must be >= 0")
		}
		minLength = *cfg.MinLength
	}
	seen := map[string]bool{}
	var out []simpleNeedle
	add := func(text, source string) {
		if text == "" || seen[text] {
			return
		}
		seen[text] = true
		out = append(out, simpleNeedle{text: text, source: source})
	}

	for i, s := range cfg.Strings {
		if strings.TrimSpace(s) == "" {
			continue // blank textarea lines are not entries
		}
		add(s, fmt.Sprintf("string entry %d", i+1))
	}

	for _, raw := range cfg.Files {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		path, selection := entry, simpleRedactRanges(nil)
		if m := simpleRedactRangeRE.FindStringSubmatch(entry); m != nil {
			sel, err := parseSimpleRedactRanges(m[2])
			if err != nil {
				return nil, fmt.Errorf("simple-redact: %q: %w", entry, err)
			}
			path, selection = m[1], sel
		}
		lines, err := simpleRedactReadLines(path)
		if err != nil {
			return nil, err
		}
		for i, rawLine := range lines {
			if selection != nil && !selection.contains(i+1) {
				continue
			}
			line := strings.TrimSpace(rawLine)
			if line == "" || len(line) < minLength {
				continue
			}
			add(line, fmt.Sprintf("file %q line %d", path, i+1))
			if val, ok := simpleRedactEnvValue(line); ok && len(val) >= minLength {
				add(val, fmt.Sprintf("file %q line %d value", path, i+1))
			}
		}
	}

	if len(out) > simpleRedactMaxNeedles {
		return nil, fmt.Errorf("simple-redact: %d matchers exceeds the %d cap — every matcher is tested against every string in the request; use line ranges (path:10-40), min_length, or fewer files", len(out), simpleRedactMaxNeedles)
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].text) > len(out[j].text) })
	return out, nil
}

// simpleRedact is the literal-string request filter: what you list is exactly
// what gets removed (redact mode) or refused (block mode). No regex, no
// heuristics. It runs on the outbound side only (gateway → provider).
type simpleRedact struct {
	needles []simpleNeedle
	marker  string
	block   bool
}

var _ Plugin = (*simpleRedact)(nil)
var _ RequestOnly = (*simpleRedact)(nil)

func init() {
	Register("simple-redact", func(o Options) (Plugin, error) {
		cfg := SimpleRedactConfig{}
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
		Description:  "Removes exactly the text you list from outbound requests (gateway → provider) — no regex, no guessing. Add literal strings, or pick files with Browse…: each selected line becomes a matcher (append :10-40 for line ranges), and KEY=VALUE lines also match their value alone. In the default redact mode the request still goes through, but every match is replaced with the marker (default [REDACTED]) so the model knows text was removed; with on_match = \"block\" the request is refused with HTTP 400 BLOCKED and never reaches the provider. Files are read from the gateway host and cached by modification time, so edits apply on the next request; an unreadable file fails requests closed. Request-only: streaming stays live.",
		ConfigFields: []ConfigField{
			{
				Name:        "strings",
				Kind:        "string_list",
				Description: "Exact substrings to strip from every string in the outbound request (system, messages, tool results, tool arguments), at any JSON depth. Case-sensitive, matched literally; blank lines are ignored.",
			},
			{
				Name:        "files",
				Kind:        "string_list",
				Picker:      true,
				Description: "One path per line (use Browse… to pick from the gateway host), or path:10-40 / path:1-5,20-25 for 1-based line ranges. Each selected line is a matcher (min_length, default 6, drops short lines) and KEY=VALUE lines also contribute their value, so a secret pasted without its key still matches. Files are read at config time — a missing file is rejected when you save and fails requests closed at runtime. Max 4 MiB per file, 2000 matchers total (bound the per-request scan cost).",
			},
			{
				Name:        "on_match",
				Kind:        "select",
				Options:     []string{"redact", "block"},
				Description: "redact (default): replace each match with the marker and forward, so the model sees that text was removed. block: refuse the entire request with HTTP 400 BLOCKED before anything is sent to the provider.",
			},
			{
				Name:        "marker",
				Kind:        "string",
				Description: "What a redacted span is replaced with in redact mode. Default [REDACTED] — kept visible so the model is aware text was redacted.",
				Defaults:    []string{simpleRedactDefaultMarker},
			},
			{
				Name:        "min_length",
				Kind:        "number",
				Description: "Shortest file-derived matcher (line or value) to keep; explicit strings entries are always used. Raise it if short values over-match unrelated text, lower it to catch short secrets.",
				Defaults:    []string{strconv.Itoa(simpleRedactDefaultMinLength)},
			},
		},
	})
}

// NewSimpleRedact builds the plugin: validates on_match, resolves the marker,
// and compiles the matcher list (reading configured files, which is where a
// bad path or line spec becomes a config error).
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

func (p *simpleRedact) Name() string { return "simple-redact" }

// RequestOnly declares the outbound-only scope: listing this plugin on the
// response side must not switch streaming into buffer mode (its FilterResponse
// would be a no-op, trading live deltas for nothing).
func (p *simpleRedact) RequestOnly() bool { return true }

// FilterRequest scans and rewrites the outbound body. Block mode returns
// ErrBlocked-wrapped on the first match; redact mode rewrites in place,
// touching the body only when something actually changed. Non-JSON bodies
// pass through unchanged (there is no string structure to walk safely).
func (p *simpleRedact) FilterRequest(ctx context.Context, req *Request) error {
	if len(req.Body) == 0 || !json.Valid(req.Body) {
		return nil
	}
	var v any
	decoder := json.NewDecoder(bytes.NewReader(req.Body))
	decoder.UseNumber()
	if err := decoder.Decode(&v); err != nil {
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

// FilterResponse is never invoked: RequestOnly plugins are skipped by the
// chain builder. It exists to satisfy the Plugin interface.
func (p *simpleRedact) FilterResponse(ctx context.Context, resp *Response) error { return nil }

// transform walks the decoded JSON: strings are scanned (block) or rewritten
// (redact), arrays and objects are rebuilt only when a descendant changed.
// The walk covers every string at any depth — messages, system prompt, tool
// results, tool arguments, request ids — because any of them could carry the
// listed text to the provider.
func (p *simpleRedact) transform(v any) (any, bool, error) {
	switch t := v.(type) {
	case string:
		if p.block {
			for _, n := range p.needles {
				if strings.Contains(t, n.text) {
					return nil, false, fmt.Errorf("%w: request matched %s", ErrBlocked, n.source)
				}
			}
			return t, false, nil
		}
		// Match against the original string so overlapping secrets are fully
		// removed and replacement markers are never matched again.
		ends := make([]int, len(t))
		matched := false
		for _, n := range p.needles {
			for start := 0; start < len(t); {
				i := strings.Index(t[start:], n.text)
				if i < 0 {
					break
				}
				i += start
				ends[i] = max(ends[i], i+len(n.text))
				matched = true
				start = i + 1
			}
		}
		if !matched {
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
