package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"squad/character"
	"squad/runner"
	"squad/store"
)

// Rooms: a group conversation with at least two characters. The user's copy
// (`me`) is the transcript the UI shows; each member keeps its own copy in the
// store, which is what keeps memory and forget per character.

// maxRoomName matches the rooms.name CHECK in the migration.
const maxRoomName = 60

type createRoomRequest struct {
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

func (s *Server) handleCreateRoom(w http.ResponseWriter, r *http.Request) {
	var req createRoomRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxRoomName {
		http.Error(w, "bad name", http.StatusBadRequest)
		return
	}
	var members []string
	seen := map[string]bool{}
	for _, id := range req.Members {
		if id == store.UserSpeaker {
			http.Error(w, "me cannot be a member", http.StatusBadRequest)
			return
		}
		if _, ok := s.roster.Get(id); !ok {
			http.Error(w, "unknown character", http.StatusBadRequest)
			return
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		members = append(members, id)
	}
	if len(members) < 2 {
		http.Error(w, "a room needs at least two characters", http.StatusBadRequest)
		return
	}

	room, err := s.db.CreateRoom(r.Context(), name, store.RoomSocial, members)
	if err != nil {
		serverError(w, "create room", err)
		return
	}
	writeJSON(w, http.StatusCreated, roomJSON(room))
}

func (s *Server) handleListRooms(w http.ResponseWriter, r *http.Request) {
	rooms, err := s.db.ListRooms(r.Context(), store.RoomSocial)
	if err != nil {
		serverError(w, "list rooms", err)
		return
	}
	out := make([]map[string]any, 0, len(rooms))
	for _, room := range rooms {
		out = append(out, roomJSON(room))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleRoomMessages(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
		return
	}
	after := int64(queryInt(r, "after", 0))
	limit := queryInt(r, "limit", 200)
	if limit < 1 || limit > 1000 {
		http.Error(w, "bad limit", http.StatusBadRequest)
		return
	}
	// ?session=N reads an older session's transcript; the default is the current one.
	if v := r.URL.Query().Get("session"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > room.Session {
			http.Error(w, "bad session", http.StatusBadRequest)
			return
		}
		room.Session = n
	}
	msgs, err := s.db.Messages(r.Context(), room.ConversationID(store.UserSpeaker), after, limit)
	if err != nil {
		serverError(w, "get room messages", err)
		return
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, messageJSON(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out, "running": s.turns.running("room:" + room.ID)})
}

// handleNewRoomSession starts the room over with empty copies. Old sessions
// stay stored, so the characters still remember them.
func (s *Server) handleNewRoomSession(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
		return
	}
	room, err := s.db.NewRoomSession(r.Context(), room.ID)
	if err != nil {
		serverError(w, "new room session", err)
		return
	}
	writeJSON(w, http.StatusCreated, roomJSON(room))
}

func (s *Server) handleRenameRoom(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxRoomName {
		http.Error(w, "bad name", http.StatusBadRequest)
		return
	}
	room, err := s.db.RenameRoom(r.Context(), room.ID, name)
	if err != nil {
		serverError(w, "rename room", err)
		return
	}
	writeJSON(w, http.StatusOK, roomJSON(room))
}

// handleDeleteRoom hides a room; every member keeps its copies. A project's
// room is deleted with the project.
func (s *Server) handleDeleteRoom(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
		return
	}
	if room.Kind == store.RoomProject {
		http.Error(w, "Delete the project instead.", http.StatusConflict)
		return
	}
	if err := s.db.DeleteRoom(r.Context(), room.ID); err != nil {
		serverError(w, "delete room", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePostRoomMessage(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
		return
	}
	var req postMessageRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Content) == "" || len(req.Content) > maxMessageChars {
		http.Error(w, "bad content", http.StatusBadRequest)
		return
	}

	// A project room carries the project: every member sees its board and can
	// create cards; a coder also sees its folder and open task. Without a
	// board or coding engine the room still answers, just without those tools.
	var project *store.Project
	if room.Kind == store.RoomProject {
		p, err := s.db.ProjectByRoom(r.Context(), room.ID)
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "unknown project", http.StatusNotFound)
			return
		}
		if err != nil {
			serverError(w, "get project", err)
			return
		}
		project = &p
	}

	members := make([]runner.Member, 0, len(room.Members))
	chars := make(map[string]runner.Character, len(room.Members))
	for _, id := range room.Members {
		c, ok := s.roster.Get(id)
		if !ok {
			http.Error(w, "unknown character", http.StatusBadRequest)
			return
		}
		available := s.available()
		set := s.settings(r.Context())
		provider, model, err := character.ResolveModel(c, "", available, runner.DefaultModel(available, set.DefaultModel))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		char := character.ToAssistant(c, provider, model)
		chars[c.ID] = char
		member := runner.Member{ID: c.ID, Name: c.Name, Character: char}
		if project != nil && s.coding != nil && c.Coding && project.Path != "" {
			var open *store.CodeTask
			task, err := s.db.OpenProjectTask(r.Context(), project.ID, c.ID)
			switch {
			case err == nil:
				open = &task
			case !errors.Is(err, store.ErrNotFound):
				serverError(w, "open task", err)
				return
			}
			lastActive, running := time.Time{}, false
			if open != nil {
				lastActive, running = s.coding.Running(open.ID)
				if lastActive.IsZero() {
					lastActive = open.CreatedAt
				}
			}
			member.Project = projectBlock(*project, open, lastActive, running)
		}
		members = append(members, member)
	}

	roomReq := runner.RoomRequest{Room: room, Members: members, Input: req.Content}
	if project != nil {
		// The board is the workflow: every member gets it, so any of them can
		// create a card. start_task is deliberately not offered here.
		roomReq.BoardProject = project.ID
		roomReq.Folder = project.Path
		if s.board != nil {
			text, err := s.board.Prompt(r.Context(), project.ID)
			if err != nil {
				log.Printf("project %d: board prompt: %v", project.ID, err)
			} else {
				roomReq.Board = text
			}
		}
	}

	lt, ok := s.turns.start("room:"+room.ID, r)
	if !ok {
		http.Error(w, "Still replying. Stop it or wait for it to finish.", http.StatusConflict)
		return
	}
	stream := newStream(w)
	s.detachedTurn(r, stream, lt, func(ctx context.Context, emit func(runner.Event)) (any, error) {
		err := s.runner.RoomTurn(ctx, roomReq, emit)
		// Cards the model created are committed even if the turn was stopped
		// or a later model call failed. Start the board work on a context Stop
		// doesn't cancel: a card must not sit idle because the chat was stopped.
		if project != nil {
			after := context.WithoutCancel(ctx)
			s.startNewTasks(after, *project, chars)
			if s.board != nil {
				if err := s.board.ReconcileProject(after, project.ID); err != nil {
					log.Printf("project %d: board: %v", project.ID, err)
				}
			}
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "done"}, nil
	})
}

