package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDecisionProviders(t *testing.T) {
	for _, tc := range []struct{ style, path, override string }{
		{"systemone", "/v1/systemone", ""},
		{"decisions", "/v1/decisions", ""},
		{"openai", "/api/alpha/decisions", "/api/alpha/decisions"},
		{"systemone", "/custom/decide", "/custom/decide"},
	} {
		t.Run(tc.style+tc.path, func(t *testing.T) {
			response := `{"model":"actual","answers":{"billing":{"type":"noul","noul":0.98}},"usage":{"input_tokens":120,"output_tokens":2,"input_tokens_details":{"cached_tokens":10},"cost":0.001}}`
			provider := newFakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					t.Errorf("path = %s", r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer decision-test-key" {
					t.Error("missing provider key")
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, response)
			})
			extra := fmt.Sprintf(`
[providers.judge]
base_url = %q
style = %q
decision_path = %q
api_key_env = "DECISION_TEST_KEY"
models = ["actual"]
[[instances]]
alias = "judge"
template = "judge"
model_aliases = { fast = "actual" }
model_reasoning = { fast = "high" }
`, provider.url()+"/v1", tc.style, tc.override)
			gs, st := newGatewayTest(t, provider, extra, map[string]string{"DECISION_TEST_KEY": "decision-test-key"})
			body := `{"model":"judge/fast","state":{"number":9007199254740993},"questions":{"billing":{"type":"noul","instructions":"Billing?"}},"provider_extension":true}`
			req, _ := http.NewRequest("POST", gs.URL+"/v1/decisions", strings.NewReader(body))
			req.Header.Set("X-Session-Id", "decisions-test")
			req.Header.Set("Authorization", "Bearer client-key-must-not-forward")
			rsp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			got := string(drainClose(t, rsp))
			if rsp.StatusCode != 200 || got != response {
				t.Fatalf("response %d: %s", rsp.StatusCode, got)
			}
			if rsp.Header.Get("X-Gateway-Session-Id") != "decisions-test" {
				t.Error("session missing")
			}
			session, err := st.GetSession(context.Background(), "decisions-test")
			if err != nil {
				t.Fatal(err)
			}
			requests := session.Requests
			if len(requests) != 1 {
				t.Fatalf("captures = %d", len(requests))
			}
			rec := requests[0]
			if strings.Contains(string(rec.UpstreamRequestJSON), "reasoning_effort") {
				t.Fatal("chat reasoning configuration leaked into decisions")
			}
			if rec.Endpoint != "/v1/decisions" || string(rec.RequestJSON) != body || string(rec.ResponseJSON) != response {
				t.Fatalf("capture lost decision payload: %+v", rec)
			}
			if !strings.Contains(string(rec.UpstreamRequestJSON), "9007199254740993") || !strings.Contains(string(rec.UpstreamRequestJSON), `"model":"actual"`) || !strings.Contains(string(rec.UpstreamRequestJSON), `"provider_extension":true`) {
				t.Fatalf("upstream body = %s", rec.UpstreamRequestJSON)
			}
			if rec.PromptTokens != 120 || rec.CompletionTokens != 2 || rec.CachedTokens != 10 || !rec.CostPriced || rec.CostTotal != 0.001 {
				t.Fatalf("usage not recorded: %+v", rec)
			}
		})
	}
}

