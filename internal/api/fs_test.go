package api

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// TestFsList drives GET /api/fs/list: the settings-UI file picker's
// server-side directory browser (a browser <input type="file"> cannot expose
// real host paths; simple-redact needs them).
func TestFsList(t *testing.T) {
	gs, _, _, _ := newAPITest(t, apiTestTOML, testMasterKey)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("K=v\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	status, out := doJSON(t, gs, "GET", fsListPath(dir), "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, out = %v", status, out)
	}
	if out["path"] != dir {
		t.Errorf("path = %v, want %s", out["path"], dir)
	}
	if out["parent"] != filepath.Dir(dir) {
		t.Errorf("parent = %v, want %s", out["parent"], filepath.Dir(dir))
	}
	if out["home"] == "" {
		t.Error("home missing")
	}
	if out["truncated"] != false {
		t.Errorf("truncated = %v, want false", out["truncated"])
	}
	entries, ok := out["entries"].([]any)
	if !ok || len(entries) != 2 {
		t.Fatalf("entries = %v, want 2 rows", out["entries"])
	}
	first := entries[0].(map[string]any)
	second := entries[1].(map[string]any)
	// Directories sort before files, names within each group.
	if first["name"] != "sub" || first["dir"] != true {
		t.Errorf("first entry = %v, want dir \"sub\"", first)
	}
	if second["name"] != ".env" || second["dir"] != false {
		t.Errorf("second entry = %v, want file \".env\"", second)
	}

	// A missing directory is a client error, not a 500.
	status, out = doJSON(t, gs, "GET", fsListPath(filepath.Join(dir, "nope")), "")
	if status != http.StatusBadRequest {
		t.Errorf("missing dir status = %d, want 400 (%v)", status, out)
	}
	// A file is not a directory.
	status, _ = doJSON(t, gs, "GET", fsListPath(filepath.Join(dir, ".env")), "")
	if status != http.StatusBadRequest {
		t.Errorf("file status = %d, want 400", status)
	}
	// Empty dir param falls back to the process home (or cwd) — any 200 with a path.
	status, out = doJSON(t, gs, "GET", "/api/fs/list", "")
	if status != http.StatusOK || out["path"] == "" {
		t.Errorf("default listing: status=%d out=%v", status, out)
	}
}

func fsListPath(dir string) string { return "/api/fs/list?dir=" + url.QueryEscape(dir) }
