package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
)

// TestSimpleRedactPluginConfigWriteBack covers the full settings-UI path for
// simple-redact: metadata (the file-picker hint the UI needs), config PATCH
// with build-time validation, and — the risky part — persistence of the
// dashed [plugins.simple-redact] table through the wholesale gateway.toml
// rewrite (comments lost, key must survive reparse).
func TestSimpleRedactPluginConfigWriteBack(t *testing.T) {
	gs, mgr, _, cfgPath := newAPITest(t, apiTestTOML, testMasterKey)
	envPath := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envPath, []byte("API_TOKEN=super-secret-token-42\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Metadata: configurable, and `files` advertises the picker.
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
	foundPicker := false
	for _, raw := range info["config_fields"].([]any) {
		field := raw.(map[string]any)
		if field["name"] == "files" && field["picker"] == true {
			foundPicker = true
		}
		if field["name"] == "on_match" && len(field["options"].([]any)) != 2 {
			t.Errorf("on_match options = %v, want [redact block]", field["options"])
		}
	}
	if !foundPicker {
		t.Error("files field does not advertise the file picker")
	}

	// Invalid config is rejected before anything is written.
	status, out = doJSON(t, gs, "PATCH", "/api/plugins/simple-redact",
		`{"config":{"files":["`+filepath.Join(t.TempDir(), "missing.env")+`"]}}`)
	if status != http.StatusBadRequest {
		t.Errorf("missing file: status = %d, out = %v (want 400)", status, out)
	}
	status, _ = doJSON(t, gs, "PATCH", "/api/plugins/simple-redact", `{"config":{"on_match":"explode"}}`)
	if status != http.StatusBadRequest {
		t.Errorf("bad on_match: status = %d (want 400)", status)
	}

	// Valid config persists and reparses from disk.
	cfgJSON := `{"config":{"strings":["literal-secret"],"files":["` + envPath + `","` + envPath + `:1-1"],"on_match":"block","min_length":6}}`
	status, out = doJSON(t, gs, "PATCH", "/api/plugins/simple-redact", cfgJSON)
	if status != http.StatusOK {
		t.Fatalf("valid config: status = %d, out = %v", status, out)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "simple-redact") || !strings.Contains(string(raw), envPath) {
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
	files, ok := got["files"].([]any)
	if !ok || len(files) != 2 || files[1] != envPath+":1-1" {
		t.Errorf("files = %v, want both entries incl. the line range", got["files"])
	}
	// The manager's live view matches what the next request will build.
	if mgr.Get().PluginConfig("simple-redact")["on_match"] != "block" {
		t.Error("live config not swapped in")
	}
}
