package coding

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"squad/httpx"
	"squad/store"
)

// API serves projects, the folder browser, tasks, approvals, diffs and undo
// under /api/coding/.
type API struct {
	Store     *store.Store
	Engine    *Engine
	Home      string                               // the user's home: projects and browsing stay inside it
	AgentHome string                               // agent-home: never a project
	Status    func(ctx context.Context) StatusInfo // nil: unknown
}

// StatusInfo is whether coding can run: each agent signed in.
type StatusInfo struct {
	OpenCode AgentStatus `json:"opencode"`
	Claude   AgentStatus `json:"claude"`
}

// AgentStatus is one coding agent's sign-in.
type AgentStatus struct {
	SignedIn bool   `json:"signedIn"`
	SignIn   string `json:"signIn"` // the command that signs the agent in
}

func (a *API) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/coding/dirs", a.handleDirs)
	mux.HandleFunc("GET /api/coding/tasks/open", a.handleOpenTask)
	mux.HandleFunc("GET /api/coding/tasks/{id}", a.handleTask)
	mux.HandleFunc("POST /api/coding/tasks/{id}/stop", a.handleStop)
	mux.HandleFunc("POST /api/coding/tasks/{id}/close", a.handleClose)
	mux.HandleFunc("POST /api/coding/approvals/{id}", a.handleDecide)
	mux.HandleFunc("GET /api/coding/turns/{id}/diff", a.handleDiff)
	mux.HandleFunc("GET /api/coding/turns/{id}/undo", a.handleUndoPreview)
	mux.HandleFunc("POST /api/coding/turns/{id}/undo", a.handleUndo)
	mux.HandleFunc("GET /api/coding/status", a.handleStatus)
}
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

func taskJSON(t store.CodeTask) map[string]any {
	return map[string]any{
		"id": t.ID, "goal": t.Goal, "mode": t.Mode, "projectId": t.ProjectID, "status": t.Status,
		"summary": t.Summary, "createdAt": t.CreatedAt,
	}
}

func (a *API) handleOpenTask(w http.ResponseWriter, r *http.Request) {
	task, err := a.Store.OpenCodeTask(r.Context(), r.URL.Query().Get("conversation"))
	if errors.Is(err, store.ErrNotFound) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		httpx.ServerError(w, "open task", err)
		return
	}
	a.writeTask(w, r, task)
}

// handleTask is one task in any state: a chat that reopened mid-turn follows
// it until the turn ends.
func (a *API) handleTask(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	task, err := a.Store.GetCodeTask(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such task", http.StatusNotFound)
		return
	}
	if err != nil {
		httpx.ServerError(w, "task", err)
		return
	}
	a.writeTask(w, r, task)
}

// writeTask is the task with its feed, pending approvals and turns, and
// whether a turn is running (with when it last did anything).
func (a *API) writeTask(w http.ResponseWriter, r *http.Request, task store.CodeTask) {
	events, err := a.Store.CodeEvents(r.Context(), task.ID)
	if err != nil {
		httpx.ServerError(w, "task events", err)
		return
	}
	approvals, err := a.Store.PendingCodeApprovals(r.Context(), task.ID)
	if err != nil {
		httpx.ServerError(w, "approvals", err)
		return
	}
	turns, err := a.Store.CodeTurns(r.Context(), task.ID)
	if err != nil {
		httpx.ServerError(w, "turns", err)
		return
	}
	ev := make([]map[string]any, 0, len(events))
	for _, e := range events {
		ev = append(ev, map[string]any{"id": e.ID, "kind": e.Kind, "turnId": e.TurnID, "toolCallId": e.ToolCallID, "payload": e.Payload})
	}
	ap := make([]map[string]any, 0, len(approvals))
	for _, x := range approvals {
		ap = append(ap, map[string]any{"id": x.ID, "toolCallId": x.ToolCallID, "request": x.Request, "status": x.Status})
	}
	tu := make([]map[string]any, 0, len(turns))
	for _, x := range turns {
		tu = append(tu, map[string]any{"id": x.ID, "done": x.AfterCommit != "", "undone": x.UndoneAt != nil})
	}
	out := map[string]any{"task": taskJSON(task), "events": ev, "approvals": ap, "turns": tu, "running": false}
	if at, ok := a.Engine.Running(task.ID); ok {
		out["running"], out["activeAt"] = true, at
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a *API) handleStop(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	a.Engine.Stop(id)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleClose(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	if err := a.Engine.CloseTask(r.Context(), id, "closed"); err != nil {
		httpx.RecordError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleDecide(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	var req struct {
		Choice string `json:"choice"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Choice != ChoiceAllow && req.Choice != ChoiceAllowTask && req.Choice != ChoiceReject {
		http.Error(w, "choice must be allow, allow_task or reject", http.StatusBadRequest)
		return
	}
	err := a.Engine.Decide(r.Context(), id, req.Choice)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "This request is no longer waiting.", http.StatusNotFound)
		return
	}
	if err != nil {
		httpx.ServerError(w, "decide", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) turnError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNewerTurn):
		http.Error(w, "Undo the newer turn first.", http.StatusConflict)
	case errors.Is(err, ErrTurnRunning):
		http.Error(w, "Wait for the turn to finish.", http.StatusConflict)
	default:
		httpx.RecordError(w, err)
	}
}

func (a *API) handleDiff(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	diff, err := a.Engine.Diff(r.Context(), id)
	if err != nil {
		a.turnError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(diff))
}

func (a *API) handleUndoPreview(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	files, err := a.Engine.UndoPreview(r.Context(), id)
	if err != nil {
		a.turnError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, files)
}

func (a *API) handleUndo(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	res, err := a.Engine.Undo(r.Context(), id, req.Paths)
	if err != nil {
		a.turnError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (a *API) handleStatus(w http.ResponseWriter, r *http.Request) {
	if a.Status == nil {
		httpx.WriteJSON(w, http.StatusOK, StatusInfo{})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, a.Status(r.Context()))
}
