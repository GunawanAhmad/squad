package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"squad/board"
	"squad/character"
	"squad/llm"
	"squad/runner"
	"squad/store"
)

type startedCardRun struct {
	card  store.Card
	task  store.CodeTask
	input string
	ch    character.Character
}

func TestProjectChatCreatesCardAndStartsIt(t *testing.T) {
	coder := &fakeCoder{}
	s, db, fake := projectServer(t, coder, llm.FakeStep{
		Exec: []llm.FakeExec{{Call: llm.ToolCall{
			Name:      "create_card",
			Arguments: `{"title":"Add a README line","description":"Explain how to run it.","assignee":"Dev","column":"Doing"}`,
		}}},
		Text: "I filed it on the board.",
	})
	var mu sync.Mutex
	runs := make(chan startedCardRun, 1)
	be := &board.Engine{Store: db, Roster: s.roster}
	be.RunTask = func(_ context.Context, card store.Card, task store.CodeTask, c character.Character, input string) {
		mu.Lock()
		runs <- startedCardRun{card: card, task: task, input: input, ch: c}
		mu.Unlock()
	}
	s.SetBoard(be)

	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, s.handler(), "POST", "/api/rooms/"+p.RoomID+"/messages", `{"content":"@Dev add a README line"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	var run startedCardRun
	select {
	case run = <-runs:
	case <-time.After(5 * time.Second):
		t.Fatal("the card never started a task")
	}
	if run.ch.ID != "dev" || run.task.CardID != run.card.ID || run.task.StartedAt == nil {
		t.Fatalf("run: %+v", run)
	}
	if !strings.Contains(run.input, "Add a README line") || !strings.Contains(run.input, "Explain how to run it.") {
		t.Fatalf("card context: %q", run.input)
	}
	card, err := db.GetCard(ctx, run.card.ID)
	if err != nil || card.State != "working" || card.Title != "Add a README line" {
		t.Fatalf("card: %+v, %v", card, err)
	}
	events, err := db.CardEvents(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	var started bool
	for _, e := range events {
		if e.Kind == "run_started" && e.TaskID != nil && *e.TaskID == run.task.ID {
			started = true
		}
	}
	if !started {
		t.Fatalf("no run_started event: %+v", events)
	}

	// The room turn itself offered the board tool and not the coding one.
	names := toolNames(t, fake.Requests(), 0)
	for _, name := range names {
		if name == "start_task" {
			t.Fatalf("the project chat still offers start_task: %v", names)
		}
	}
}

func TestCardTaskEndMovesTheCard(t *testing.T) {
	s, db, _ := projectServer(t, &fakeCoder{began: make(chan struct{}, 1)})
	coder := s.coding.(*fakeCoder)
	coder.mu.Lock()
	coder.onTurn = func(ctx context.Context, task store.CodeTask) {
		if err := db.EndCodeTask(ctx, task.ID, "done", "Added the line"); err != nil {
			t.Errorf("ending the task: %v", err)
		}
	}
	coder.mu.Unlock()

	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	doing, err := db.BoardColumns(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	var doingID int64
	for _, c := range doing {
		if c.Name == "Doing" {
			doingID = c.ID
		}
	}
	card, err := db.CreateCard(ctx, store.Card{
		ProjectID: p.ID, ColumnID: doingID, Title: "Line", Assignee: "dev", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	be := &board.Engine{Store: db, Roster: s.roster}
	be.RunTask = s.RunCardTask
	s.SetBoard(be)

	if err := be.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-coder.began:
	case <-time.After(5 * time.Second):
		t.Fatal("the task turn never ran")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := db.GetCard(ctx, card.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State == "idle" && got.ColumnID != doingID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("card never moved: %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	results, err := db.CardResults(ctx, card.ID)
	if err != nil || len(results) != 1 || results[0].Text != "Added the line" {
		t.Fatalf("results: %+v, %v", results, err)
	}
	if n, err := db.NeedsYou(ctx, p.ID); err != nil || n != 1 {
		t.Fatalf("needs you: %d, %v (want the Sign off gate)", n, err)
	}
}

func TestProjectRoomHasTheBoardPrompt(t *testing.T) {
	s, db, fake := projectServer(t, &fakeCoder{}, llm.FakeStep{Text: "The board is here."}, llm.FakeStep{Text: "A direct answer."})
	be := &board.Engine{Store: db, Roster: s.roster}
	s.SetBoard(be)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, s.handler(), "POST", "/api/rooms/"+p.RoomID+"/messages", `{"content":"@Dev what's on the board?"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	system := fake.Requests()[0].System
	if !strings.Contains(system, "<board>") || !strings.Contains(system, "To do") || !strings.Contains(system, "Doing") {
		t.Fatalf("project room prompt:\n%s", system)
	}
	if !strings.Contains(system, "create_card") {
		t.Fatalf("project room prompt lacks create_card:\n%s", system)
	}

	direct := runner.Character{ID: "dev", Name: "Dev", Provider: "opencode", Model: "fake-model",
		Persona: "You are Dev.", Tools: []string{"remember"}}
	if _, err := s.runner.Turn(ctx, runner.TurnRequest{ConversationID: "dm-board-test", Character: direct, Input: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fake.Requests()[1].System, "<board>") {
		t.Fatalf("a 1:1 prompt got the board:\n%s", fake.Requests()[1].System)
	}
}

func TestChatFailureStillStartsTheCard(t *testing.T) {
	s, db, _ := projectServer(t, &fakeCoder{},
		llm.FakeStep{
			Exec: []llm.FakeExec{{Call: llm.ToolCall{
				Name:      "create_card",
				Arguments: `{"title":"Cut off","description":"The chat stopped after this.","assignee":"ria","column":"Doing"}`,
			}}},
			Err: errors.New("the model stopped after creating the card"),
		},
		llm.FakeStep{
			Exec: []llm.FakeExec{{Call: llm.ToolCall{Name: "finish_card", Arguments: `{"result":"carried on"}`}}},
			Text: "Done.",
		},
	)
	boardTestEngine(t, s, db)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Research"}, []string{"ria"})
	if err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, s.handler(), "POST", "/api/rooms/"+p.RoomID+"/messages", `{"content":"file a card"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		cards, err := db.ProjectCards(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(cards) == 1 {
			card := cards[0]
			if card.State == "idle" && card.ColumnID != 0 {
				cols, _ := db.BoardColumns(ctx, p.ID)
				for _, col := range cols {
					if col.ID == card.ColumnID && col.Name == "Sign off" {
						return
					}
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the card made before the chat error never ran: %+v", cards)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
