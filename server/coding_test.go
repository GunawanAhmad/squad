package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"squad/character"
	"squad/coding"
	"squad/llm"
	"squad/runner"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

// fakeCoder stands in for the coding engine. open is the task a task thread
// serves; Turn is one task turn and may end the task (onTurn).
type fakeCoder struct {
	mu      sync.Mutex
	open    *store.CodeTask
	asked   int
	inputs  []string
	roles   []string
	lastAt  time.Time
	running bool
	began   chan struct{} // one value per Turn
	onTurn  func(ctx context.Context, task store.CodeTask)
	// hold, when set, makes Turn wait for it after its first event; the
	// turn's context goes to started.
	hold    chan struct{}
	started chan context.Context
	ended   chan error
}

func (f *fakeCoder) OpenTask(_ context.Context, conversationID string) (store.CodeTask, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.open == nil || f.open.ConversationID != conversationID {
		return store.CodeTask{}, false, nil
	}
	return *f.open, true, nil
}

func (f *fakeCoder) Running(int64) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastAt, f.running
}

func (f *fakeCoder) Turn(ctx context.Context, task store.CodeTask, _ runner.Character, input, role string, emit func(runner.Event)) (runner.Result, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, input)
	f.roles = append(f.roles, role)
	fn := f.onTurn
	f.mu.Unlock()
	if f.began != nil {
		f.began <- struct{}{}
	}
	if fn != nil {
		fn(ctx, task)
	}
	if f.hold != nil {
		emit(runner.Event{Type: "text", Delta: "working"})
		f.started <- ctx
		<-f.hold
		emit(runner.Event{Type: "text", Delta: "after the browser left"})
		f.ended <- ctx.Err()
	}
	emit(runner.Event{Type: "task", Data: json.RawMessage(`{"kind":"turn_done"}`)})
	return runner.Result{}, nil
}

// projectServer is a real store (start_task writes there) with the coding
// tools registered, following testServer and newRecordServer.
func projectServer(t *testing.T, coder Coder, steps ...llm.FakeStep) (*Server, *store.Store, *llm.Fake) {
	t.Helper()
	db := storetest.New(t)
	reg := tools.New()
	coding.Register(reg)
	fake := llm.NewFake(steps...)
	turns := runner.New(runner.Config{
		Store: db, Tools: reg, DB: db,
		Models: map[string]llm.Model{
			string(llm.OpenCodeProvider): fake,
			string(llm.ClaudeProvider):   fake,
		},
		Memory:   func(string) string { return "" },
		Now:      func() time.Time { return testNow },
		Location: time.UTC,
	})
	chars := character.NewRoster([]character.Character{
		{ID: "dev", Name: "Dev", Persona: "You are Dev.", Model: "fake-model", Coding: true,
			Tools: []string{"start_task", "finish_task"}},
		{ID: "ria", Name: "Ria", Persona: "You are Ria.", Model: "fake-model", Tools: []string{"remember"}},
		{ID: "sam", Name: "Sam", Persona: "You are Sam.", Model: "fake-model", Tools: []string{"remember"}},
	}, reg)
	s := &Server{
		roster: chars, db: db, records: db, runner: turns, memoryDir: t.TempDir(),
		now: func() time.Time { return testNow },
	}
	s.SetCoding(coder)
	return s, db, fake
}

func toolNames(t *testing.T, reqs []llm.Request, i int) []string {
	t.Helper()
	if i >= len(reqs) {
		t.Fatalf("requests: %d, want at least %d", len(reqs), i+1)
	}
	var out []string
	for _, spec := range reqs[i].Tools {
		out = append(out, spec.Name)
	}
	return out
}

