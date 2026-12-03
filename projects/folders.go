package projects

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"squad/httpx"
)

// resolve turns what the user typed into a clean, symlink-free path, and says
// why it can't be used when it can't. Projects stay inside the user's home.
func (a *API) resolve(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		raw = filepath.Join(a.Home, strings.TrimPrefix(raw, "~"))
	}
	if !filepath.IsAbs(raw) {
		return "", "Give the full path to the folder."
	}
	path, err := filepath.EvalSymlinks(filepath.Clean(raw))
	if err != nil {
		return "", "That folder doesn't exist."
	}
	home, err := filepath.EvalSymlinks(a.Home)
	if err != nil {
		return "", "The home folder can't be read."
	}
	if path != home && !strings.HasPrefix(path, home+string(filepath.Separator)) {
		return "", "Only folders inside your home folder can be used."
	}
	return path, ""
}

func within(path, dir string) bool {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// contains reports whether dir sits inside path (or is it).
func contains(path, dir string) bool {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return dir == path || strings.HasPrefix(dir, path+string(filepath.Separator))
}

func isGitRepo(path string) bool {
	return exec.Command("git", "-C", path, "rev-parse", "--show-toplevel").Run() == nil
}

// handleDirs lists the folders in a folder, for the folder browser: names
// only, never file contents, never outside the home folder.
func (a *API) handleDirs(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("path")
	if raw == "" {
		raw = "~"
	}
	path, why := a.resolve(raw)
	if why != "" {
		http.Error(w, why, http.StatusBadRequest)
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		http.Error(w, "That folder can't be read.", http.StatusBadRequest)
		return
	}
	hidden := r.URL.Query().Get("hidden") == "1"
	type dir struct {
		Name string `json:"name"`
		Git  bool   `json:"git"`
	}
	dirs := []dir{}
	for _, e := range entries {
		if !hidden && strings.HasPrefix(e.Name(), ".") {
			continue
		}
		full := filepath.Join(path, e.Name())
		if info, err := os.Stat(full); err != nil || !info.IsDir() {
			continue
		}
		_, gitErr := os.Stat(filepath.Join(full, ".git"))
		dirs = append(dirs, dir{Name: e.Name(), Git: gitErr == nil})
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
	parent := filepath.Dir(path)
	if home, _ := filepath.EvalSymlinks(a.Home); path == home {
		parent = ""
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"path": path, "parent": parent, "dirs": dirs})
}
