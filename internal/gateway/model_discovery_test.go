package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDecisionModelsInGatewayCatalog(t *testing.T) {
	var hits atomic.Int32
	provider := newFakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			fmt.Fprint(w, `{"data":[{"id":"typesafe/jev-latest"},{"id":"perplexity/pplx-decider-v1.3:free"}]}`)
		} else {
			fmt.Fprint(w, `{"data":[{"id":"chat"}]}`)
		}
	})
	gs, _ := newGatewayTest(t, provider, fmt.Sprintf(`
[providers.openrouter]
base_url = %q
decision_path = "/api/alpha/decisions"
[[instances]]
alias = "router"
template = "openrouter"
model_aliases = { judge = "typesafe/jev-latest" }
[[instances]]
alias = "narrow"
template = "openrouter"
models = ["chat"]
[[instances]]
alias = "disabled"
template = "openrouter"
disabled = true
`, provider.url()+"/v1"), nil)
	for _, path := range []string{"/v1/models", "/v1/models", "/v1/models?refresh=1"} {
		rsp, err := http.Get(gs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Data []modelObject `json:"data"`
		}
		if err := json.Unmarshal(drainClose(t, rsp), &out); err != nil {
			t.Fatal(err)
		}
		found := map[string]modelObject{}
		for _, m := range out.Data {
			found[m.ID] = m
		}
		for _, id := range []string{"router/typesafe/jev-latest", "router/perplexity/pplx-decider-v1.3:free", "router/judge", "judge"} {
			if m, ok := found[id]; !ok || !slices.Equal(m.Endpoints, []string{"/v1/decisions"}) {
				t.Fatalf("missing decision capability for %s: %+v", id, m)
			}
		}
		if _, ok := found["narrow/typesafe/jev-latest"]; ok {
			t.Fatal("explicit model subset ignored")
		}
		if _, ok := found["disabled/chat"]; ok {
			t.Fatal("disabled instance discovered")
		}
	}
	if hits.Load() != 8 {
		t.Errorf("catalog should share cache and honor refresh; hits = %d, want 8", hits.Load())
	}
}

// Populate the live catalog through the same endpoint clients use before routing.
func TestDiscoveredDecisionModelsRejectedOnChatSurfaces(t *testing.T) {
	var forwarded atomic.Int32
	provider := newFakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			forwarded.Add(1)
			http.Error(w, "must not forward", http.StatusInternalServerError)
			return
		}
		if r.URL.RawQuery != "" {
			fmt.Fprint(w, `{"data":[{"id":"judge-model"}]}`)
		} else {
			fmt.Fprint(w, `{"data":[{"id":"chat"}]}`)
		}
	})
	gs, _ := newGatewayTest(t, provider, fmt.Sprintf(`
[providers.openrouter]
base_url = %q
decision_path = "/api/alpha/decisions"
[[instances]]
alias = "router"
template = "openrouter"
model_aliases = { judge = "judge-model" }
`, provider.url()+"/v1"), nil)
	rsp, err := http.Get(gs.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	drainClose(t, rsp)
	for _, model := range []string{"router/judge-model", "router/judge"} {
		for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
			for _, stream := range []bool{false, true} {
				body := fmt.Sprintf(`{"model":%q,"messages":[],"input":"hi","stream":%t}`, model, stream)
				rsp, err := http.Post(gs.URL+path, "application/json", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				data := drainClose(t, rsp)
				if rsp.StatusCode != http.StatusBadRequest || !strings.Contains(string(data), "POST /v1/decisions") {
					t.Fatalf("%s (%s): %d %s", path, model, rsp.StatusCode, data)
				}
				if path == "/v1/responses" {
					var out struct {
						Error struct {
							Type  string `json:"type"`
							Param string `json:"param"`
						} `json:"error"`
					}
					if err := json.Unmarshal(data, &out); err != nil {
						t.Fatal(err)
					}
					if out.Error.Type != "invalid_request_error" || out.Error.Param != "model" {
						t.Fatalf("invalid Responses error: %s", data)
					}
				}
			}
		}
	}
	if forwarded.Load() != 0 {
		t.Fatalf("forwarded %d requests for decision models", forwarded.Load())
	}
}