// handleAddRoomMember invites a character into a social room.
func (s *Server) handleAddRoomMember(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
		return
	}
	if room.Kind == store.RoomProject {
		http.Error(w, "Manage a project's members from the project.", http.StatusConflict)
		return
	}
	var req struct {
		CharacterID string `json:"characterId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if _, ok := s.roster.Get(req.CharacterID); !ok {
		http.Error(w, "unknown character", http.StatusBadRequest)
		return
	}
	updated, err := s.db.AddRoomMember(r.Context(), room.ID, req.CharacterID)
	if err != nil {
		serverError(w, "add room member", err)
		return
	}
	writeJSON(w, http.StatusOK, roomJSON(updated))
}

// handleRemoveRoomMember takes a character out of a social room; it keeps its
// copy of what it heard.
func (s *Server) handleRemoveRoomMember(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
		return
	}
	if room.Kind == store.RoomProject {
		http.Error(w, "Manage a project's members from the project.", http.StatusConflict)
		return
	}
	updated, err := s.db.RemoveRoomMember(r.Context(), room.ID, r.PathValue("cid"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "unknown member", http.StatusNotFound)
		return
	case errors.Is(err, store.ErrTooFewMembers):
		http.Error(w, "A room needs at least two characters.", http.StatusConflict)
		return
	case err != nil:
		serverError(w, "remove room member", err)
		return
	}
	writeJSON(w, http.StatusOK, roomJSON(updated))
}

// room resolves the {id} path value, writing the error response itself.
func (s *Server) room(w http.ResponseWriter, r *http.Request) (store.Room, bool) {
	id := r.PathValue("id")
	if !conversationIDRe.MatchString(id) {
		http.Error(w, "bad room id", http.StatusBadRequest)
		return store.Room{}, false
	}
	room, err := s.db.GetRoom(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unknown room", http.StatusNotFound)
		return store.Room{}, false
	}
	if err != nil {
		serverError(w, "get room", err)
		return store.Room{}, false
	}
	return room, true
}

func roomJSON(room store.Room) map[string]any {
	return map[string]any{
		"id": room.ID, "name": room.Name, "kind": room.Kind, "members": room.Members,
		"session": room.Session, "createdAt": room.CreatedAt,
	}
}