func TestDecisionValidation(t *testing.T) {
	for _, body := range []string{
		`null`, `{}`, `{"model":"x","state":null,"questions":{}}`,
		`{"model":"x","state":1,"questions":{"q":{"type":"noul","instructions":"?"}}}`,
		`{"model":"x","state":"s","questions":{"q":{"type":"text","instructions":"?"}}}`,
		`{"model":"x","state":"s","questions":{"q":{"type":"choice","instructions":"?","criteria":{}}}}`,
		`{"model":"x","state":"s","questions":{"q":{"type":"score","instructions":"?","criteria":{}}}}`,
		`{"model":"x","state":"s","stream":true,"questions":{"q":{"type":"noul","instructions":"?"}}}`,
	} {
		if _, err := validateDecisionRequest([]byte(body)); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	valid := `{"model":"judge/fast","state":["s"],"questions":{"q":{"type":"choice","instructions":"?","criteria":{"a":null,"b":"B"}},"s":{"type":"score","instructions":"?","criteria":["low","high"]}}}`
	if _, err := validateDecisionRequest([]byte(valid)); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionErrorsAndPlugins(t *testing.T) {
	provider := newFakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "private@example.com") {
			t.Error("state not redacted")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"limited"}}`)
	})
	extra := fmt.Sprintf(`
[providers.judge]
base_url = %q
style = "systemone"
[[instances]]
alias = "judge"
template = "judge"
plugins = ["redact", "sanitize_tools", "fill_reasoning_content"]
`, provider.url()+"/v1")
	gs, st := newGatewayTest(t, provider, extra, nil)
	rsp, err := http.Post(gs.URL+"/v1/decisions", "application/json", strings.NewReader(`{"model":"judge/m","state":"private@example.com","questions":{"q":{"type":"noul","instructions":"?"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	body := drainClose(t, rsp)
	if rsp.StatusCode != 429 || string(body) != `{"error":{"message":"limited"}}` {
		t.Fatalf("%d %s", rsp.StatusCode, body)
	}
	session, err := st.GetSession(context.Background(), rsp.Header.Get("X-Gateway-Session-Id"))
	if err != nil {
		t.Fatal(err)
	}
	recs := session.Requests
	if err != nil || len(recs) != 1 {
		t.Fatalf("capture: %v %v", recs, err)
	}
	if recs[0].Error == nil || recs[0].Endpoint != "/v1/decisions" || strings.Contains(string(recs[0].UpstreamRequestJSON), "private@example.com") {
		t.Fatalf("bad capture: %+v", recs[0])
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		rsp, err := http.Post(gs.URL+path, "application/json", strings.NewReader(`{"model":"judge/m","messages":[],"input":"hi"}`))
		if err != nil {
			t.Fatal(err)
		}
		drainClose(t, rsp)
		if rsp.StatusCode != 400 {
			t.Errorf("%s accepted decision model: %d", path, rsp.StatusCode)
		}
	}
}

func TestDecisionRoutingFailures(t *testing.T) {
	provider := newFakeProvider(t, nil)
	extra := fmt.Sprintf(`
[providers.judge]
base_url = %q
style = "systemone"
[[instances]]
alias = "judge"
template = "judge"
[[instances]]
alias = "disabled"
template = "judge"
disabled = true
[[instances]]
alias = "chat"
template = "openai"
`, provider.url()+"/v1")
	gs, st := newGatewayTest(t, provider, extra, nil)
	for _, model := range []string{"missing/m", "disabled/m", "chat/m"} {
		body := fmt.Sprintf(`{"model":%q,"state":"s","questions":{"q":{"type":"noul","instructions":"?"}}}`, model)
		rsp, err := http.Post(gs.URL+"/v1/decisions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		drainClose(t, rsp)
		if rsp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s status = %d", model, rsp.StatusCode)
		}
	}
	// A transport error must be recorded under the decision surface.
	provider.srv.Close()
	rsp, err := http.Post(gs.URL+"/v1/decisions", "application/json", strings.NewReader(`{"model":"judge/m","state":"s","questions":{"q":{"type":"noul","instructions":"?"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	drainClose(t, rsp)
	if rsp.StatusCode != http.StatusBadGateway {
		t.Fatalf("transport failure status = %d", rsp.StatusCode)
	}
	session, err := st.GetSession(context.Background(), rsp.Header.Get("X-Gateway-Session-Id"))
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Requests) != 1 || session.Requests[0].Endpoint != "/v1/decisions" || session.Requests[0].Error == nil {
		t.Fatalf("transport capture: %+v", session)
	}
}
