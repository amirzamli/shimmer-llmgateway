package api

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
)

func TestSimpleRedactPluginConfigWriteBack(t *testing.T) {
	gs, mgr, _, cfgPath := newAPITest(t, apiTestTOML, testMasterKey)

	status, out := doJSON(t, gs, "GET", "/api/plugins", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/plugins status = %d", status)
	}
	var info map[string]any
	for _, raw := range out["plugins"].([]any) {
		if raw.(map[string]any)["name"] == "simple-redact" {
			info = raw.(map[string]any)
		}
	}
	if info == nil || info["configurable"] != true {
		t.Fatalf("simple-redact info = %v", info)
	}
	for _, raw := range info["config_fields"].([]any) {
		field := raw.(map[string]any)
		if field["name"] == "on_match" && len(field["options"].([]any)) != 2 {
			t.Errorf("on_match options = %v, want [redact block]", field["options"])
		}
	}

	status, _ = doJSON(t, gs, "PATCH", "/api/plugins/simple-redact", `{"config":{"on_match":"explode"}}`)
	if status != http.StatusBadRequest {
		t.Errorf("bad on_match: status = %d (want 400)", status)
	}

	cfgJSON := `{"config":{"strings":["literal-secret"],"on_match":"block","marker":"[HIDDEN]"}}`
	status, out = doJSON(t, gs, "PATCH", "/api/plugins/simple-redact", cfgJSON)
	if status != http.StatusOK {
		t.Fatalf("valid config: status = %d, out = %v", status, out)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "simple-redact") || !strings.Contains(string(raw), "literal-secret") {
		t.Fatalf("gateway.toml lost the plugin table:\n%s", raw)
	}
	reparsed, err := config.Parse(raw)
	if err != nil {
		t.Fatalf("rewritten gateway.toml does not parse: %v", err)
	}
	got := reparsed.PluginConfig("simple-redact")
	if got["on_match"] != "block" {
		t.Errorf("on_match = %v, want block", got["on_match"])
	}
	if mgr.Get().PluginConfig("simple-redact")["on_match"] != "block" {
		t.Error("live config not swapped in")
	}
}