// A DM is conversation only: no start_task, no task row.
func TestDMCannotStartWork(t *testing.T) {
	s, db, fake := projectServer(t, &fakeCoder{}, llm.FakeStep{Text: "Let's talk it through."})
	h := s.handler()
	id := createConversation(t, h, "dev")
	w := doJSON(t, h, "POST", "/api/conversations/"+id+"/messages", `{"content":"please change the login code"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	names := toolNames(t, fake.Requests(), 0)
	for _, name := range names {
		if name == "start_task" {
			t.Fatalf("a DM offered start_task: %v", names)
		}
	}
	tasks, err := db.OpenCodeTasks(context.Background())
	if err != nil || len(tasks) != 0 {
		t.Fatalf("a task row exists: %+v, %v", tasks, err)
	}
}

func TestEndedTaskThreadRefused(t *testing.T) {
	coder := &fakeCoder{}
	s, db, _ := projectServer(t, coder)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "fix it", Cwd: p.Path})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EndCodeTask(ctx, task.ID, "done", "fixed"); err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, s.handler(), "POST", "/api/conversations/"+task.ConversationID+"/messages", `{"content":"more"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "This task has ended.") {
		t.Fatalf("post to an ended thread: %d %s", w.Code, w.Body)
	}
	if len(coder.inputs) != 0 {
		t.Fatalf("an ended task took a turn: %v", coder.inputs)
	}
}

func TestDeleteProjectRoomRefused(t *testing.T) {
	s, db, _ := projectServer(t, &fakeCoder{})
	p, err := db.CreateProject(context.Background(), store.Project{Name: "Shop"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, s.handler(), "DELETE", "/api/rooms/"+p.RoomID, "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Delete the project instead.") {
		t.Fatalf("delete project room: %d %s", w.Code, w.Body)
	}
}

// Asking a coder for work in the project's chat creates the task in the
// project's folder, posts the start into the chat, and runs the task's own
// turn with the trigger role.
func TestProjectChatStartsTask(t *testing.T) {
	coder := &fakeCoder{began: make(chan struct{}, 1)}
	s, db, _ := projectServer(t, coder, llm.FakeStep{
		Exec: []llm.FakeExec{{Call: llm.ToolCall{Name: "start_task", Arguments: `{"goal":"add a README line"}`}}},
		Text: "On it.",
	})
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, s.handler(), "POST", "/api/rooms/"+p.RoomID+"/messages", `{"content":"@Dev add a README line"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	events := decodeEvents(t, w.Body.Bytes())
	if last := events[len(events)-1]; last["type"] != "done" {
		t.Fatalf("stream did not end with done: %v", events)
	}

	task, err := db.OpenProjectTask(ctx, p.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if task.StartedAt == nil {
		t.Fatalf("the task was not claimed: %+v", task)
	}
	select {
	case <-coder.began:
	case <-time.After(5 * time.Second):
		t.Fatal("the task turn never ran")
	}
	coder.mu.Lock()
	inputs, roles := append([]string(nil), coder.inputs...), append([]string(nil), coder.roles...)
	coder.mu.Unlock()
	want := fmt.Sprintf("Begin task #%d: add a README line", task.ID)
	if len(inputs) != 1 || inputs[0] != want || roles[0] != "trigger" {
		t.Fatalf("task turn: %v %v (want %q trigger)", inputs, roles, want)
	}

	msgs, err := db.Messages(ctx, "room:"+p.RoomID+":me", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range msgs {
		if m.Content == fmt.Sprintf("Started task #%d: add a README line", task.ID) {
			if m.Role != "assistant" || m.Speaker != "dev" {
				t.Fatalf("start line: %+v", m)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("the room transcript lacks the start line: %+v", msgs)
	}
}

// A task's thread serves the task, not a 1:1 chat.
func TestTaskThreadGoesToTask(t *testing.T) {
	coder := &fakeCoder{}
	s, db, fake := projectServer(t, coder)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "fix it", Cwd: p.Path})
	if err != nil {
		t.Fatal(err)
	}
	coder.mu.Lock()
	coder.open = &task
	coder.mu.Unlock()

	w := doJSON(t, s.handler(), "POST", "/api/conversations/"+task.ConversationID+"/messages", `{"content":"also add a test"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	if len(fake.Requests()) != 0 {
		t.Fatal("the chat model ran for a task message")
	}
	if len(coder.inputs) != 1 || coder.inputs[0] != "also add a test" || coder.roles[0] != "user" {
		t.Fatalf("task turn: %v %v", coder.inputs, coder.roles)
	}
}

// When the task ends during its turn, the summary is posted into the project
// chat as the coder.
func TestFinishedTaskPostsSummary(t *testing.T) {
	coder := &fakeCoder{}
	s, db, _ := projectServer(t, coder)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "export CSV", Cwd: p.Path})
	if err != nil {
		t.Fatal(err)
	}
	coder.mu.Lock()
	coder.open = &task
	coder.onTurn = func(ctx context.Context, task store.CodeTask) {
		if err := db.EndCodeTask(ctx, task.ID, "done", "Added CSV export"); err != nil {
			t.Errorf("ending the task: %v", err)
		}
	}
	coder.mu.Unlock()

	w := doJSON(t, s.handler(), "POST", "/api/conversations/"+task.ConversationID+"/messages", `{"content":"finish up"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	msgs, err := db.Messages(ctx, "room:"+p.RoomID+":me", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("Finished task #%d: Added CSV export", task.ID)
	for _, m := range msgs {
		if m.Content == want {
			if m.Role != "assistant" || m.Speaker != "dev" {
				t.Fatalf("finish line: %+v", m)
			}
			return
		}
	}
	t.Fatalf("the room transcript lacks %q: %+v", want, msgs)
}

// A coder's room turn carries its own open task in this project.
func TestCoderSeesOwnOpenTask(t *testing.T) {
	coder := &fakeCoder{}
	s, db, fake := projectServer(t, coder, llm.FakeStep{Text: "It's nearly done."})
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "fix login", Cwd: p.Path})
	if err != nil {
		t.Fatal(err)
	}
	// Claim it so this room message does not start it again.
	if _, err := db.ClaimNewCodeTasks(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	coder.mu.Lock()
	coder.lastAt = testNow.Add(-time.Hour)
	coder.mu.Unlock()

	w := doJSON(t, s.handler(), "POST", "/api/rooms/"+p.RoomID+"/messages", `{"content":"@Dev how's it going?"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	system := fake.Requests()[0].System
	if !strings.Contains(system, fmt.Sprintf("Your open task #%d: fix login", task.ID)) {
		t.Fatalf("the project block lacks the open task:\n%s", system)
	}
	if !strings.Contains(system, "Last active") {
		t.Fatalf("the project block lacks the last activity:\n%s", system)
	}
}

func TestCharactersExposeCoding(t *testing.T) {
	s, _, _ := projectServer(t, &fakeCoder{})
	w := doJSON(t, s.handler(), "GET", "/api/characters", "")
	var got []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	for _, c := range got {
		if c["id"] == "dev" && c["coding"] != true {
			t.Fatalf("dev: %v", c)
		}
	}
}

// Leaving the chat (or reloading) must not stop a task turn: the browser
// going away only ends the stream; Stop is the task's own endpoint.
func TestTaskTurnOutlivesTheRequest(t *testing.T) {
	coder := &fakeCoder{
		hold: make(chan struct{}), started: make(chan context.Context, 1), ended: make(chan error, 1),
	}
	s, db, _ := projectServer(t, coder)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "fix it", Cwd: p.Path})
	if err != nil {
		t.Fatal(err)
	}
	coder.mu.Lock()
	coder.open = &task
	coder.mu.Unlock()
	h := s.handler()

	reqCtx, leave := context.WithCancel(context.Background())
	r := httptest.NewRequestWithContext(reqCtx, "POST", "/api/conversations/"+task.ConversationID+"/messages", strings.NewReader(`{"content":"also add a test"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	served := make(chan struct{})
	go func() { h.ServeHTTP(w, r); close(served) }()

	turnCtx := <-coder.started
	leave()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler kept the request open after the browser left")
	}
	if err := turnCtx.Err(); err != nil {
		t.Fatalf("the turn was cancelled with the request: %v", err)
	}
	body := w.Body.String() // the stream is finished: later events must not reach it
	close(coder.hold)
	if err := <-coder.ended; err != nil {
		t.Fatalf("the turn's context ended: %v", err)
	}
	if w.Body.String() != body {
		t.Fatalf("an event reached the finished stream: %q", w.Body.String())
	}
}
