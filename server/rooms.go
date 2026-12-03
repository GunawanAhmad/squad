package server

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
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
	writeJSON(w, http.StatusOK, map[string]any{"messages": out})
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

// handleDeleteRoom hides a room; every member keeps its copies.
func (s *Server) handleDeleteRoom(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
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

	members := make([]runner.Member, 0, len(room.Members))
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
		members = append(members, runner.Member{
			ID: c.ID, Name: c.Name, Character: character.ToAssistant(c, provider, model),
		})
	}

	stream := newStream(w)
	err := s.runner.RoomTurn(r.Context(), runner.RoomRequest{
		Room: room, Members: members, Input: req.Content,
	}, stream.event)
	if err != nil {
		if r.Context().Err() == nil {
			log.Printf("room %s: %v", room.ID, err)
			stream.send(runner.Event{Type: "error", Message: err.Error()})
		}
		return
	}
	stream.send(map[string]any{"type": "done"})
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
		"id": room.ID, "name": room.Name, "members": room.Members, "session": room.Session, "createdAt": room.CreatedAt,
	}
}
