package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func simpleRedactTOML(onMatch string) string {
	return `
[settings]
request_plugins = ["simple-redact"]
response_plugins = ["simple-redact"]

[plugins.simple-redact]
strings = ["super-secret-token-42"]
on_match = "` + onMatch + `"

[[instances]]
alias = "openai"
template = "openai"
api_key_env = "TEST_KEY_1"
`
}

func TestSimpleRedactBlockRefusesBeforeUpstream(t *testing.T) {
	provider := newFakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	})
	gs, _ := newGatewayTest(t, provider, simpleRedactTOML("block"), defaultEnv)

	resp := postChat(t, gs, `{"model":"gpt-4o","messages":[{"role":"user","content":"use token super-secret-token-42 please"}]}`, map[string]string{"X-Session-Id": "sess-sr-block"})
	body := drainClose(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", resp.StatusCode, body)
	}
	var errBody struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &errBody); err != nil {
		t.Fatalf("blocked body is not JSON: %v (%s)", err, body)
	}
	if errBody.Code != "BLOCKED" {
		t.Errorf("code = %q, want BLOCKED", errBody.Code)
	}
	if strings.Contains(errBody.Message, "super-secret-token-42") {
		t.Errorf("message leaks the matched text: %q", errBody.Message)
	}
	if seen := provider.requests(); len(seen) != 0 {
		t.Errorf("provider saw %d requests, want 0", len(seen))
	}
}

func TestSimpleRedactRedactsOutboundAndKeepsLiveResponse(t *testing.T) {
	provider := newFakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"done with super-secret-token-42"},"finish_reason":"stop"}]}`))
	})
	gs, st := newGatewayTest(t, provider, simpleRedactTOML("redact"), defaultEnv)

	resp := postChat(t, gs, `{"model":"gpt-4o","messages":[{"role":"user","content":"my token is super-secret-token-42"}]}`, map[string]string{"X-Session-Id": "sess-sr-redact"})
	body := drainClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", resp.StatusCode, body)
	}

	seen := provider.requests()
	if len(seen) != 1 {
		t.Fatalf("provider saw %d requests, want 1", len(seen))
	}
	upstream := string(seen[0].Body)
	if strings.Contains(upstream, "super-secret-token-42") {
		t.Errorf("secret reached the provider: %s", upstream)
	}
	if !strings.Contains(upstream, "[REDACTED]") {
		t.Errorf("model was not made aware of the redaction: %s", upstream)
	}
	req := waitForRequest(t, st, "sess-sr-redact", 5*time.Second)
	if strings.Contains(string(req.RequestFilteredJSON), "super-secret-token-42") {
		t.Errorf("request_filtered_json still carries the secret: %s", req.RequestFilteredJSON)
	}
	if len(req.ResponseFilteredJSON) != 0 {
		t.Errorf("response_filtered_json = %q, want empty (request-only plugin)", req.ResponseFilteredJSON)
	}
}

func TestSimpleRedactStreamStaysLive(t *testing.T) {
	provider := newFakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		writeEvent := func(j string) { w.Write([]byte("data: " + j + "\n\n")); fl.Flush() }
		writeEvent(`{"id":"c1","object":"chat.completion.chunk","created":1722600000,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`)
		writeEvent(`{"id":"c1","object":"chat.completion.chunk","created":1722600000,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
		writeEvent(`[DONE]`)
	})
	gs, _ := newGatewayTest(t, provider, simpleRedactTOML("redact"), defaultEnv)

	resp := postChat(t, gs, `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"token super-secret-token-42"}]}`, map[string]string{"X-Session-Id": "sess-sr-stream"})
	raw := string(drainClose(t, resp))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(raw, `"delta"`) {
		t.Errorf("stream was buffered (no delta chunks): %q", raw)
	}
	seen := provider.requests()
	if len(seen) != 1 || strings.Contains(string(seen[0].Body), "super-secret-token-42") {
		t.Errorf("outbound body not filtered: %v", seen)
	}
}
