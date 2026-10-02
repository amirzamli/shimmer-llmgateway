package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// simpleRedactFilter runs the plugin's request filter and returns the body.
func simpleRedactFilter(t *testing.T, p Plugin, body string) string {
	t.Helper()
	req := &Request{Body: []byte(body)}
	if err := p.FilterRequest(context.Background(), req); err != nil {
		t.Fatalf("FilterRequest: %v", err)
	}
	if !json.Valid(req.Body) {
		t.Fatalf("filtered body is not valid JSON: %s", req.Body)
	}
	return string(req.Body)
}

// buildSimpleRedact builds through the registry (what the gateway and the
// config-time PATCH validation actually call).
func buildSimpleRedact(t *testing.T, cfg map[string]any) Plugin {
	t.Helper()
	p, err := Build("simple-redact", Options{Config: cfg})
	if err != nil {
		t.Fatalf("Build(simple-redact): %v", err)
	}
	return p
}

const simpleBody = `{"model":"gpt-4o","messages":[{"role":"system","content":"be nice"},{"role":"user","content":"my password is hunter2-secret ok?"}],"tools":[{"type":"function","function":{"name":"t","arguments":"{\"token\":\"hunter2-secret\"}"}}]}`

func TestSimpleRedactStringsReplaceEverywhere(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{"hunter2-secret"}})
	got := simpleRedactFilter(t, p, simpleBody)

	if strings.Contains(got, "hunter2-secret") {
		t.Errorf("secret still present: %s", got)
	}
	// The model must SEE that text was removed (default marker).
	if count := strings.Count(got, Redacted); count != 2 {
		t.Errorf("marker occurrences = %d, want 2 (message + tool argument): %s", count, got)
	}
	// Untouched strings and the overall shape survive.
	for _, want := range []string{"be nice", `"model":"gpt-4o"`, `"name":"t"`} {
		if !strings.Contains(got, want) {
			t.Errorf("lost %q: %s", want, got)
		}
	}
}

func TestSimpleRedactIsRequestOnlyAndResponseNoop(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{"x"}})
	if !IsRequestOnly(p) {
		t.Error("simple-redact must declare RequestOnly (response presence would buffer streaming)")
	}
	body := `{"choices":[{"message":{"content":"x"}}]}`
	resp := &Response{Body: []byte(body)}
	if err := p.FilterResponse(context.Background(), resp); err != nil {
		t.Fatalf("FilterResponse: %v", err)
	}
	if string(resp.Body) != body {
		t.Errorf("FilterResponse changed the body: %s", resp.Body)
	}
}

func TestSimpleRedactCustomMarkerAndNoMatchPassthrough(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{"hunter2-secret"}, "marker": "[REMOVED]"})
	got := simpleRedactFilter(t, p, simpleBody)
	if strings.Contains(got, "hunter2-secret") || !strings.Contains(got, "[REMOVED]") || strings.Contains(got, Redacted) {
		t.Errorf("custom marker not applied: %s", got)
	}

	// Nothing matches → body passes through byte-for-byte (no re-marshal churn).
	clean := buildSimpleRedact(t, map[string]any{"strings": []string{"not-in-body-at-all"}})
	out := simpleRedactFilter(t, clean, simpleBody)
	if out != simpleBody {
		t.Errorf("unmatched body was rewritten:\n got %s\nwant %s", out, simpleBody)
	}
}

func TestSimpleRedactEmptyConfigIsNoop(t *testing.T) {
	p := buildSimpleRedact(t, nil)
	if got := simpleRedactFilter(t, p, simpleBody); got != simpleBody {
		t.Errorf("empty config rewrote the body: %s", got)
	}
	// Non-JSON bodies pass through untouched.
	req := &Request{Body: []byte("not json {")}
	if err := p.FilterRequest(context.Background(), req); err != nil || string(req.Body) != "not json {" {
		t.Errorf("non-JSON body: body=%q err=%v", req.Body, err)
	}
}

