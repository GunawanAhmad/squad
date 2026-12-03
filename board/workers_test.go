package board

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"squad/character"
	"squad/store"
	"squad/store/storetest"
)

type cardRunCall struct {
	card  store.Card
	run   store.CardRun
	input string
	ch    character.Character
}

type fakeRunCard struct {
	mu    sync.Mutex
	calls []cardRunCall
	ch    chan cardRunCall
	fn    func(context.Context, store.Card, store.CardRun, string) error
}

func newFakeRunCard() *fakeRunCard { return &fakeRunCard{ch: make(chan cardRunCall, 10)} }

func (f *fakeRunCard) start(ctx context.Context, card store.Card, run store.CardRun, c character.Character, input string) error {
	call := cardRunCall{card: card, run: run, input: input, ch: c}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	f.ch <- call
	if f.fn != nil {
		return f.fn(ctx, card, run, input)
	}
	return nil
}

func (f *fakeRunCard) wait(t *testing.T) cardRunCall {
	t.Helper()
	select {
	case call := <-f.ch:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("the card run never started")
		return cardRunCall{}
	}
}

func waitCard(t *testing.T, db *store.Store, id int64, want func(store.Card) bool) store.Card {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		card, err := db.GetCard(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if want(card) {
			return card
		}
		if time.Now().After(deadline) {
			t.Fatalf("card never reached the expected state: %+v", card)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func storetestDB(t *testing.T) *store.Store { return storetest.New(t) }

func TestNonCoderStartsACardRun(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	fake := newFakeRunCard()
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	p := newBoardProject(t, db, "", "ria", "dev")
	card := testCard(t, db, p, "Doing", "ria", "Find the docs")
	release := make(chan struct{})
	fake.fn = func(ctx context.Context, got store.Card, run store.CardRun, input string) error {
		<-release
		_, err := db.FinishCard(ctx, got.ID, "ria", "ria", "found the docs", nil)
		return err
	}

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	if call.ch.ID != "ria" || call.run.ConversationID != fmt.Sprintf("card_run:%d", call.run.ID) {
		t.Fatalf("call: %+v", call)
	}
	if !strings.Contains(call.input, card.Title) || !strings.Contains(call.input, card.Description) {
		t.Fatalf("input: %q", call.input)
	}
	running, err := db.OpenCardRun(ctx, card.ID)
	if err != nil || running.ID != call.run.ID {
		t.Fatalf("run: %+v, %v", running, err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "working" {
		t.Fatalf("card: %+v", got)
	}
	if tasks, _ := db.CardTasks(ctx, card.ID); len(tasks) != 0 {
		t.Fatalf("a non-coder made a coding task: %+v", tasks)
	}
	events := eventsOf(t, db, card.ID, "run_started")
	if len(events) != 1 || events[0].RunID == nil || *events[0].RunID != call.run.ID {
		t.Fatalf("run_started: %+v", events)
	}

	close(release)
	waitCard(t, db, card.ID, func(c store.Card) bool { return c.ColumnID == testColumn(t, db, p.ID, "Sign off").ID })
	ended, err := db.GetCardRun(ctx, call.run.ID)
	if err != nil || ended.Status != "done" || ended.Summary != "found the docs" {
		t.Fatalf("run end: %+v, %v", ended, err)
	}
	if fins := eventsOf(t, db, card.ID, "run_finished"); len(fins) != 1 || fins[0].RunID == nil {
		t.Fatalf("run_finished: %+v", fins)
	}
}

func TestOldCannotWorkStallStarts(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	fake := newFakeRunCard()
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	p := newBoardProject(t, db, "", "ria")
	card := testCard(t, db, p, "Doing", "ria", "Research this")
	if _, _, err := db.StallCard(ctx, card.ID, "Ria can't work cards yet", "cannot_work", "system"); err != nil {
		t.Fatal(err)
	}
	if err := e.ReconcileProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	if call.card.ID != card.ID || call.run.Status != "running" {
		t.Fatalf("retry: %+v", call)
	}
	// A run_failed stall is not retried.
	other := testCard(t, db, p, "Doing", "ria", "Failed once")
	if _, _, err := db.StallCard(ctx, other.ID, "the run ended without finishing the card", "run_failed", "system"); err != nil {
		t.Fatal(err)
	}
	if err := e.ReconcileProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if len(fake.ch) != 0 {
		t.Fatal("a failed run was retried automatically")
	}
}

func TestCardRunFinishMovesAndEnds(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	fake := newFakeRunCard()
	fake.fn = func(ctx context.Context, card store.Card, run store.CardRun, _ string) error {
		_, err := db.FinishCard(ctx, card.ID, "ria", "ria", "the docs are in the wiki", nil)
		return err
	}
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	p := newBoardProject(t, db, "", "ria", "dev")
	card := testCard(t, db, p, "Doing", "ria", "Research")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	got := waitCard(t, db, card.ID, func(c store.Card) bool { return c.ColumnID == testColumn(t, db, p.ID, "Sign off").ID })
	if got.State != "idle" {
		t.Fatalf("card: %+v", got)
	}
	ended, err := db.GetCardRun(ctx, call.run.ID)
	if err != nil || ended.Status != "done" {
		t.Fatalf("run: %+v, %v", ended, err)
	}
	results, _ := db.CardResults(ctx, card.ID)
	if len(results) != 1 || results[0].Text != "the docs are in the wiki" || results[0].Author != "ria" {
		t.Fatalf("results: %+v", results)
	}
	if n, _ := db.NeedsYou(ctx, p.ID); n != 1 {
		t.Fatalf("gate card not needs-you: %d", n)
	}
}

func TestCardRunWithoutFinishStalls(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	fake := newFakeRunCard()
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	p := newBoardProject(t, db, "", "ria")
	card := testCard(t, db, p, "Doing", "ria", "Research")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	got := waitCard(t, db, card.ID, func(c store.Card) bool { return c.State == "stalled" })
	if !strings.Contains(got.StateReason, "without finishing") || got.StallCode != "run_failed" {
		t.Fatalf("stall: %+v", got)
	}
	ended, err := db.GetCardRun(ctx, call.run.ID)
	if err != nil || ended.Status != "failed" || !strings.Contains(ended.Summary, "without finishing") {
		t.Fatalf("run: %+v, %v", ended, err)
	}
	if n, _ := db.NeedsYou(ctx, p.ID); n != 1 {
		t.Fatalf("needs you: %d", n)
	}
	// A failed run is not retried by a reconcile.
	if err := e.ReconcileProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if len(fake.ch) != 0 {
		t.Fatal("the failed run retried")
	}
}

func TestCardRunSendBack(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	fake := newFakeRunCard()
	fake.fn = func(ctx context.Context, card store.Card, run store.CardRun, _ string) error {
		_, err := db.SendBackCard(ctx, card.ID, "ria", "needs a fix")
		return err
	}
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	p := newBoardProject(t, db, "", "ria")
	card := testCard(t, db, p, "Doing", "ria", "Review")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	got := waitCard(t, db, card.ID, func(c store.Card) bool { return c.ColumnID == testColumn(t, db, p.ID, "To do").ID })
	if got.State != "idle" {
		t.Fatalf("card: %+v", got)
	}
	ended, _ := db.GetCardRun(ctx, call.run.ID)
	if ended.Status != "done" {
		t.Fatalf("run: %+v", ended)
	}
	results, _ := db.CardResults(ctx, card.ID)
	if len(results) != 1 || results[0].Kind != "send_back" || results[0].Text != "needs a fix" {
		t.Fatalf("results: %+v", results)
	}
}

func TestStopCardStopsARun(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	fake := newFakeRunCard()
	started := make(chan struct{})
	fake.fn = func(ctx context.Context, card store.Card, run store.CardRun, _ string) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	p := newBoardProject(t, db, "", "ria")
	card := testCard(t, db, p, "Doing", "ria", "Review")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	<-started
	if _, ok, err := e.StopCard(ctx, card.ID, "me", "moved"); err != nil || ok {
		t.Fatalf("stop: %v %v", ok, err)
	}
	run, err := db.GetCardRun(ctx, call.run.ID)
	if err != nil || run.Status != "stopped" {
		t.Fatalf("run: %+v, %v", run, err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "idle" {
		t.Fatalf("card: %+v", got)
	}
	time.Sleep(100 * time.Millisecond)
	if stalls := eventsOf(t, db, card.ID, "stalled"); len(stalls) != 0 {
		t.Fatalf("a stopped run stalled the card: %+v", stalls)
	}
	finals := eventsOf(t, db, card.ID, "run_finished")
	if len(finals) != 1 || finals[0].RunID == nil || *finals[0].RunID != call.run.ID {
		t.Fatalf("run_finished: %+v", finals)
	}
}

func TestRunFailureStalls(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	fake := newFakeRunCard()
	fake.fn = func(context.Context, store.Card, store.CardRun, string) error {
		return errors.New("model unavailable")
	}
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	p := newBoardProject(t, db, "", "ria")
	card := testCard(t, db, p, "Doing", "ria", "Research")

	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	call := fake.wait(t)
	got := waitCard(t, db, card.ID, func(c store.Card) bool { return c.State == "stalled" })
	if !strings.Contains(got.StateReason, "model unavailable") || got.StallCode != "run_failed" {
		t.Fatalf("stall: %+v", got)
	}
	run, _ := db.GetCardRun(ctx, call.run.ID)
	if run.Status != "failed" {
		t.Fatalf("run: %+v", run)
	}
}
