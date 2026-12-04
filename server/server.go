package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"squad/daily"
	"squad/httpx"
	"strings"
	"sync"
	"time"

	"squad/board"
	"squad/character"
	"squad/llm/acp"
	"squad/runner"
	"squad/store"
)

// apiStore is the store surface the HTTP handlers use. *store.Store satisfies
// it; handler tests use an in-memory implementation.
type apiStore interface {
	runner.Store
	GetConversation(ctx context.Context, id string) (store.Conversation, error)
	ListConversations(ctx context.Context, characterID string, limit int) ([]store.Conversation, error)
	Messages(ctx context.Context, conversationID string, after int64, limit int) ([]store.Message, error)
	CreateRoom(ctx context.Context, name, kind string, members []string) (store.Room, error)
	GetRoom(ctx context.Context, id string) (store.Room, error)
	ListRooms(ctx context.Context, kind string) ([]store.Room, error)
	AddRoomMember(ctx context.Context, roomID, characterID string) (store.Room, error)
	RemoveRoomMember(ctx context.Context, roomID, characterID string) (store.Room, error)
	GetProject(ctx context.Context, id int64) (store.Project, error)
	ProjectByRoom(ctx context.Context, roomID string) (store.Project, error)
	GetCodeTask(ctx context.Context, id int64) (store.CodeTask, error)
	OpenProjectTask(ctx context.Context, projectID int64, characterID string) (store.CodeTask, error)
	ClaimNewCodeTasks(ctx context.Context, projectID int64) ([]store.CodeTask, error)
	NewRoomSession(ctx context.Context, id string) (store.Room, error)
	RenameRoom(ctx context.Context, id, name string) (store.Room, error)
	DeleteRoom(ctx context.Context, id string) error
}

var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

