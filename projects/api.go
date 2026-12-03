// Package projects serves the office projects: a room, an optional folder,
// its members and tasks, and the folder browser.
package projects

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"squad/board"
	"squad/character"
	"squad/httpx"
	"squad/store"
)

// maxRoomName matches the rooms.name CHECK in the migration.
const maxRoomName = 60

// API serves /api/projects/ and the folder browser.
type API struct {
	Store  *store.Store
	Roster *character.Roster
	Tasks  TaskCloser
	// TaskRunning says whether a coding task's turn is active now. Nil in tests.
	TaskRunning func(taskID int64) bool
	Board       *board.Engine // the project's board; nil only in a test that does not use it
	Home        string        // the user's home: projects and browsing stay inside it
	// AgentHome is agent-home: never a project, and a project may not contain
	// it. Empty means no check.
	AgentHome string
}

// TaskCloser ends a task (the coding engine satisfies it).
type TaskCloser interface {
	CloseTask(ctx context.Context, taskID int64, status string) error
}

func (a *API) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects", a.handleList)
	mux.HandleFunc("POST /api/projects", a.handleCreate)
	mux.HandleFunc("GET /api/projects/dirs", a.handleDirs)
	mux.HandleFunc("GET /api/projects/{id}", a.handleGet)
	mux.HandleFunc("PATCH /api/projects/{id}", a.handlePatch)
	mux.HandleFunc("DELETE /api/projects/{id}", a.handleDelete)
	mux.HandleFunc("POST /api/projects/{id}/members", a.handleAddMember)
	mux.HandleFunc("DELETE /api/projects/{id}/members/{cid}", a.handleRemoveMember)
	mux.HandleFunc("GET /api/projects/{id}/tasks", a.handleTasks)
	mux.HandleFunc("GET /api/projects/{id}/board", a.handleBoard)
	mux.HandleFunc("POST /api/projects/{id}/cards", a.handleCreateCard)
	mux.HandleFunc("POST /api/projects/{id}/columns", a.handleCreateColumn)
	mux.HandleFunc("POST /api/projects/{id}/columns/order", a.handleOrderColumns)
	mux.HandleFunc("GET /api/board/needs", a.handleNeeds)
	mux.HandleFunc("PATCH /api/board/columns/{id}", a.handleUpdateColumn)
	mux.HandleFunc("DELETE /api/board/columns/{id}", a.handleDeleteColumn)
	mux.HandleFunc("GET /api/cards/{id}", a.handleGetCard)
	mux.HandleFunc("POST /api/cards/{id}/retry", a.handleRetryCard)
	mux.HandleFunc("PATCH /api/cards/{id}", a.handlePatchCard)
	mux.HandleFunc("DELETE /api/cards/{id}", a.handleDeleteCard)
	mux.HandleFunc("GET /api/card-runs/{id}", a.handleGetCardRun)
}

func projectJSON(p store.Project, room store.Room) map[string]any {
	return map[string]any{
		"id": p.ID, "name": p.Name, "path": p.Path, "isGit": p.IsGit,
		"autoApprove": p.AutoApprove, "createdAt": p.CreatedAt,
		"room": roomJSON(room),
	}
}

// roomJSON has the same shape as the room API's JSON, so the UI can hand it to
// the room screen.
func roomJSON(room store.Room) map[string]any {
	return map[string]any{
		"id": room.ID, "name": room.Name, "kind": room.Kind, "members": room.Members,
		"session": room.Session, "createdAt": room.CreatedAt,
	}
}

func taskJSON(t store.CodeTask) map[string]any {
	return map[string]any{
		"id": t.ID, "goal": t.Goal, "mode": t.Mode, "projectId": t.ProjectID, "status": t.Status,
		"summary": t.Summary, "createdAt": t.CreatedAt, "conversationId": t.ConversationID,
		"characterId": t.CharacterID,
	}
}

