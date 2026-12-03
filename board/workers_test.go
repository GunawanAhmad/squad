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

func TestStartCardLeavesAnOpenRunAlone(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	fake := newFakeRunCard()
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	p := newBoardProject(t, db, "", "ria")
	card := testCard(t, db, p, "Doing", "ria", "Still running")
	run, err := db.CreateCardRun(ctx, card.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if len(fake.ch) != 0 {
		t.Fatal("a second run started over an open one")
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "idle" {
		t.Fatalf("card: %+v", got)
	}
	if open, err := db.OpenCardRun(ctx, card.ID); err != nil || open.ID != run.ID {
		t.Fatalf("the open run was disturbed: %+v, %v", open, err)
	}
	if _, err := db.EndCardRun(ctx, run.ID, "stopped", "test cleanup"); err != nil {
		t.Fatal(err)
	}
}

func TestFinishIntoAWorkColumnDoesNotRaceItsRun(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	p := newBoardProject(t, db, "", "ria")
	review, err := db.CreateBoardColumn(ctx, p.ID, "Review")
	if err != nil {
		t.Fatal(err)
	}
	cols, err := db.BoardColumns(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{cols[0].ID, cols[1].ID, review.ID, cols[2].ID, cols[4].ID}
	if _, err := db.ReorderBoardColumns(ctx, p.ID, ids); err != nil {
		t.Fatal(err)
	}
	fake := newFakeRunCard()
	e := buildEngine(t, db, newFakeRun())
	e.RunCard = fake.start
	fake.fn = func(ctx context.Context, card store.Card, _ store.CardRun, _ string) error {
		// FinishCard reconciles immediately, while this run is still returning.
		return e.FinishCard(ctx, card.ID, "ria", "ready for review")
	}
	card := testCard(t, db, p, "Doing", "ria", "Finish into Review")
	if err := e.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	fake.wait(t)
	// The first run moves the card to Review, which starts a second run; that
	// one moves it on to Sign off. Waiting for the final column avoids the
	// brief idle-in-Review window between the two runs.
	waitCard(t, db, card.ID, func(c store.Card) bool {
		return c.ColumnID == testColumn(t, db, p.ID, "Sign off").ID && c.State == "idle"
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		runs, err := db.CardRuns(ctx, card.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) == 2 && runs[0].Status == "done" && runs[1].Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("runs never finished: %+v", runs)
		}
		time.Sleep(15 * time.Millisecond)
	}
	for _, e := range eventsOf(t, db, card.ID, "stalled") {
		t.Fatalf("the next step was falsely stalled: %+v", e)
	}
}

func TestRecoverRunsStallsAnInterruptedCard(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	e := buildEngine(t, db, newFakeRun())
	p := newBoardProject(t, db, "", "ria")
	card := testCard(t, db, p, "Doing", "ria", "Interrupted")
	claimed, ok, err := db.ClaimCard(ctx, card.ID, nil)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	run, err := db.CreateCardRun(ctx, card.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_started", Actor: "ria", CharacterID: "ria",
		FromColumnID: &claimed.ColumnID, ToColumnID: &claimed.ColumnID, RunID: &run.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.RecoverRuns(ctx); err != nil {
		t.Fatal(err)
	}
	ended, err := db.GetCardRun(ctx, run.ID)
	if err != nil || ended.Status != "failed" {
		t.Fatalf("run: %+v, %v", ended, err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "stalled" || got.StallCode != "run_failed" || !strings.Contains(got.StateReason, "restarted") {
		t.Fatalf("card: %+v", got)
	}
	if fins := eventsOf(t, db, card.ID, "run_finished"); len(fins) != 1 || fins[0].RunID == nil || *fins[0].RunID != run.ID {
		t.Fatalf("run_finished: %+v", fins)
	}
}

func TestRecoverWorkingStallsAnOrphan(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	e := buildEngine(t, db, newFakeRun())
	p := newBoardProject(t, db, "", "dev")
	card := testCard(t, db, p, "Doing", "dev", "Left working")
	if _, ok, err := db.ClaimCard(ctx, card.ID, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := e.RecoverWorking(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "stalled" || got.StallCode != "run_failed" {
		t.Fatalf("orphan working card: %+v", got)
	}
}

func TestRecoverWorkingLeavesAnOpenTask(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	e := buildEngine(t, db, newFakeRun())
	p := newBoardProject(t, db, "", "dev")
	card := testCard(t, db, p, "Doing", "dev", "Waiting for an answer")
	if _, ok, err := db.ClaimCard(ctx, card.ID, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, CardID: card.ID, Mode: "direct",
		Goal: card.Title, Cwd: "/tmp",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.RecoverWorking(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "working" {
		t.Fatalf("a card with an open task is waiting for the user: %+v", got)
	}
}

func TestRecoverWorkingStallsTaskHistoryFromAnotherColumn(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	e := buildEngine(t, db, newFakeRun())
	p := newBoardProject(t, db, "", "dev")
	card := testCard(t, db, p, "Doing", "dev", "Old history")
	if _, ok, err := db.ClaimCard(ctx, card.ID, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	task, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, CardID: card.ID, Mode: "direct",
		Goal: card.Title, Cwd: "/tmp",
	})
	if err != nil {
		t.Fatal(err)
	}
	todo := testColumn(t, db, p.ID, "To do")
	if _, err := db.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_started", Actor: "dev", CharacterID: "dev",
		FromColumnID: &todo.ID, ToColumnID: &todo.ID, TaskID: &task.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.EndCodeTask(ctx, task.ID, "closed", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.RecoverWorking(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "stalled" || got.StallCode != "run_failed" {
		t.Fatalf("old task history left the card: %+v", got)
	}
}

func TestRecoverWorkingStallsWhenTheTaskEndWasAlreadyRecorded(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	e := buildEngine(t, db, newFakeRun())
	p := newBoardProject(t, db, "", "dev")
	card := testCard(t, db, p, "Doing", "dev", "Already recorded")
	if _, ok, err := db.ClaimCard(ctx, card.ID, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	task, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, CardID: card.ID, Mode: "direct",
		Goal: card.Title, Cwd: "/tmp",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_started", Actor: "dev", CharacterID: "dev",
		FromColumnID: &card.ColumnID, ToColumnID: &card.ColumnID, TaskID: &task.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.EndCodeTask(ctx, task.ID, "done", "finished"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_finished", Actor: "dev", CharacterID: "dev",
		FromColumnID: &card.ColumnID, ToColumnID: &card.ColumnID, TaskID: &task.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.RecoverWorking(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "stalled" || got.StallCode != "run_failed" {
		t.Fatalf("a recorded task end left the card working: %+v", got)
	}
}

func TestRecoverWorkingFinishesAnUnreportedDoneTask(t *testing.T) {
	db := storetestDB(t)
	ctx := context.Background()
	e := buildEngine(t, db, newFakeRun())
	p := newBoardProject(t, db, "", "dev")
	card := testCard(t, db, p, "Doing", "dev", "Unreported done")
	if _, ok, err := db.ClaimCard(ctx, card.ID, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	task, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, CardID: card.ID, Mode: "direct",
		Goal: card.Title, Cwd: "/tmp",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_started", Actor: "dev", CharacterID: "dev",
		FromColumnID: &card.ColumnID, ToColumnID: &card.ColumnID, TaskID: &task.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.EndCodeTask(ctx, task.ID, "done", "finished"); err != nil {
		t.Fatal(err)
	}
	if err := e.RecoverWorking(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.State != "idle" || got.ColumnID != testColumn(t, db, p.ID, "Sign off").ID {
		t.Fatalf("the unreported task did not finish its card: %+v", got)
	}
}