var conversationIDRe = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,80}$`)

// maxMessageChars is the largest message the API accepts.
const maxMessageChars = 50_000

// Server is the JSON API the Vue app talks to.
type Server struct {
	roster    *character.Roster
	db        apiStore
	records   *store.Store // nullable in conversation-only tests
	memoryDir string       // memory/ (tests use a temp dir)
	runner    *runner.Runner
	engine    *daily.Engine                                           // the daily agent's check-ins; nil in tests that do not poll
	closer    *runner.Closer                                          // the day close for every character; nil in tests that do not poll
	catalog   *acp.Catalog                                            // detected models; nil in tests that never touch them
	now       func() time.Time                                        // injectable clock for tests
	coding    Coder                                                   // coding tasks; nil when no coder can work
	board     *board.Engine                                           // the project boards; nil in tests that do not use them
	cardDiff  func(ctx context.Context, cardID int64) (string, error) // latest coding diff for a reviewer
	turns     liveTurns                                               // chat and room turns running now
}

// Coder runs coding tasks: a task thread's messages go to its open task.
type Coder interface {
	OpenTask(ctx context.Context, conversationID string) (store.CodeTask, bool, error)
	Turn(ctx context.Context, task store.CodeTask, c runner.Character, input, role string, emit func(runner.Event)) (runner.Result, error)
	Running(taskID int64) (time.Time, bool)
}

// SetCoding wires the coding engine.
func (s *Server) SetCoding(c Coder) { s.coding = c }

// SetBoard wires the project boards.
func (s *Server) SetBoard(b *board.Engine) { s.board = b }

// SetCardDiff gives a reviewer the newest coding diff of a card.
func (s *Server) SetCardDiff(fn func(ctx context.Context, cardID int64) (string, error)) {
	s.cardDiff = fn
}

// New serves the API for chars, backed by db. engine and closer drive the
// poll (/api/assistant/due); either may be nil when nothing polls.
func New(chars *character.Roster, db *store.Store, turns *runner.Runner, engine *daily.Engine, closer *runner.Closer, catalog *acp.Catalog) *Server {
	return &Server{roster: chars, db: db, records: db, runner: turns, engine: engine, closer: closer, catalog: catalog}
}

// available is the catalog's model ids; nil when no catalog is wired (tests
// that build &Server{} keep working, with the character's own model).
func (s *Server) available() []string {
	if s.catalog == nil {
		return nil
	}
	return s.catalog.Snapshot().IDs()
}

// settings is settings.tz and the day boundary; records is nil in tests.
func (s *Server) settings(ctx context.Context) runner.Settings {
	if s.records == nil {
		return runner.DefaultSettings()
	}
	return runner.LoadSettings(ctx, s.records)
}

// dailyConversation opens (or creates) the daily agent's thread for the
// current logical day.
func (s *Server) dailyConversation(ctx context.Context, agent character.Character) (store.Conversation, error) {
	set := s.settings(ctx)
	day := runner.LogicalDay(s.clock(), set.Loc, set.DayStartsAt)
	return s.db.CreateConversation(ctx, store.Conversation{
		ID: daily.DailyConversationID(day), CharacterID: agent.ID, Day: &day,
	})
}

// clock is the server's wall clock (runner.Now in production).
func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return runner.Now()
}

func (s *Server) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/characters", s.handleCharacters)
	mux.HandleFunc("POST /api/characters", s.handleCreateCharacter)
	mux.HandleFunc("POST /api/characters/draft", s.handleDraftCharacter)
	mux.HandleFunc("GET /api/characters/{id}/draft", s.handleCharacterDraft)
	mux.HandleFunc("PATCH /api/characters/{id}", s.handleUpdateCharacter)
	mux.HandleFunc("DELETE /api/characters/{id}", s.handleDeleteCharacter)
	mux.HandleFunc("GET /api/jobs", s.handleJobs)
	mux.HandleFunc("GET /api/marketplace", s.handleMarketplace)
	mux.HandleFunc("POST /api/marketplace/{id}", s.handleInstallAgent)
	mux.HandleFunc("DELETE /api/marketplace/{id}", s.handleUninstallAgent)
	mux.HandleFunc("POST /api/conversations", s.handleCreateConversation)
	mux.HandleFunc("GET /api/conversations", s.handleListConversations)
	mux.HandleFunc("POST /api/conversations/import", s.handleImportConversation)
	mux.HandleFunc("GET /api/conversations/{id}/messages", s.handleMessages)
	mux.HandleFunc("POST /api/conversations/{id}/messages", s.handlePostMessage)
	mux.HandleFunc("POST /api/conversations/{id}/stop", s.handleStopConversation)

	mux.HandleFunc("POST /api/rooms", s.handleCreateRoom)
	mux.HandleFunc("GET /api/rooms", s.handleListRooms)
	mux.HandleFunc("GET /api/rooms/{id}/messages", s.handleRoomMessages)
	mux.HandleFunc("POST /api/rooms/{id}/messages", s.handlePostRoomMessage)
	mux.HandleFunc("POST /api/rooms/{id}/stop", s.handleStopRoom)
	mux.HandleFunc("POST /api/rooms/{id}/members", s.handleAddRoomMember)
	mux.HandleFunc("DELETE /api/rooms/{id}/members/{cid}", s.handleRemoveRoomMember)
	mux.HandleFunc("POST /api/rooms/{id}/sessions", s.handleNewRoomSession)
	mux.HandleFunc("PATCH /api/rooms/{id}", s.handleRenameRoom)
	mux.HandleFunc("DELETE /api/rooms/{id}", s.handleDeleteRoom)

	// The Today panel's records are daily.API's (main.go mounts it).
	mux.HandleFunc("GET /api/models", s.handleModels)
	mux.HandleFunc("POST /api/models/refresh", s.handleRefreshModels)

	mux.HandleFunc("GET /api/assistant/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/assistant/settings", s.handlePutSettings)
	mux.HandleFunc("GET /api/assistant/due", s.handleDue)

	mux.HandleFunc("GET /api/memory/facts", s.handleListFacts)
	mux.HandleFunc("PATCH /api/memory/facts/{id}", s.handlePatchFact)
	mux.HandleFunc("GET /api/memory/facts/{id}/history", s.handleFactHistory)
	mux.HandleFunc("POST /api/memory/facts/{id}/forget", s.handleForgetFact)
	mux.HandleFunc("GET /api/memory/search", s.handleMemorySearch)
	mux.HandleFunc("POST /api/memory/messages/{id}/forget", s.handleForgetMessage)
	mux.HandleFunc("POST /api/memory/days/{day}/forget", s.handleForgetDay)
	mux.HandleFunc("GET /api/memory/profile", s.handleGetProfile)
	mux.HandleFunc("PUT /api/memory/profile", s.handlePutProfile)
}

func (s *Server) handleCharacters(w http.ResponseWriter, r *http.Request) {
	list := s.roster.All()
	available, defaultModel := s.characterDefaults(r.Context())
	public := make([]map[string]any, 0, len(list))
	for _, c := range list {
		public = append(public, s.publicCharacter(c, available, defaultModel))
	}
	writeJSON(w, http.StatusOK, public)
}

// characterDefaults is the catalog and the default model it resolves to, read
// once per request.
func (s *Server) characterDefaults(ctx context.Context) (available []string, defaultModel string) {
	available = s.available()
	return available, runner.DefaultModel(available, s.settings(ctx).DefaultModel)
}

// publicCharacter is what the browser sees of a character: no persona or tools.
// custom marks one made in the app, which the UI may edit and delete;
// marketplace one the UI may uninstall; daily the one that keeps the day.
// effectiveModel is what a turn would use now, so the header can say when the
// character's own model is not available.
func (s *Server) publicCharacter(c character.Character, available []string, defaultModel string) map[string]any {
	provider, model, _ := character.ResolveModel(c, "", available, defaultModel)
	return map[string]any{
		"id": c.ID, "name": c.Name, "ui": c.UI, "model": character.Choice(c.Provider, c.Model),
		"effectiveModel": character.Choice(provider, model),
		"discretion":     character.DiscretionOf(c), "custom": s.roster.Custom(c.ID),
		"marketplace": s.roster.Marketplace(c.ID), "daily": c.Daily, "coding": c.Coding, "job": c.Job,
	}
}

type createConversationRequest struct {
	CharacterID string `json:"characterId"`
}

func (s *Server) handleCreateConversation(w http.ResponseWriter, r *http.Request) {
	var req createConversationRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	c, ok := s.roster.Get(req.CharacterID)
	if !ok {
		http.Error(w, "unknown character", http.StatusBadRequest)
		return
	}
	// The daily agent has one thread per day (D5); "new chat" means today's.
	// When the day changed hands today the thread is the previous keeper's,
	// so the new keeper gets an ordinary thread until tomorrow.
	if c.Daily {
		conv, err := s.dailyConversation(r.Context(), c)
		if err != nil {
			serverError(w, "open today's thread", err)
			return
		}
		if conv.CharacterID == c.ID {
			writeJSON(w, http.StatusOK, conversationJSON(conv))
			return
		}
	}

	conv, err := s.db.CreateConversation(r.Context(), store.Conversation{
		ID: newConversationID(), CharacterID: req.CharacterID,
	})
	if err != nil {
		serverError(w, "create conversation", err)
		return
	}
	writeJSON(w, http.StatusCreated, conversationJSON(conv))
}

func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request) {
	characterID := r.URL.Query().Get("characterId")
	if _, ok := s.roster.Get(characterID); !ok {
		http.Error(w, "unknown character", http.StatusBadRequest)
		return
	}
	limit := queryInt(r, "limit", 50)
	if limit < 1 || limit > 200 {
		http.Error(w, "bad limit", http.StatusBadRequest)
		return
	}

	convs, err := s.db.ListConversations(r.Context(), characterID, limit)
	if err != nil {
		serverError(w, "list conversations", err)
		return
	}
	out := make([]map[string]any, 0, len(convs))
	for _, c := range convs {
		out = append(out, conversationJSON(c))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !conversationIDRe.MatchString(id) {
		http.Error(w, "bad conversation id", http.StatusBadRequest)
		return
	}
	after := int64(queryInt(r, "after", 0))
	limit := queryInt(r, "limit", 200)
	if limit < 1 || limit > 1000 {
		http.Error(w, "bad limit", http.StatusBadRequest)
		return
	}
	// A stale browser id (e.g. after a database reset) must be distinguishable
	// from an empty chat, so the UI can create a new conversation.
	if _, err := s.db.GetConversation(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unknown conversation", http.StatusNotFound)
		return
	} else if err != nil {
		serverError(w, "get conversation", err)
		return
	}

	msgs, err := s.db.Messages(r.Context(), id, after, limit)
	if err != nil {
		serverError(w, "get messages", err)
		return
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, messageJSON(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out, "running": s.turns.running("conv:" + id)})
}

type postMessageRequest struct {
	Content string `json:"content"`
	Model   string `json:"model"`
}

func (s *Server) handlePostMessage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !conversationIDRe.MatchString(id) {
		http.Error(w, "bad conversation id", http.StatusBadRequest)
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

	conv, err := s.db.GetConversation(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unknown conversation", http.StatusNotFound)
		return
	}
	if err != nil {
		serverError(w, "get conversation", err)
		return
	}
	// A room copy is a member's view of a group chat; writing to it 1:1 would
	// put private words where the room's members can read them.
	if strings.HasPrefix(conv.ID, "room:") {
		http.Error(w, "that is a room's conversation; post to the room", http.StatusBadRequest)
		return
	}
	// A card run is one background turn, not a chat. Read it, don't write to it.
	if strings.HasPrefix(conv.ID, "card_run:") {
		http.Error(w, "This is a card run; it has no chat.", http.StatusConflict)
		return
	}
	c, ok := s.roster.Get(conv.CharacterID)
	if !ok {
		http.Error(w, "unknown character", http.StatusBadRequest)
		return
	}
	available := s.available()
	set := s.settings(r.Context())
	provider, model, err := character.ResolveModel(c, req.Model, available, runner.DefaultModel(available, set.DefaultModel))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	stream := newStream(w)
	char := character.ToAssistant(c, provider, model)

	// A task's thread is the task: an ended task takes no more messages, or its
	// thread would turn into a 1:1 chat.
	if strings.HasPrefix(conv.ID, "task:") {
		if s.coding == nil {
			http.Error(w, "This task has ended.", http.StatusConflict)
			return
		}
		task, open, err := s.coding.OpenTask(r.Context(), conv.ID)
		if err != nil {
			serverError(w, "open task", err)
			return
		}
		if !open {
			http.Error(w, "This task has ended.", http.StatusConflict)
			return
		}
		s.codingTurn(w, r, stream, task, char, req.Content, "user")
		return
	}

	lt, ok := s.turns.start("conv:"+conv.ID, r)
	if !ok {
		http.Error(w, "Still replying. Stop it or wait for it to finish.", http.StatusConflict)
		return
	}
	s.detachedTurn(r, stream, lt, func(ctx context.Context, emit func(runner.Event)) (any, error) {
		res, err := s.runner.Turn(ctx, runner.TurnRequest{
			ConversationID: conv.ID,
			Character:      char,
			Input:          req.Content,
			Model:          model,
		}, emit)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"type": "done", "runId": res.RunID,
			"userMessageId": res.UserMessageID, "assistantMessageId": res.AssistantMessageID,
		}, nil
	})
}

// codingTurn runs one task turn on the stream and ends it like a chat turn.
// The turn doesn't belong to the request: leaving the chat or reloading only
// ends the stream, the turn runs on (Stop is the task's own endpoint) and the
// card catches up from the task's stored events.
func (s *Server) codingTurn(w http.ResponseWriter, r *http.Request, stream *ndjsonStream, task store.CodeTask, c runner.Character, input, role string) {
	relay := &relay{to: stream.event}
	type result struct {
		res runner.Result
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := s.runTaskTurn(context.WithoutCancel(r.Context()), task, c, input, role, relay.send)
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("task %d: %v", task.ID, err)
		}
		done <- result{res, err}
	}()
	select {
	case out := <-done:
		if out.err != nil {
			if !errors.Is(out.err, context.Canceled) {
				stream.send(runner.Event{Type: "error", Message: out.err.Error()})
			}
			return
		}
		stream.send(map[string]any{
			"type": "done", "runId": out.res.RunID, "taskId": task.ID,
			"userMessageId": out.res.UserMessageID, "assistantMessageId": out.res.AssistantMessageID,
		})
	case <-r.Context().Done():
		relay.detach()
	}
}

// relay forwards a turn's events to its stream until the stream goes away.
type relay struct {
	mu sync.Mutex
	to func(runner.Event)
}

func (r *relay) send(e runner.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.to != nil {
		r.to(e)
	}
}

// detach waits out a write in progress: the handler may return after it.
func (r *relay) detach() {
	r.mu.Lock()
	r.to = nil
	r.mu.Unlock()
}

type importMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type importRequest struct {
	CharacterID string          `json:"characterId"`
	SessionID   string          `json:"sessionId"`
	Messages    []importMessage `json:"messages"`
}

// handleImportConversation stores a browser localStorage chat once. The old
// session id becomes the conversation id, so a retry is a no-op.
func (s *Server) handleImportConversation(w http.ResponseWriter, r *http.Request) {
	var req importRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if _, ok := s.roster.Get(req.CharacterID); !ok {
		http.Error(w, "unknown character", http.StatusBadRequest)
		return
	}
	if !sessionIDRe.MatchString(req.SessionID) {
		http.Error(w, "bad sessionId", http.StatusBadRequest)
		return
	}
	if len(req.Messages) == 0 || len(req.Messages) > 5000 {
		http.Error(w, "messages must have 1-5000 items", http.StatusBadRequest)
		return
	}
	for _, m := range req.Messages {
		if (m.Role != "user" && m.Role != "assistant") || len(m.Content) > maxMessageChars {
			http.Error(w, "bad message", http.StatusBadRequest)
			return
		}
	}

	existing, err := s.db.GetConversation(r.Context(), req.SessionID)
	switch {
	case err == nil:
		if existing.CharacterID != req.CharacterID {
			http.Error(w, "conversation belongs to another character", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": existing.ID, "imported": false})
		return
	case !errors.Is(err, store.ErrNotFound):
		serverError(w, "get conversation", err)
		return
	}

	if _, err := s.db.CreateConversation(r.Context(), store.Conversation{
		ID: req.SessionID, CharacterID: req.CharacterID,
	}); err != nil {
		serverError(w, "create conversation", err)
		return
	}
	for _, m := range req.Messages {
		if _, err := s.db.AddMessage(r.Context(), store.Message{
			ConversationID: req.SessionID, Role: m.Role, Content: m.Content,
		}); err != nil {
			serverError(w, "import message", err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": req.SessionID, "imported": true, "messages": len(req.Messages)})
}

type ndjsonStream struct {
	enc    *json.Encoder
	rc     *http.ResponseController
	broken bool
}

func newStream(w http.ResponseWriter) *ndjsonStream {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	return &ndjsonStream{enc: json.NewEncoder(w), rc: http.NewResponseController(w)}
}

func (s *ndjsonStream) event(e runner.Event) { s.send(e) }

func (s *ndjsonStream) send(e any) {
	if s.broken {
		return
	}
	if err := s.enc.Encode(e); err != nil {
		s.broken = true
		return
	}
	if err := s.rc.Flush(); err != nil {
		s.broken = true
	}
}

func conversationJSON(c store.Conversation) map[string]any {
	out := map[string]any{
		"id": c.ID, "characterId": c.CharacterID,
		"createdAt": c.CreatedAt, "updatedAt": c.UpdatedAt,
	}
	if c.Day != nil {
		out["day"] = c.Day.Format("2006-01-02")
	}
	if c.Preview != "" {
		out["preview"] = c.Preview
	}
	return out
}

func messageJSON(m store.Message) map[string]any {
	out := map[string]any{
		"id": m.ID, "role": m.Role, "content": m.Content, "createdAt": m.CreatedAt,
	}
	if len(m.ToolCalls) > 0 && string(m.ToolCalls) != "null" {
		out["toolCalls"] = json.RawMessage(m.ToolCalls)
	}
	if m.ToolCallID != "" {
		out["toolCallId"] = m.ToolCallID
	}
	if m.RunID != nil {
		out["runId"] = *m.RunID
	}
	if m.Speaker != "" {
		out["speaker"] = m.Speaker
	}
	return out
}

func newConversationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return hex.EncodeToString(b[:])
}

// The JSON helpers are shared with the capability packages (httpx).
var (
	writeJSON   = httpx.WriteJSON
	serverError = httpx.ServerError
	queryInt    = httpx.QueryInt
	pathInt     = httpx.PathInt
	recordError = httpx.RecordError
)

// projectBlock is a coder's view of its project: where the work happens, and
// its own open task there.
func projectBlock(p store.Project, open *store.CodeTask, lastActive time.Time, running bool) string {
	kind := "a folder"
	if p.IsGit {
		kind = "a git repo"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n<project>\nYou are in the project %q (%s at %s). You can't see its files from chat. "+
		"Work starts from a card on this project's board: create one with create_card, assigned to you, in a work column; "+
		"the app then opens a coding task for the card inside that folder.\n",
		p.Name, kind, p.Path)
	if open != nil {
		fmt.Fprintf(&b, "Your open task #%d: %s\n", open.ID, open.Goal)
		if running {
			b.WriteString("You are working on it now.\n")
		} else {
			fmt.Fprintf(&b, "Last active %s.\n", lastActive.Format("15:04"))
		}
	}
	b.WriteString("</project>\n")
	return b.String()
}

// runTaskTurn runs one turn of a task and tells the project chat when the
// turn ended it (finish_task): the summary is posted as the coder's message.
func (s *Server) runTaskTurn(ctx context.Context, task store.CodeTask, c runner.Character, input, role string, emit func(runner.Event)) (runner.Result, error) {
	res, err := s.coding.Turn(ctx, task, c, input, role, emit)

	after := context.WithoutCancel(ctx)
	now, gerr := s.db.GetCodeTask(after, task.ID)
	if s.board != nil && task.CardID != 0 {
		if berr := s.board.TaskEnded(after, task.ID); berr != nil {
			log.Printf("task %d: board: %v", task.ID, berr)
		}
	}
	if gerr == nil && task.Status == "open" && now.Status == "done" {
		if p, perr := s.db.GetProject(after, task.ProjectID); perr == nil {
			if room, rerr := s.db.GetRoom(after, p.RoomID); rerr == nil {
				if perr := s.runner.PostToRoom(after, room, task.CharacterID, fmt.Sprintf("Finished task #%d: %s", task.ID, now.Summary)); perr != nil {
					log.Printf("task %d: posting the summary: %v", task.ID, perr)
				}
			}
		}
	}
	return res, err
}

// RunCardTask starts one board-created coding task. The board passes the card
// context as the trigger; the task turn then runs in its own thread.
func (s *Server) RunCardTask(ctx context.Context, card store.Card, task store.CodeTask, c character.Character, input string) {
	if s.coding == nil {
		log.Printf("card %d: no coding engine for task %d", card.ID, task.ID)
		return
	}
	available := s.available()
	set := s.settings(ctx)
	provider, model, err := character.ResolveModel(c, "", available, runner.DefaultModel(available, set.DefaultModel))
	if err != nil {
		log.Printf("card %d: task %d: %v", card.ID, task.ID, err)
		s.failCardTask(ctx, task, err.Error())
		return
	}
	char := character.ToAssistant(c, provider, model)
	if _, err := s.runTaskTurn(context.WithoutCancel(ctx), task, char, input, "trigger", func(runner.Event) {}); err != nil {
		log.Printf("card %d: task %d: %v", card.ID, task.ID, err)
		// Stop cancels a turn and deliberately leaves the task open, so the
		// user can keep talking in its thread. Only a real failure ends it.
		if !errors.Is(err, context.Canceled) {
			s.failCardTask(ctx, task, err.Error())
		}
	}
}

// failCardTask ends a task whose worker could not even start, or whose turn
// returned a real error while the task was still open. The reason is kept as
// the task summary so the card can say why it stopped. Without this the card
// stays Working with nothing running it.
func (s *Server) failCardTask(ctx context.Context, task store.CodeTask, reason string) {
	ctx = context.WithoutCancel(ctx)
	now, err := s.db.GetCodeTask(ctx, task.ID)
	if err != nil || now.Status != "open" {
		return
	}
	if reason == "" {
		reason = "the worker failed"
	}
	// Set the summary before CloseTask: CloseTask ends the row without one.
	if s.records != nil {
		if err := s.records.EndCodeTask(ctx, task.ID, "failed", reason); err != nil {
			log.Printf("card %d: task %d: failing a run: %v", task.CardID, task.ID, err)
		}
	}
	if closer, ok := s.coding.(interface {
		CloseTask(context.Context, int64, string) error
	}); ok {
		if err := closer.CloseTask(ctx, task.ID, "failed"); err != nil {
			log.Printf("card %d: task %d: closing a failed run: %v", task.CardID, task.ID, err)
		}
		return
	}
	if s.board != nil {
		if err := s.board.TaskEnded(ctx, task.ID); err != nil {
			log.Printf("card %d: task %d: board after a failed run: %v", task.CardID, task.ID, err)
		}
	}
}

// RunCard runs one non-coding worker's card turn. The board starts it in its
// own conversation, so it never takes the room lock; the result is written on
// the card by finish_card or send_back.
func (s *Server) RunCard(ctx context.Context, card store.Card, run store.CardRun, c character.Character, input string) error {
	if s.runner == nil {
		return errors.New("no turn runner")
	}
	available := s.available()
	set := s.settings(ctx)
	provider, model, err := character.ResolveModel(c, "", available, runner.DefaultModel(available, set.DefaultModel))
	if err != nil {
		return err
	}
	char := character.ToAssistant(c, provider, model)
	project, err := s.db.GetProject(ctx, card.ProjectID)
	if err != nil {
		return err
	}
	room, err := s.db.GetRoom(ctx, project.RoomID)
	if err != nil {
		return err
	}
	names := map[string]string{"me": "the user"}
	listeners := make([]string, 0, len(room.Members))
	participants := make([]string, 0, len(room.Members))
	for _, id := range room.Members {
		name := id
		if member, ok := s.roster.Get(id); ok {
			name = member.Name
		}
		names[id] = name
		participants = append(participants, id)
		if id != card.Assignee {
			listeners = append(listeners, name)
		}
	}
	boardText := ""
	if s.board != nil {
		if text, err := s.board.Prompt(ctx, project.ID); err == nil {
			boardText = text
		} else {
			log.Printf("card run %d: board prompt: %v", run.ID, err)
		}
	}
	text := input
	if strings.TrimSpace(project.Path) != "" {
		text += fmt.Sprintf("\nThe project folder is %s. You can list and read files inside it with list_files and read_file; you cannot write, run commands or use git.\n", project.Path)
		if s.cardDiff != nil {
			diff, err := s.cardDiff(ctx, card.ID)
			if err != nil {
				log.Printf("card run %d: diff: %v", run.ID, err)
			}
			if diff != "" {
				const maxDiff = 20_000
				if len(diff) > maxDiff {
					diff = diff[:maxDiff] + "\n… (diff cut)"
				}
				text += "\n<diff>\nThe latest coding task's diff:\n" + diff + "\n</diff>\n"
			}
		}
	}
	_, err = s.runner.Turn(ctx, runner.TurnRequest{
		ConversationID: run.ConversationID, Character: char, Input: text, Kind: "card", Role: "trigger",
		CardID: card.ID, BoardProject: project.ID, Board: boardText, Folder: project.Path,
		Speaker: "me", Names: names, Listeners: listeners, Participants: participants,
	}, func(runner.Event) {})
	return err
}

// startNewTasks starts the tasks a project-chat turn opened: each one is
// claimed atomically, announced in the project chat, and runs in its own
// thread. The turn does not block the chat.
func (s *Server) startNewTasks(ctx context.Context, p store.Project, chars map[string]runner.Character) {
	if s.coding == nil {
		return
	}
	tasks, err := s.db.ClaimNewCodeTasks(ctx, p.ID)
	if err != nil {
		log.Printf("project %d: claiming new tasks: %v", p.ID, err)
		return
	}
	if len(tasks) == 0 {
		return
	}
	room, err := s.db.GetRoom(ctx, p.RoomID)
	if err != nil {
		log.Printf("project %d: its room: %v", p.ID, err)
		return
	}
	for _, task := range tasks {
		c, ok := chars[task.CharacterID]
		if !ok {
			log.Printf("task %d: coder %q is not in the room", task.ID, task.CharacterID)
			continue
		}
		if err := s.runner.PostToRoom(ctx, room, task.CharacterID, fmt.Sprintf("Started task #%d: %s", task.ID, task.Goal)); err != nil {
			log.Printf("task %d: posting the start: %v", task.ID, err)
			continue
		}
		go s.runTaskTurn(context.WithoutCancel(ctx), task, c, fmt.Sprintf("Begin task #%d: %s", task.ID, task.Goal), "trigger", func(runner.Event) {})
	}
}
