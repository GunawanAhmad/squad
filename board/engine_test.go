package board

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"squad/character"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

type fakeRun struct {
	mu   sync.Mutex
	runs []runCall
	ch   chan runCall
}

type runCall struct {
	card  store.Card
	task  store.CodeTask
	ch    character.Character
	input string
}

func newFakeRun() *fakeRun { return &fakeRun{ch: make(chan runCall, 20)} }

func (f *fakeRun) start(_ context.Context, card store.Card, task store.CodeTask, c character.Character, input string) {
	call := runCall{card: card, task: task, ch: c, input: input}
	f.mu.Lock()
	f.runs = append(f.runs, call)
	f.mu.Unlock()
	f.ch <- call
}

func (f *fakeRun) wait(t *testing.T) runCall {
	t.Helper()
	select {
	case call := <-f.ch:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never started")
		return runCall{}
	}
}

func (f *fakeRun) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.runs)
}

func buildEngine(t *testing.T, db *store.Store, fake *fakeRun) *Engine {
	t.Helper()
	reg := tools.New()
	roster := character.NewRoster([]character.Character{
		{ID: "dev", Name: "Dev", Model: "fake", Coding: true, Tools: []string{"start_task", "finish_task"}},
		{ID: "sam", Name: "Sam", Model: "fake", Coding: true, Tools: []string{"start_task", "finish_task"}},
		{ID: "ria", Name: "Ria", Model: "fake", Tools: []string{"remember"}},
	}, reg)
	return &Engine{Store: db, Roster: roster, RunTask: fake.start}
}

func newBoardProject(t *testing.T, db *store.Store, path string, members ...string) store.Project {
	t.Helper()
	p, err := db.CreateProject(context.Background(), store.Project{Name: "Shop", Path: path}, members)
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	return p
}

