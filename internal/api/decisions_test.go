package api

import (
	"net/http"
	"testing"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
)

func TestDecisionTemplatesAPI(t *testing.T) {
	gs, _, _, cfgPath := newAPITest(t, apiTestTOML, testMasterKey)
	for _, style := range []string{"systemone", "decisions"} {
		status, out := doJSON(t, gs, "POST", "/api/templates",
			`{"name":"judge-`+style+`","base_url":"http://localhost:9999/v1","style":"`+style+`","decision_path":"/custom/decide","models":["local"]}`)
		if status != http.StatusCreated || out["decision_path"] != "/custom/decide" {
			t.Fatalf("create %s: %d %v", style, status, out)
		}
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Templates["judge-systemone"].DecisionPath != "/custom/decide" || cfg.Templates["judge-decisions"].Style != config.StyleDecisions {
		t.Fatal("decision configuration lost on write-back")
	}
	status, _ := doJSON(t, gs, "POST", "/api/templates",
		`{"name":"bad-path","base_url":"http://localhost:9999/v1","style":"decisions","decision_path":"https://another-origin.test/decide"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("cross-origin path accepted: %d", status)
	}
}
