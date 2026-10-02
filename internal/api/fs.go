package api

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
)

// fsEntry is one row of the settings-UI file picker: a name relative to the
// listed directory, never file contents.
type fsEntry struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
}

// fsListMax caps one directory listing so a pathological directory (e.g.
// node_modules) cannot produce an unbounded response.
const fsListMax = 1000

// handleFsList backs the settings UI's file picker: plugins such as
// simple-redact reference files on the gateway host by path, and a browser
// cannot learn real filesystem paths from <input type="file"> — the gateway
// host can. It lists directory ENTRIES ONLY (names + is-dir), under the same
// localhost + Host/Origin-checked /api surface as every other endpoint; file
// contents are never served here. dir may be empty (→ the gateway process'
// home) or relative (→ resolved against the process working directory).
//
// GET /api/fs/list?dir=/path
//
//	→ {"path","parent","home","entries":[{name,dir}],"truncated"}
func (a *API) handleFsList(w http.ResponseWriter, r *http.Request) {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
		if cwd, cwdErr := os.Getwd(); cwdErr == nil {
			home = cwd
		}
	}
	dir := r.URL.Query().Get("dir")
	if dir == "" {
		dir = home
	}
	if !filepath.IsAbs(dir) {
		if cwd, err := os.Getwd(); err == nil {
			dir = filepath.Join(cwd, dir)
		}
	}
	dir = filepath.Clean(dir)

	fi, err := os.Stat(dir)
	if err != nil {
		a.writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "cannot list "+dir+": "+err.Error())
		return
	}
	if !fi.IsDir() {
		a.writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "not a directory: "+dir)
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		a.writeError(w, http.StatusInternalServerError, "INTERNAL", "cannot list "+dir+": "+err.Error())
		return
	}
	// ReadDir sorts by name; re-partition so directories come first (the
	// picker navigates them) while each group stays alphabetical.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].IsDir() && !entries[j].IsDir() })
	out := make([]fsEntry, 0, min(len(entries), fsListMax))
	for _, e := range entries {
		if len(out) >= fsListMax {
			break
		}
		out = append(out, fsEntry{Name: e.Name(), Dir: e.IsDir()})
	}
	parent := ""
	if p := filepath.Dir(dir); p != dir {
		parent = p
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      dir,
		"parent":    parent,
		"home":      home,
		"entries":   out,
		"truncated": len(entries) > len(out),
	})
}