func testColumn(t *testing.T, db *store.Store, projectID int64, name string) store.BoardColumn {
	t.Helper()
	cols, err := db.BoardColumns(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no column %q", name)
	return store.BoardColumn{}
}

func testCard(t *testing.T, db *store.Store, p store.Project, column, assignee, title string) store.Card {
	t.Helper()
	card, err := db.CreateCard(context.Background(), store.Card{
		ProjectID: p.ID, ColumnID: testColumn(t, db, p.ID, column).ID,
		Title: title, Description: "The description of " + title, Assignee: assignee, CreatedBy: "me",
	})
	if err != nil {
		t.Fatalf("card: %v", err)
	}
	return card
}

func eventsOf(t *testing.T, db *store.Store, cardID int64, kind string) []store.CardEvent {
	t.Helper()
	events, err := db.CardEvents(context.Background(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.CardEvent
	for _, e := range events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func TestFirstColumnAndGateAndDoneNeverStart(t *testing.T) {
	db := storetest.New(t)
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "dev")
	todo := testCard(t, db, p, "To do", "dev", "backlog")
	gate := testCard(t, db, p, "Sign off", "dev", "sign")
	done := testCard(t, db, p, "Done", "dev", "finished")

	if err := e.StartCard(context.Background(), todo.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.StartCard(context.Background(), gate.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.StartCard(context.Background(), done.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.ReconcileProject(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if fake.count() != 0 {
		t.Fatalf("a card outside a work column started: %+v", fake.runs)
	}
	if n, err := db.NeedsYou(context.Background(), p.ID); err != nil || n != 1 {
		t.Fatalf("needs you: %d, %v (want the gate only)", n, err)
	}
}

func TestCoderInWorkColumnStartsATask(t *testing.T) {
	db := storetest.New(t)
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "dev")
	card := testCard(t, db, p, "Doing", "dev", "Fix the login bug")

	if err := e.StartCard(context.Background(), card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	if call.task.CardID != card.ID || call.task.StartedAt == nil || call.task.Goal != card.Title {
		t.Fatalf("task: %+v", call.task)
	}
	if call.ch.ID != "dev" || !strings.Contains(call.input, card.Title) || !strings.Contains(call.input, card.Description) {
		t.Fatalf("run: %+v", call)
	}
	got, err := db.GetCard(context.Background(), card.ID)
	if err != nil || got.State != "working" || got.Assignee != "dev" {
		t.Fatalf("card: %+v, %v", got, err)
	}
	starts := eventsOf(t, db, card.ID, "run_started")
	if len(starts) != 1 || starts[0].TaskID == nil || *starts[0].TaskID != call.task.ID || starts[0].CharacterID != "dev" {
		t.Fatalf("run_started: %+v", starts)
	}
}

func TestNonCoderStallsWithReason(t *testing.T) {
	db := storetest.New(t)
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "ria")
	card := testCard(t, db, p, "Doing", "ria", "Research this")

	if err := e.StartCard(context.Background(), card.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetCard(context.Background(), card.ID)
	if err != nil || got.State != "stalled" || got.StateReason != "Ria can't work cards yet" || got.StallCode != "cannot_work" {
		t.Fatalf("card: %+v, %v", got, err)
	}
	if n, err := db.NeedsYou(context.Background(), p.ID); err != nil || n != 1 {
		t.Fatalf("needs you: %d, %v", n, err)
	}
	if err := e.StartCard(context.Background(), card.ID); err != nil {
		t.Fatal(err)
	}
	if stalls := eventsOf(t, db, card.ID, "stalled"); len(stalls) != 1 {
		t.Fatalf("a second stall event: %+v", stalls)
	}
	if fake.count() != 0 {
		t.Fatal("a non-coder started a coding task")
	}
}

func TestFolderlessCoderStalls(t *testing.T) {
	db := storetest.New(t)
	e := buildEngine(t, db, newFakeRun())
	p := newBoardProject(t, db, "", "dev")
	card := testCard(t, db, p, "Doing", "dev", "No folder")

	if err := e.StartCard(context.Background(), card.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetCard(context.Background(), card.ID)
	if err != nil || got.State != "stalled" || got.StateReason != "this project has no folder" || got.StallCode != "folder_missing" {
		t.Fatalf("card: %+v, %v", got, err)
	}
}

func TestDefaultOwnerOnMoveStartsTheOwner(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "dev", "ria")
	doing := testColumn(t, db, p.ID, "Doing")
	if _, err := db.UpdateBoardColumn(ctx, doing.ID, nil, ptr("dev"), nil); err != nil {
		t.Fatal(err)
	}
	card := testCard(t, db, p, "To do", "ria", "Move it")

	if _, err := db.MoveCard(ctx, card.ID, doing.ID, "me", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.ReconcileProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	if call.ch.ID != "dev" || call.card.ID != card.ID {
		t.Fatalf("run: %+v", call)
	}
}

func TestQueueInOrderAndDrain(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "dev", "sam")
	a := testCard(t, db, p, "Doing", "dev", "A")
	b := testCard(t, db, p, "Doing", "sam", "B")
	c := testCard(t, db, p, "Doing", "dev", "C")

	for _, card := range []store.Card{a, b, c} {
		if err := e.StartCard(ctx, card.ID); err != nil {
			t.Fatal(err)
		}
	}
	first := fake.wait(t)
	if first.card.ID != a.ID {
		t.Fatalf("first run: %+v (want A)", first)
	}
	for _, card := range []store.Card{b, c} {
		got, _ := db.GetCard(ctx, card.ID)
		if got.State != "queued" {
			t.Fatalf("%s state: %+v", card.Title, got)
		}
	}
	gotB, _ := db.GetCard(ctx, b.ID)
	gotC, _ := db.GetCard(ctx, c.ID)
	if gotB.QueuedAt == nil || gotC.QueuedAt == nil || gotC.QueuedAt.Before(*gotB.QueuedAt) {
		t.Fatalf("queue order: B %v, C %v", gotB.QueuedAt, gotC.QueuedAt)
	}

	if err := db.EndCodeTask(ctx, first.task.ID, "done", "A is done"); err != nil {
		t.Fatal(err)
	}
	if err := e.TaskEnded(ctx, first.task.ID); err != nil {
		t.Fatal(err)
	}
	second := fake.wait(t)
	if second.card.ID != b.ID || second.ch.ID != "sam" {
		t.Fatalf("second run: %+v (want B for sam)", second)
	}
	if got, _ := db.GetCard(ctx, c.ID); got.State != "queued" {
		t.Fatalf("C started before B ended: %+v", got)
	}
	if err := db.EndCodeTask(ctx, second.task.ID, "done", "B is done"); err != nil {
		t.Fatal(err)
	}
	if err := e.TaskEnded(ctx, second.task.ID); err != nil {
		t.Fatal(err)
	}
	third := fake.wait(t)
	if third.card.ID != c.ID || third.ch.ID != "dev" {
		t.Fatalf("third run: %+v (want C for dev)", third)
	}
}

func TestTaskDoneWritesResultAndMoves(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "dev")
	card := testCard(t, db, p, "Doing", "dev", "Export CSV")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	if err := db.EndCodeTask(ctx, call.task.ID, "done", "Added CSV export"); err != nil {
		t.Fatal(err)
	}
	if err := e.TaskEnded(ctx, call.task.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetCard(ctx, card.ID)
	if err != nil || got.ColumnID != testColumn(t, db, p.ID, "Sign off").ID || got.State != "idle" {
		t.Fatalf("card: %+v, %v", got, err)
	}
	results, err := db.CardResults(ctx, card.ID)
	if err != nil || len(results) != 1 || results[0].Text != "Added CSV export" || results[0].TaskID == nil || *results[0].TaskID != call.task.ID {
		t.Fatalf("results: %+v, %v", results, err)
	}
	contextText, err := e.CardContext(ctx, card.ID)
	if err != nil || !strings.Contains(contextText, "Added CSV export") {
		t.Fatalf("next worker context: %q, %v", contextText, err)
	}
	if n, _ := db.NeedsYou(ctx, p.ID); n != 1 {
		t.Fatalf("the gate card is not needs-you: %d", n)
	}
}

func TestTaskClosedStalls(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "dev")
	card := testCard(t, db, p, "Doing", "dev", "Close me")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	if err := db.EndCodeTask(ctx, call.task.ID, "closed", "the user closed it"); err != nil {
		t.Fatal(err)
	}
	if err := e.TaskEnded(ctx, call.task.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetCard(ctx, card.ID)
	if err != nil || got.State != "stalled" || !strings.Contains(got.StateReason, "closed") || got.StallCode != "task_closed" {
		t.Fatalf("card: %+v, %v", got, err)
	}
	if n, _ := db.NeedsYou(ctx, p.ID); n != 1 {
		t.Fatalf("needs you: %d", n)
	}
	if fins := eventsOf(t, db, card.ID, "run_finished"); len(fins) != 1 {
		t.Fatalf("run_finished: %+v", fins)
	}
}

func TestSendBackRunsANewTask(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "dev", "sam")

	// Research is a work column between To do and Doing, owned by Sam.
	research := testColumn(t, db, p.ID, "Sign off")
	if _, err := db.UpdateBoardColumn(ctx, research.ID, ptr("Research"), ptr("sam"), ptr(false)); err != nil {
		t.Fatal(err)
	}
	doing := testColumn(t, db, p.ID, "Doing")
	if _, err := db.UpdateBoardColumn(ctx, doing.ID, nil, ptr("dev"), nil); err != nil {
		t.Fatal(err)
	}
	cols, _ := db.BoardColumns(ctx, p.ID)
	ids := []int64{cols[0].ID, research.ID, doing.ID, cols[3].ID}
	if _, err := db.ReorderBoardColumns(ctx, p.ID, ids); err != nil {
		t.Fatal(err)
	}
	card := testCard(t, db, p, "Doing", "dev", "Needs review")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	devRun := fake.wait(t)
	if devRun.ch.ID != "dev" {
		t.Fatalf("first run: %+v", devRun)
	}
	if err := e.SendBack(ctx, card.ID, "dev", "add tests first"); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.ColumnID != research.ID || got.Assignee != "sam" {
		t.Fatalf("after send back: %+v", got)
	}
	if got.State != "queued" && got.State != "working" {
		t.Fatalf("sam did not queue behind the open dev task: %+v", got)
	}
	if err := db.EndCodeTask(ctx, devRun.task.ID, "closed", "Sent back: add tests first"); err != nil {
		t.Fatal(err)
	}
	if err := e.TaskEnded(ctx, devRun.task.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetCard(ctx, card.ID); got.State == "stalled" {
		t.Fatalf("the old task stalled the moved card: %+v", got)
	}
	samRun := fake.wait(t)
	if samRun.ch.ID != "sam" || samRun.card.ID != card.ID || samRun.task.ID == devRun.task.ID {
		t.Fatalf("second run: %+v (want sam and a new task)", samRun)
	}
	results, _ := db.CardResults(ctx, card.ID)
	if len(results) != 1 || results[0].Kind != "send_back" || results[0].Text != "add tests first" {
		t.Fatalf("send back result: %+v", results)
	}

	// Sam finishes: the card moves on to Doing, reassigns to Dev, and a new
	// Dev task starts (not the old one).
	if err := db.EndCodeTask(ctx, samRun.task.ID, "done", "tests added"); err != nil {
		t.Fatal(err)
	}
	if err := e.TaskEnded(ctx, samRun.task.ID); err != nil {
		t.Fatal(err)
	}
	devAgain := fake.wait(t)
	if devAgain.ch.ID != "dev" || devAgain.task.ID == devRun.task.ID {
		t.Fatalf("dev did not run a new task: %+v", devAgain)
	}
}

func TestUserMoveStopsTheRun(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := newFakeRun()
	e := buildEngine(t, db, fake)
	p := newBoardProject(t, db, t.TempDir(), "dev")
	card := testCard(t, db, p, "Doing", "dev", "Stop me")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	task, ok, err := e.StopCard(ctx, card.ID, "me", "moved to Sign off")
	if err != nil || !ok || task.ID != call.task.ID {
		t.Fatalf("stop: %+v %v %v", task, ok, err)
	}
	if _, err := db.MoveCard(ctx, card.ID, testColumn(t, db, p.ID, "Sign off").ID, "me", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.EndCodeTask(ctx, task.ID, "closed", "moved"); err != nil {
		t.Fatal(err)
	}
	if err := e.TaskEnded(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "idle" || got.ColumnID != testColumn(t, db, p.ID, "Sign off").ID {
		t.Fatalf("user move lost: %+v", got)
	}
	if stalls := eventsOf(t, db, card.ID, "stalled"); len(stalls) != 0 {
		t.Fatalf("the stopped task stalled the card: %+v", stalls)
	}
}

func TestPromptAndCardContext(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	e := buildEngine(t, db, newFakeRun())
	p := newBoardProject(t, db, t.TempDir(), "dev", "ria")
	card := testCard(t, db, p, "Doing", "dev", "Context card")
	if _, err := db.AddCardEvent(ctx, store.CardEvent{CardID: card.ID, Kind: "result", Actor: "dev", Note: "first result"}); err != nil {
		t.Fatal(err)
	}

	prompt, err := e.Prompt(ctx, p.ID)
	if err != nil || !strings.Contains(prompt, "To do") || !strings.Contains(prompt, "Sign off") || !strings.Contains(prompt, "Dev (dev)") {
		t.Fatalf("prompt: %q, %v", prompt, err)
	}
	text, err := e.CardContext(ctx, card.ID)
	if err != nil || !strings.Contains(text, card.Title) || !strings.Contains(text, card.Description) || !strings.Contains(text, "first result") {
		t.Fatalf("card context: %q, %v", text, err)
	}
	if !strings.Contains(text, "finish_task") || !strings.Contains(text, "send_back") {
		t.Fatalf("card context lacks the finish/send-back instruction: %q", text)
	}
}

func ptr[T any](v T) *T { return &v }
