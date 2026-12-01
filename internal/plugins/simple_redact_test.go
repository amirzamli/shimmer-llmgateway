package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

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
	if count := strings.Count(got, Redacted); count != 2 {
		t.Errorf("marker occurrences = %d, want 2: %s", count, got)
	}
	for _, want := range []string{"be nice", `"model":"gpt-4o"`, `"name":"t"`} {
		if !strings.Contains(got, want) {
			t.Errorf("lost %q: %s", want, got)
		}
	}
}

func TestSimpleRedactIsRequestOnlyAndResponseNoop(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{"x"}})
	if !IsRequestOnly(p) {
		t.Error("simple-redact must declare RequestOnly")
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
	req := &Request{Body: []byte("not json {")}
	if err := p.FilterRequest(context.Background(), req); err != nil || string(req.Body) != "not json {" {
		t.Errorf("non-JSON body: body=%q err=%v", req.Body, err)
	}
}

func TestSimpleRedactBlockMode(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{"hunter2-secret"}, "on_match": "block"})
	req := &Request{Body: []byte(simpleBody)}
	err := p.FilterRequest(context.Background(), req)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("err = %v, want ErrBlocked", err)
	}
	if strings.Contains(err.Error(), "hunter2-secret") {
		t.Errorf("block error leaks secret: %v", err)
	}
}

func TestSimpleRedactInvalidConfigRejected(t *testing.T) {
	if _, err := Build("simple-redact", Options{Config: map[string]any{"on_match": "explode"}}); err == nil {
		t.Error("accepted invalid on_match")
	}
}

func TestSimpleRedactNeedleCapEnforced(t *testing.T) {
	entries := make([]string, 0, simpleRedactMaxNeedles+1)
	for i := 0; i <= simpleRedactMaxNeedles; i++ {
		entries = append(entries, fmt.Sprintf("secret-%d", i))
	}
	_, err := Build("simple-redact", Options{Config: map[string]any{"strings": entries}})
	if err == nil || !strings.Contains(err.Error(), "cap") {
		t.Errorf("needle cap not enforced: %v", err)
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

func TestSimpleRedactLiteralWhitespace(t *testing.T) {
	p := buildSimpleRedact(t, map[string]any{"strings": []string{" secret "}, "marker": " removed "})
	got := simpleRedactFilter(t, p, `{"content":"secret and secret here"}`)
	if got != `{"content":"secret and removed here"}` {
		t.Fatalf("literal whitespace changed: %s", got)
	}
}