func writeEnvFixture(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSimpleRedactFileWholeAndRanges(t *testing.T) {
	path := writeEnvFixture(t, "PUBLIC=hello-world\nSECRET_KEY=s3cr3t-value-99\nPORT=8080\n")
	body := `{"messages":[{"role":"user","content":"a s3cr3t-value-99 b hello-world c"}]}`

	// Whole file: lines 1 and 2 are matchers (line 3 "PORT=8080" too: len 9 ≥ 6).
	all := buildSimpleRedact(t, map[string]any{"files": []string{path}})
	got := simpleRedactFilter(t, all, body)
	if strings.Contains(got, "s3cr3t-value-99") || strings.Contains(got, "hello-world") {
		t.Errorf("file lines not redacted: %s", got)
	}

	// Line range: only line 2 participates → the line-1 value stays.
	part := buildSimpleRedact(t, map[string]any{"files": []string{path + ":2-2"}})
	got = simpleRedactFilter(t, part, body)
	if strings.Contains(got, "s3cr3t-value-99") {
		t.Errorf("line 2 should be redacted: %s", got)
	}
	if !strings.Contains(got, "hello-world") {
		t.Errorf("line 1 is outside the range and must stay: %s", got)
	}
}

func TestSimpleRedactEnvValueMatchesWithoutKey(t *testing.T) {
	// The client pasted ONLY the secret value — the full-line matcher would
	// miss it, which is why KEY=VALUE lines also contribute their value.
	path := writeEnvFixture(t, "API_KEY=a1b2c3d4e5f6gh7\n")
	p := buildSimpleRedact(t, map[string]any{"files": []string{path}})
	got := simpleRedactFilter(t, p, `{"messages":[{"role":"user","content":"token a1b2c3d4e5f6gh7"}]}`)
	if strings.Contains(got, "a1b2c3d4e5f6gh7") {
		t.Errorf("value-only occurrence survived: %s", got)
	}

	// Quoted values are unquoted for the value matcher too.
	qpath := writeEnvFixture(t, `TOKEN="quoted-secret-123"`)
	qp := buildSimpleRedact(t, map[string]any{"files": []string{qpath}})
	got = simpleRedactFilter(t, qp, `{"messages":[{"role":"user","content":"x quoted-secret-123 y"}]}`)
	if strings.Contains(got, "quoted-secret-123") {
		t.Errorf("quoted value survived: %s", got)
	}
}

func TestSimpleRedactMinLengthDropsShortFileLines(t *testing.T) {
	path := writeEnvFixture(t, "X=1\nA_LONG_ENOUGH_SECRET=abcdefgh\n")
	short := 3
	p := buildSimpleRedact(t, map[string]any{"files": []string{path}, "min_length": short})
	// With min_length lowered to 3, even "X=1" becomes a matcher.
	got := simpleRedactFilter(t, p, `{"messages":[{"role":"user","content":"X=1"}]}`)
	if strings.Contains(got, "X=1") {
		t.Errorf("short line should match at min_length=3: %s", got)
	}

	// Default floor (6): "X=1" (3 chars) is not a matcher, the long line is.
	p = buildSimpleRedact(t, map[string]any{"files": []string{path}})
	got = simpleRedactFilter(t, p, `{"messages":[{"role":"user","content":"see X=1 here"}]}`)
	if !strings.Contains(got, "X=1") {
		t.Errorf("short line over-matched at default min_length: %s", got)
	}
}

func TestSimpleRedactBlockModeRefuses(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{"hunter2-secret"}, "on_match": "block"})
	req := &Request{Body: []byte(simpleBody)}
	err := p.FilterRequest(context.Background(), req)
	if err == nil {
		t.Fatal("block mode did not refuse a matching request")
	}
	if !errors.Is(err, ErrBlocked) {
		t.Errorf("error %v does not wrap ErrBlocked", err)
	}
	// The error names the source but never echoes the matched text back.
	if !strings.Contains(err.Error(), "string entry 1") {
		t.Errorf("error lacks the source label: %v", err)
	}
	if strings.Contains(err.Error(), "hunter2-secret") {
		t.Errorf("error leaks the matched text: %v", err)
	}
	// Nothing was rewritten — the request is refused, not transformed.
	if string(req.Body) != simpleBody {
		t.Errorf("blocked body was modified: %s", req.Body)
	}

	// A non-matching request passes in block mode.
	if err := p.FilterRequest(context.Background(), &Request{Body: []byte(`{"messages":[{"role":"user","content":"hi"}]}`)}); err != nil {
		t.Errorf("clean request refused: %v", err)
	}
}

func TestSimpleRedactMissingFileFailsClosed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.env")
	if _, err := Build("simple-redact", Options{Config: map[string]any{"files": []string{missing}}}); err == nil {
		t.Error("missing file accepted at build time, want config error")
	}
	// A directory is not a file.
	if _, err := Build("simple-redact", Options{Config: map[string]any{"files": []string{t.TempDir()}}}); err == nil {
		t.Error("directory accepted at build time, want config error")
	}
}

