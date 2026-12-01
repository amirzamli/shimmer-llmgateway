package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestOpenRouterDecisionDiscovery(t *testing.T) {
	srv, hits := newModelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer discovery-test-key" {
			t.Error("discovery missing provider credentials")
		}
		if r.URL.Query().Get("output_modalities") == "decisions" {
			fmt.Fprint(w, `{"data":[{"id":"typesafe/jev-latest"},{"id":"perplexity/pplx-decider-v1.3:free"},{"id":" typesafe/jev-latest "}]}`)
		} else {
			// Large real-world catalogs used to exceed the 1 MiB discovery cap.
			fmt.Fprintf(w, `{"description":%q,"data":[{"id":"chat-model"},{"id":"typesafe/jev-latest"}]}`, strings.Repeat("x", 1<<20))
		}
	})
	t.Setenv("DISCOVERY_KEY", "discovery-test-key")
	toml := fmt.Sprintf(`
[providers.openrouter]
base_url = %q
api_key_env = "DISCOVERY_KEY"
decision_path = "/api/alpha/decisions"
[[instances]]
alias = "router"
template = "openrouter"
`, srv.URL)
	gs, _, _, _ := newAPITest(t, toml, testMasterKey)
	for i, path := range []string{"/api/instances/router/models", "/api/instances/router/models", "/api/instances/router/models?refresh=1"} {
		status, out := doJSON(t, gs, "GET", path, "")
		if status != 200 || out["source"] != "provider" {
			t.Fatalf("%d: %v", status, out)
		}
		want := []any{"chat-model", "typesafe/jev-latest", "perplexity/pplx-decider-v1.3:free"}
		if !reflect.DeepEqual(out["models"], want) {
			t.Fatalf("models = %v", out["models"])
		}
		if !reflect.DeepEqual(out["decision_models"], want[1:]) {
			t.Fatalf("decision models = %v", out["decision_models"])
		}
		expectedHits := int32(2)
		if i == 2 {
			expectedHits = 4
		}
		if hits.Load() != expectedHits {
			t.Fatalf("hits = %d, want %d", hits.Load(), expectedHits)
		}
	}
}

func TestNativeDecisionDiscovery(t *testing.T) {
	for _, tc := range []struct{ style, body string }{
		{"systemone", `{"models":[{"name":"jev-latest"},{"name":"jev-preview"},{"name":" jev-latest "}]}`},
		{"decisions", `{"data":[{"id":"local-decider"},{"id":"local-fast"}]}`},
	} {
		t.Run(tc.style, func(t *testing.T) {
			srv, _ := newModelsServer(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.body) })
			gs, _, _, _ := newAPITest(t, fmt.Sprintf(`
[providers.judge]
base_url = %q
style = %q
[[instances]]
alias = "judge"
template = "judge"
`, srv.URL, tc.style), testMasterKey)
			status, out := doJSON(t, gs, "GET", "/api/instances/judge/models", "")
			if status != 200 || out["source"] != "provider" {
				t.Fatalf("%d %v", status, out)
			}
			if len(out["models"].([]any)) != 2 || !reflect.DeepEqual(out["models"], out["decision_models"]) {
				t.Fatalf("missing native decision models: %v", out)
			}
		})
	}
}

func TestDecisionDiscoverySupplementFailureKeepsChat(t *testing.T) {
	srv, _ := newModelsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"chat"}]}`)
	})
	gs, _, _, _ := newAPITest(t, fmt.Sprintf(`
[providers.openrouter]
base_url = %q
[[instances]]
alias = "router"
template = "openrouter"
`, srv.URL), testMasterKey)
	status, out := doJSON(t, gs, "GET", "/api/instances/router/models", "")
	if status != 200 || out["source"] != "provider" || !reflect.DeepEqual(out["models"], []any{"chat"}) {
		t.Fatalf("%d %v", status, out)
	}
}