func (a *API) handleList(w http.ResponseWriter, r *http.Request) {
	list, err := a.Store.Projects(r.Context())
	if err != nil {
		httpx.ServerError(w, "projects", err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, p := range list {
		room, err := a.Store.GetRoom(r.Context(), p.RoomID)
		if err != nil {
			httpx.ServerError(w, "project room", err)
			return
		}
		out = append(out, projectJSON(p, room))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// folder validates an optional project folder: inside home, a real folder,
// never home itself and never the app. "" means the project has no folder.
func (a *API) folder(raw string) (string, string) {
	if strings.TrimSpace(raw) == "" {
		return "", ""
	}
	path, why := a.resolve(raw)
	if why != "" {
		return "", why
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return "", "That is not a folder."
	}
	home, _ := filepath.EvalSymlinks(a.Home)
	if path == home {
		return "", "Pick a project folder, not your whole home folder."
	}
	if a.AgentHome != "" && within(path, a.AgentHome) {
		return "", "That folder belongs to the app."
	}
	if a.AgentHome != "" && contains(path, a.AgentHome) {
		// agent-home holds the chat agents' homes, backups and .env: a coder
		// working there could read or change the app itself.
		return "", "That folder holds the app itself; pick a folder that doesn't contain it."
	}
	return path, ""
}

func (a *API) handleCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string   `json:"name"`
		Path    string   `json:"path"`
		Members []string `json:"members"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxRoomName {
		http.Error(w, "bad name", http.StatusBadRequest)
		return
	}
	members, ok := a.members(w, req.Members)
	if !ok {
		return
	}
	if len(members) == 0 {
		http.Error(w, "a project needs at least one character", http.StatusBadRequest)
		return
	}
	path, why := a.folder(req.Path)
	if why != "" {
		http.Error(w, why, http.StatusBadRequest)
		return
	}
	p, err := a.Store.CreateProject(r.Context(), store.Project{
		Name: name, Path: path, DefaultMode: "direct", IsGit: path != "" && isGitRepo(path),
	}, members)
	if errors.Is(err, store.ErrDuplicate) {
		http.Error(w, "That folder is already a project.", http.StatusConflict)
		return
	}
	if err != nil {
		httpx.ServerError(w, "create project", err)
		return
	}
	room, err := a.Store.GetRoom(r.Context(), p.RoomID)
	if err != nil {
		httpx.ServerError(w, "project room", err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, projectJSON(p, room))
}

// members validates and dedupes a member list, writing the error itself.
func (a *API) members(w http.ResponseWriter, ids []string) ([]string, bool) {
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		if id == store.UserSpeaker {
			http.Error(w, "me cannot be a member", http.StatusBadRequest)
			return nil, false
		}
		if _, ok := a.Roster.Get(id); !ok {
			http.Error(w, "unknown character", http.StatusBadRequest)
			return nil, false
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, true
}

// project resolves {id}, writing the error response itself.
func (a *API) project(w http.ResponseWriter, r *http.Request) (store.Project, bool) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return store.Project{}, false
	}
	p, err := a.Store.GetProject(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such project", http.StatusNotFound)
		return store.Project{}, false
	}
	if err != nil {
		httpx.ServerError(w, "project", err)
		return store.Project{}, false
	}
	return p, true
}

// writeProject reloads the project and its room, then writes the project JSON.
func (a *API) writeProject(w http.ResponseWriter, r *http.Request, id int64, status int) {
	p, err := a.Store.GetProject(r.Context(), id)
	if err != nil {
		httpx.ServerError(w, "project", err)
		return
	}
	room, err := a.Store.GetRoom(r.Context(), p.RoomID)
	if err != nil {
		httpx.ServerError(w, "project room", err)
		return
	}
	httpx.WriteJSON(w, status, projectJSON(p, room))
}

func (a *API) handleGet(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	a.writeProject(w, r, p.ID, http.StatusOK)
}

func (a *API) handlePatch(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	var req struct {
		Name        *string `json:"name"`
		AutoApprove *bool   `json:"autoApprove"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || utf8.RuneCountInString(name) > maxRoomName {
			http.Error(w, "bad name", http.StatusBadRequest)
			return
		}
		if _, err := a.Store.RenameProject(r.Context(), p.ID, name); err != nil {
			httpx.RecordError(w, err)
			return
		}
	}
	if req.AutoApprove != nil {
		if err := a.Store.SetProjectAuto(r.Context(), p.ID, *req.AutoApprove); err != nil {
			httpx.RecordError(w, err)
			return
		}
	}
	a.writeProject(w, r, p.ID, http.StatusOK)
}

// handleDelete stops every card, closes every open task and soft-deletes the
// project and its room. Every member keeps its copy.
func (a *API) handleDelete(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	// Delete first: a reconcile that runs while we drain the board must find no
	// project and start no new card. The card rows and their history stay.
	if err := a.Store.DeleteProject(r.Context(), p.ID); err != nil {
		httpx.RecordError(w, err)
		return
	}
	cleanup := context.WithoutCancel(r.Context())
	if a.Board != nil {
		tasks, err := a.Board.StopProject(cleanup, p.ID, "me", "the project was deleted")
		if err != nil {
			httpx.ServerError(w, "stop project cards", err)
			return
		}
		for _, t := range tasks {
			if err := a.Tasks.CloseTask(cleanup, t.ID, "closed"); err != nil {
				log.Printf("project %d: closing task %d: %v", p.ID, t.ID, err)
			}
		}
	}
	// Tasks that were not linked to a card still belong to the project.
	for attempt := 0; attempt < 8; attempt++ {
		tasks, err := a.Store.ProjectTasks(cleanup, p.ID)
		if err != nil {
			httpx.ServerError(w, "project tasks", err)
			return
		}
		open := 0
		for _, t := range tasks {
			if t.Status != "open" {
				continue
			}
			open++
			if err := a.Tasks.CloseTask(cleanup, t.ID, "closed"); err != nil {
				httpx.ServerError(w, "close task", err)
				return
			}
		}
		if open == 0 {
			break
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleAddMember(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	var req struct {
		CharacterID string `json:"characterId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if _, ok := a.members(w, []string{req.CharacterID}); !ok {
		return
	}
	room, err := a.Store.AddRoomMember(r.Context(), p.RoomID, req.CharacterID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	if err != nil {
		httpx.ServerError(w, "add member", err)
		return
	}
	a.reconcile(r.Context(), p.ID)
	httpx.WriteJSON(w, http.StatusOK, projectJSON(p, room))
}

// handleRemoveMember takes the character out of the room first, then stops its
// card runs and closes its task. Leaving it first means a reconcile cannot
// start its queued card while we are stopping the old one. The character keeps
// its copy of the chat.
func (a *API) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	cid := r.PathValue("cid")
	room, err := a.Store.RemoveRoomMember(r.Context(), p.RoomID, cid)
	switch {
	case errors.Is(err, store.ErrTooFewMembers):
		http.Error(w, "A project needs at least one character.", http.StatusConflict)
		return
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "unknown member", http.StatusNotFound)
		return
	case err != nil:
		httpx.ServerError(w, "remove member", err)
		return
	}
	cleanup := context.WithoutCancel(r.Context())
	if a.Board != nil {
		tasks, err := a.Board.StopMember(cleanup, p.ID, cid, "me", "removed from the project")
		if err != nil {
			httpx.ServerError(w, "stop member cards", err)
			return
		}
		for _, t := range tasks {
			if err := a.Tasks.CloseTask(cleanup, t.ID, "closed"); err != nil {
				log.Printf("project %d: closing task %d: %v", p.ID, t.ID, err)
			}
		}
	}
	// A task that never had a card still belongs to this member.
	if task, err := a.Store.OpenProjectTask(cleanup, p.ID, cid); err == nil {
		if err := a.Tasks.CloseTask(cleanup, task.ID, "closed"); err != nil {
			httpx.ServerError(w, "close task", err)
			return
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		httpx.ServerError(w, "open task", err)
		return
	}
	if err := a.Store.ClearColumnOwners(cleanup, p.ID, cid); err != nil {
		log.Printf("project %d: clearing column owners for %s: %v", p.ID, cid, err)
	}
	a.reconcile(cleanup, p.ID)
	httpx.WriteJSON(w, http.StatusOK, projectJSON(p, room))
}

func (a *API) handleTasks(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	tasks, err := a.Store.ProjectTasks(r.Context(), p.ID)
	if err != nil {
		httpx.ServerError(w, "project tasks", err)
		return
	}
	out := make([]map[string]any, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, taskJSON(t))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