func TestSimpleRedactInvalidConfigRejected(t *testing.T) {
	path := writeEnvFixture(t, "SECRET=x\n")
	cases := map[string]map[string]any{
		"bad on_match":   {"on_match": "explode"},
		"range from 0":   {"files": []string{path + ":0-2"}},
		"range reversed": {"files": []string{path + ":5-2"}},
		"bad range":      {"files": []string{path + ":abc"}},
		"neg min":        {"min_length": -1},
	}
	for name, cfg := range cases {
		if _, err := Build("simple-redact", Options{Config: cfg}); err == nil {
			t.Errorf("%s: accepted invalid config %v", name, cfg)
		}
	}
}

func TestSimpleRedactFileCachePicksUpEdits(t *testing.T) {
	path := writeEnvFixture(t, "FIRST_SECRET_VALUE_AAA=111111\n")
	p := buildSimpleRedact(t, map[string]any{"files": []string{path}})
	got := simpleRedactFilter(t, p, `{"messages":[{"role":"user","content":"value 111111 here"}]}`)
	if strings.Contains(got, "111111") {
		t.Errorf("first file version not redacted: %s", got)
	}

	// Edit the file: a fresh build must see the new lines (mtime/size key).
	// Size differs, so the cache entry is invalidated even within one second.
	if err := os.WriteFile(path, []byte("SECOND_SECRET_VALUE_BBB=222222\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p = buildSimpleRedact(t, map[string]any{"files": []string{path}})
	body := `{"messages":[{"role":"user","content":"value 222222 and 111111"}]}`
	got = simpleRedactFilter(t, p, body)
	if strings.Contains(got, "222222") {
		t.Errorf("edited-in secret not redacted: %s", got)
	}
	if !strings.Contains(got, "111111") {
		t.Errorf("stale matcher still applied after edit: %s", got)
	}
}

func TestSimpleRedactNeedleCapEnforced(t *testing.T) {
	lines := make([]string, 0, simpleRedactMaxNeedles+1)
	for i := 0; i <= simpleRedactMaxNeedles; i++ {
		lines = append(lines, "SECRET_NUMBER_"+strings.Repeat("x", 6)+"_"+strings.Repeat("0", 4)+string(rune('a'+i%26))+strings.Repeat("y", i%97))
	}
	path := writeEnvFixture(t, strings.Join(lines, "\n")+"\n")
	_, err := Build("simple-redact", Options{Config: map[string]any{"files": []string{path}}})
	if err == nil || !strings.Contains(err.Error(), "cap") {
		t.Errorf("needle cap not enforced: %v", err)
	}
}

func TestParseSimpleRedactRanges(t *testing.T) {
	got, err := parseSimpleRedactRanges("1-3,7")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2, 3, 7} {
		if !got.contains(n) {
			t.Errorf("line %d missing from %v", n, got)
		}
	}
	if got.contains(4) || got.contains(6) || got.contains(8) {
		t.Errorf("ranges = %v include unselected lines", got)
	}
	if _, err := parseSimpleRedactRanges(""); err == nil {
		t.Error("empty spec accepted")
	}
}

func TestSimpleRedactOverlappingMatches(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		needles               []string
		content, marker, want string
	}{
		{"different", []string{"abcd", "cdef"}, "abcdef", "[REDACTED]", "[REDACTED]"},
		{"self", []string{"aba"}, "ababa", "[REDACTED]", "[REDACTED]"},
		{"marker", []string{"secret", "RED"}, "secret", "[REDACTED]", "[REDACTED]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := buildSimpleRedact(t, map[string]any{"strings": tc.needles, "marker": tc.marker})
			got := simpleRedactFilter(t, p, `{"content":"`+tc.content+`"}`)
			if got != `{"content":"`+tc.want+`"}` {
				t.Fatalf("filtered body = %s", got)
			}
		})
	}
}

func TestSimpleRedactPreservesNumbers(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{"secret"}})
	got := simpleRedactFilter(t, p, `{"content":"secret","id":9007199254740993,"decimal":1.234567890123456789}`)
	for _, want := range []string{`"id":9007199254740993`, `"decimal":1.234567890123456789`} {
		if !strings.Contains(got, want) {
			t.Fatalf("number changed: %s", got)
		}
	}
}

func TestSimpleRedactLargeRange(t *testing.T) {
	ranges, err := parseSimpleRedactRanges("1-9223372036854775807")
	if err != nil {
		t.Fatal(err)
	}
	if len(ranges) != 1 || !ranges.contains(1) || !ranges.contains(1000000) {
		t.Fatalf("ranges = %v", ranges)
	}
}

func TestSimpleRedactLiteralWhitespace(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{" secret "}, "marker": " removed "})
	got := simpleRedactFilter(t, p, `{"content":"secret and secret here"}`)
	if got != `{"content":"secret and removed here"}` {
		t.Fatalf("literal whitespace changed: %s", got)
	}
}
