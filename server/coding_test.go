package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"squad/character"
	"squad/llm"
	"squad/runner"
	"squad/store"
	"squad/tools"
)

// fakeCoder stands in for the coding engine: open is the task the chat has
// after the chat turn (or before it, when already set).
type fakeCoder struct {
	mu       sync.Mutex
	open     *store.CodeTask
	openNext *store.CodeTask // becomes open once the chat turn has run
	asked    int
	inputs   []string
	roles    []string
	project  int64
	// hold, when set, makes Turn wait for it after its first event; the
	// turn's context goes to started.
	hold    chan struct{}
	started chan context.Context
	ended   chan error
}

func (f *fakeCoder) OpenTask(_ context.Context, _ string) (store.CodeTask, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.open == nil && f.openNext != nil && f.asked > 1 {
		f.open = f.openNext
	}
	if f.open == nil {
		return store.CodeTask{}, false, nil
	}
	return *f.open, true, nil
}

func (f *fakeCoder) Project(_ context.Context, id int64) (store.CodeProject, error) {
	if id != 3 {
		return store.CodeProject{}, store.ErrNotFound
	}
	return store.CodeProject{ID: 3, Name: "guna", Path: "/home/u/code/guna", IsGit: true}, nil
}

func (f *fakeCoder) Turn(ctx context.Context, task store.CodeTask, _ runner.Character, input, role string, emit func(runner.Event)) (runner.Result, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, input)
	f.roles = append(f.roles, role)
	f.mu.Unlock()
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

func coderServer(t *testing.T, coder *fakeCoder, steps ...llm.FakeStep) (*Server, *llm.Fake) {
	t.Helper()
	s, _, fake := testServer(steps...)
	s.roster = character.NewRoster([]character.Character{
		{ID: "dev", Name: "Dev", Persona: "You are Dev.", Model: "fake-model", Coding: true},
		{ID: "ria", Name: "Ria", Persona: "You are Ria.", Model: "fake-model"},
	}, tools.New())
	s.SetCoding(coder)
	return s, fake
}

func TestCoderChatStartsTaskInSameStream(t *testing.T) {
	coder := &fakeCoder{openNext: &store.CodeTask{ID: 5, Goal: "fix it", Status: "open"}}
	s, _ := coderServer(t, coder, llm.FakeStep{Text: "Starting."})
	h := s.handler()
	id := createConversation(t, h, "dev")
	w := doJSON(t, h, "POST", "/api/conversations/"+id+"/messages", `{"content":"go fix it","projectId":3,"mode":"direct"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	events := decodeEvents(t, w.Body.Bytes())
	var kinds []string
	for _, ev := range events {
		kinds = append(kinds, ev["type"].(string))
	}
	if len(kinds) != 3 || kinds[0] != "text" || kinds[1] != "task" || kinds[2] != "done" {
		t.Fatalf("events: %v", kinds)
	}
	if len(coder.inputs) != 1 || coder.inputs[0] != "Begin task #5: fix it" || coder.roles[0] != "trigger" {
		t.Fatalf("task turn: %v %v", coder.inputs, coder.roles)
	}
}

func TestCoderChatWithOpenTaskGoesToTask(t *testing.T) {
	coder := &fakeCoder{open: &store.CodeTask{ID: 5, Goal: "fix it", Status: "open"}}
	s, fake := coderServer(t, coder)
	h := s.handler()
	id := createConversation(t, h, "dev")
	w := doJSON(t, h, "POST", "/api/conversations/"+id+"/messages", `{"content":"also add a test"}`)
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

func TestCoderChatKnowsPickedProject(t *testing.T) {
	s, fake := coderServer(t, &fakeCoder{}, llm.FakeStep{Text: "It's a web app."})
	h := s.handler()
	id := createConversation(t, h, "dev")
	w := doJSON(t, h, "POST", "/api/conversations/"+id+"/messages", `{"content":"what is guna about?","projectId":3,"mode":"direct"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests: %d", len(reqs))
	}
	for _, want := range []string{`"guna"`, "/home/u/code/guna", "start_task"} {
		if !strings.Contains(reqs[0].System, want) {
			t.Fatalf("system prompt lacks %q:\n%s", want, reqs[0].System)
		}
	}
}

func TestNonCoderIgnoresProject(t *testing.T) {
	coder := &fakeCoder{openNext: &store.CodeTask{ID: 5}}
	s, _ := coderServer(t, coder, llm.FakeStep{Text: "hi"})
	h := s.handler()
	id := createConversation(t, h, "ria")
	w := doJSON(t, h, "POST", "/api/conversations/"+id+"/messages", `{"content":"hi","projectId":3,"mode":"direct"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	if coder.asked != 0 || len(coder.inputs) != 0 {
		t.Fatalf("coder used for a non-coder: asked %d inputs %v", coder.asked, coder.inputs)
	}
}

func TestCharactersExposeCoding(t *testing.T) {
	s, _ := coderServer(t, &fakeCoder{})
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
		open: &store.CodeTask{ID: 5, Goal: "fix it", Status: "open"},
		hold: make(chan struct{}), started: make(chan context.Context, 1), ended: make(chan error, 1),
	}
	s, _ := coderServer(t, coder)
	h := s.handler()
	id := createConversation(t, h, "dev")

	ctx, leave := context.WithCancel(context.Background())
	r := httptest.NewRequestWithContext(ctx, "POST", "/api/conversations/"+id+"/messages", strings.NewReader(`{"content":"also add a test"}`))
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
