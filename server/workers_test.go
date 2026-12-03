package server

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"squad/board"
	"squad/character"
	"squad/llm"
	"squad/runner"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

func boardTestEngine(t *testing.T, s *Server, db *store.Store) *board.Engine {
	t.Helper()
	be := &board.Engine{Store: db, Roster: s.roster, RunCard: s.RunCard}
	s.SetBoard(be)
	return be
}

func doingColumn(t *testing.T, db *store.Store, projectID int64) store.BoardColumn {
	t.Helper()
	cols, err := db.BoardColumns(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		if c.Name == "Doing" {
			return c
		}
	}
	t.Fatal("no Doing column")
	return store.BoardColumn{}
}

func waitForCard(t *testing.T, db *store.Store, id int64, want func(store.Card) bool) store.Card {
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
		time.Sleep(20 * time.Millisecond)
	}
}

func TestNonCoderCardRun(t *testing.T) {
	s, db, fake := projectServer(t, &fakeCoder{}, llm.FakeStep{
		Exec: []llm.FakeExec{{Call: llm.ToolCall{Name: "finish_card", Arguments: `{"result":"found the docs"}`}}},
		Text: "Found them.",
	})
	be := boardTestEngine(t, s, db)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Research"}, []string{"ria"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := db.CreateCard(ctx, store.Card{
		ProjectID: p.ID, ColumnID: doingColumn(t, db, p.ID).ID,
		Title: "Find the docs", Description: "They are somewhere online.", Assignee: "ria", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddCardEvent(ctx, store.CardEvent{CardID: card.ID, Kind: "result", Actor: "dev", Note: "an earlier result"}); err != nil {
		t.Fatal(err)
	}
	if err := be.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	got := waitForCard(t, db, card.ID, func(c store.Card) bool { return c.ColumnID != card.ColumnID })
	if got.State != "idle" {
		t.Fatalf("card: %+v", got)
	}
	if len(fake.Requests()) == 0 {
		t.Fatal("the model never saw the card run")
	}
	req := fake.Requests()[0]
	if !strings.Contains(req.System, "<board>") || strings.Contains(req.System, "<room>") {
		t.Fatalf("card run prompt:\n%s", req.System)
	}
	if last := req.Messages[len(req.Messages)-1].Content; !strings.Contains(last, card.Description) || !strings.Contains(last, "an earlier result") {
		t.Fatalf("card context: %q", last)
	}
	names := toolNames(t, fake.Requests(), 0)
	for _, want := range []string{"finish_card", "send_back", "create_card", "web_search", "fetch_url"} {
		found := false
		for _, name := range names {
			found = found || name == want
		}
		if !found {
			t.Fatalf("card run lacks %s: %v", want, names)
		}
	}
	// A one-member project still follows the room rules: Ria's private recall
	// is not offered, because the card result is shared with every member.
	for _, name := range names {
		if name == "recall" {
			t.Fatalf("a one-member card run kept a private tool: %v", names)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	var runs []store.CardRun
	for {
		runs, err = db.CardRuns(ctx, card.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) == 1 && runs[0].Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run never ended: %+v", runs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(runs) != 1 || runs[0].Status != "done" {
		t.Fatalf("runs: %+v, %v", runs, err)
	}
	results, _ := db.CardResults(ctx, card.ID)
	if len(results) != 2 || results[1].Text != "found the docs" {
		t.Fatalf("results: %+v", results)
	}
}

func TestCardRunReviewerGetsDiffAndFolder(t *testing.T) {
	s, db, fake := projectServer(t, &fakeCoder{}, llm.FakeStep{Text: "I read the diff."})
	be := boardTestEngine(t, s, db)
	s.SetCardDiff(func(context.Context, int64) (string, error) { return "diff --git a/x b/x", nil })
	ctx := context.Background()
	folder := t.TempDir()
	p, err := db.CreateProject(ctx, store.Project{Name: "Review", Path: folder}, []string{"ria"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := db.CreateCard(ctx, store.Card{
		ProjectID: p.ID, ColumnID: doingColumn(t, db, p.ID).ID,
		Title: "Review the change", Description: "Check the diff.", Assignee: "ria", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := be.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(fake.Requests()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(fake.Requests()) == 0 {
		t.Fatal("the reviewer never ran")
	}
	req := fake.Requests()[0]
	last := req.Messages[len(req.Messages)-1].Content
	if !strings.Contains(last, "<diff>") || !strings.Contains(last, "diff --git") || !strings.Contains(last, folder) {
		t.Fatalf("reviewer input: %q", last)
	}
	names := toolNames(t, fake.Requests(), 0)
	for _, want := range []string{"list_files", "read_file"} {
		found := false
		for _, name := range names {
			found = found || name == want
		}
		if !found {
			t.Fatalf("reviewer lacks %s: %v", want, names)
		}
	}
	waitRunEnded(t, db, card.ID)
}

func TestCardRunRefusesThreadPosts(t *testing.T) {
	s, db, _ := projectServer(t, &fakeCoder{})
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Research"}, []string{"ria"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := db.CreateCard(ctx, store.Card{
		ProjectID: p.ID, ColumnID: doingColumn(t, db, p.ID).ID,
		Title: "Find", Assignee: "ria", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := db.CreateCardRun(ctx, card.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	w := doJSON(t, s.handler(), "POST", "/api/conversations/"+run.ConversationID+"/messages", `{"content":"hello"}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "This is a card run; it has no chat.") {
		t.Fatalf("post to a run: %d %s", w.Code, w.Body)
	}
}

// splitModel blocks the card run and answers a room turn, proving the run does
// not hold the room's lock.
type splitModel struct {
	once        sync.Once
	cardStarted chan struct{}
	release     chan struct{}
}

func (m *splitModel) Stream(ctx context.Context, req llm.Request, _ func(string)) (llm.Response, error) {
	if strings.HasPrefix(req.Session, "card_run:") {
		m.once.Do(func() { close(m.cardStarted) })
		<-m.release
		return llm.Response{Text: "the card run finished"}, nil
	}
	return llm.Response{Text: "the room answers"}, nil
}

func TestRoomChatRunsWhileCardRunWaits(t *testing.T) {
	db := storetest.New(t)
	reg := tools.New()
	roster := character.NewRoster([]character.Character{
		{ID: "ria", Name: "Ria", Model: "fake-model", Tools: []string{"remember"}},
	}, reg)
	model := &splitModel{cardStarted: make(chan struct{}), release: make(chan struct{})}
	turns := runner.New(runner.Config{
		Store: db, Tools: reg, DB: db,
		Models: map[string]llm.Model{"opencode": model, "claude": model},
		Memory: func(string) string { return "" },
		Now:    func() time.Time { return testNow }, Location: time.UTC,
	})
	s := &Server{roster: roster, db: db, records: db, runner: turns, memoryDir: t.TempDir(),
		now: func() time.Time { return testNow }}
	be := &board.Engine{Store: db, Roster: roster, RunCard: s.RunCard}
	s.SetBoard(be)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Research", Path: t.TempDir()}, []string{"ria"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := db.CreateCard(ctx, store.Card{
		ProjectID: p.ID, ColumnID: doingColumn(t, db, p.ID).ID,
		Title: "Find", Assignee: "ria", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := be.StartCard(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-model.cardStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the card run never started")
	}

	done := make(chan int, 1)
	go func() {
		w := doJSON(t, s.handler(), "POST", "/api/rooms/"+p.RoomID+"/messages", `{"content":"hello"}`)
		done <- w.Code
	}()
	select {
	case code := <-done:
		if code != 200 {
			t.Fatalf("room post: %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the project chat waited for the card run")
	}
	close(model.release)
	waitRunEnded(t, db, card.ID)
}

func waitRunEnded(t *testing.T, db *store.Store, cardID int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		runs, err := db.CardRuns(context.Background(), cardID)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) > 0 && runs[len(runs)-1].Status != "running" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run never ended: %+v", runs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFailedCardTaskClosesTheTask(t *testing.T) {
	s, db, _ := projectServer(t, &fakeCoder{})
	be := boardTestEngine(t, s, db)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := db.CreateCard(ctx, store.Card{
		ProjectID: p.ID, ColumnID: doingColumn(t, db, p.ID).ID,
		Title: "Fail this", Assignee: "dev", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.ClaimCard(ctx, card.ID, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	task, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, CardID: card.ID, Mode: "direct",
		Goal: card.Title, Cwd: p.Path,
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
	s.failCardTask(ctx, task, "the worker crashed")
	got, err := db.GetCodeTask(ctx, task.ID)
	if err != nil || got.Status != "failed" || got.Summary != "the worker crashed" {
		t.Fatalf("task: %+v, %v", got, err)
	}
	c, err := db.GetCard(ctx, card.ID)
	if err != nil || c.State != "stalled" || c.StallCode != "task_failed" {
		t.Fatalf("card: %+v, %v", c, err)
	}
	if be == nil {
		t.Fatal("board not wired")
	}
}

func TestStoppedCardTaskStaysOpen(t *testing.T) {
	coder := &fakeCoder{err: context.Canceled}
	s, db, _ := projectServer(t, coder)
	be := boardTestEngine(t, s, db)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := db.CreateCard(ctx, store.Card{
		ProjectID: p.ID, ColumnID: doingColumn(t, db, p.ID).ID,
		Title: "Stop this", Assignee: "dev", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.ClaimCard(ctx, card.ID, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	task, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, CardID: card.ID, Mode: "direct",
		Goal: card.Title, Cwd: p.Path,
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
	dev, _ := s.roster.Get("dev")
	s.RunCardTask(ctx, card, task, dev, "go")
	got, err := db.GetCodeTask(ctx, task.ID)
	if err != nil || got.Status != "open" {
		t.Fatalf("Stop closed the task: %+v, %v", got, err)
	}
	c, err := db.GetCard(ctx, card.ID)
	if err != nil || c.State != "working" {
		t.Fatalf("Stop changed the card: %+v, %v", c, err)
	}
	if be == nil {
		t.Fatal("board not wired")
	}
}
