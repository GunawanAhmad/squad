package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"squad/store"
	"squad/store/storetest"
)

func boardProject(t *testing.T, db *store.Store, name, path string, members ...string) store.Project {
	t.Helper()
	p, err := db.CreateProject(context.Background(), store.Project{Name: name, Path: path}, members)
	if err != nil {
		t.Fatalf("create project %q: %v", name, err)
	}
	return p
}

func boardColumns(t *testing.T, db *store.Store, projectID int64) []store.BoardColumn {
	t.Helper()
	cols, err := db.BoardColumns(context.Background(), projectID)
	if err != nil {
		t.Fatalf("board columns: %v", err)
	}
	return cols
}

func columnNamed(t *testing.T, db *store.Store, projectID int64, name string) store.BoardColumn {
	t.Helper()
	for _, c := range boardColumns(t, db, projectID) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no column %q", name)
	return store.BoardColumn{}
}

func cardIn(t *testing.T, db *store.Store, p store.Project, column, assignee, title string) store.Card {
	t.Helper()
	col := columnNamed(t, db, p.ID, column)
	card, err := db.CreateCard(context.Background(), store.Card{
		ProjectID: p.ID, ColumnID: col.ID, Title: title, Assignee: assignee, CreatedBy: "me",
	})
	if err != nil {
		t.Fatalf("create card: %v", err)
	}
	return card
}

func TestNewProjectHasTheDefaultBoard(t *testing.T) {
	db := storetest.New(t)
	p := boardProject(t, db, "Shop", "/tmp/x", "dev")
	q := boardProject(t, db, "Talk", "", "ria")

	for _, project := range []store.Project{p, q} {
		cols := boardColumns(t, db, project.ID)
		if len(cols) != 4 {
			t.Fatalf("%s: %d columns, want 4: %+v", project.Name, len(cols), cols)
		}
		want := []struct {
			name string
			gate bool
		}{{"To do", false}, {"Doing", false}, {"Sign off", true}, {"Done", false}}
		for i, c := range cols {
			if c.Name != want[i].name || c.Position != i || c.Gate != want[i].gate {
				t.Fatalf("%s column %d: %+v (want %+v)", project.Name, i, c, want[i])
			}
		}
	}
}

func TestCreateCardEventAndDefaultOwner(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/x", "dev", "sam")
	doing := columnNamed(t, db, p.ID, "Doing")
	if _, err := db.UpdateBoardColumn(ctx, doing.ID, nil, ptr("dev"), nil); err != nil {
		t.Fatal(err)
	}

	card, err := db.CreateCard(ctx, store.Card{
		ProjectID: p.ID, ColumnID: doing.ID, Title: "Write it", Description: "The brief",
		Assignee: "sam", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	if card.Assignee != "dev" || card.State != "idle" || card.StateReason != "" {
		t.Fatalf("card after create: %+v", card)
	}
	events, err := db.CardEvents(ctx, card.ID)
	if err != nil || len(events) != 2 {
		t.Fatalf("events: %+v, %v", events, err)
	}
	if events[0].Kind != "created" || events[0].ToColumnID == nil || *events[0].ToColumnID != doing.ID || events[0].ToAssignee != "dev" {
		t.Fatalf("created event: %+v", events[0])
	}
	if events[1].Kind != "assigned" || events[1].Actor != "system" || events[1].FromAssignee != "sam" || events[1].ToAssignee != "dev" {
		t.Fatalf("assigned event: %+v", events[1])
	}
}

func TestMoveCardReassignsAndRecords(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/x", "dev", "ria")
	todo := columnNamed(t, db, p.ID, "To do")
	doing := columnNamed(t, db, p.ID, "Doing")
	done := columnNamed(t, db, p.ID, "Done")
	if _, err := db.UpdateBoardColumn(ctx, doing.ID, nil, ptr("dev"), nil); err != nil {
		t.Fatal(err)
	}
	card := cardIn(t, db, p, "To do", "ria", "Move me")

	moved, err := db.MoveCard(ctx, card.ID, doing.ID, "me", "")
	if err != nil {
		t.Fatal(err)
	}
	if moved.ColumnID != doing.ID || moved.Assignee != "dev" || moved.State != "idle" {
		t.Fatalf("moved card: %+v", moved)
	}
	events, err := db.CardEvents(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	var move *store.CardEvent
	for i := range events {
		if events[i].Kind == "moved" {
			move = &events[i]
		}
	}
	if move == nil || move.FromColumnID == nil || *move.FromColumnID != todo.ID || move.ToColumnID == nil || *move.ToColumnID != doing.ID || move.Actor != "me" {
		t.Fatalf("moved event: %+v", move)
	}
	if events[0].Kind != "created" || move.CreatedAt.Before(events[0].CreatedAt) {
		t.Fatalf("time in the first column is not derivable: %+v", events)
	}

	moved, err = db.MoveCard(ctx, card.ID, done.ID, "me", "")
	if err != nil {
		t.Fatal(err)
	}
	if moved.ColumnID != done.ID || moved.Assignee != "dev" {
		t.Fatalf("move to done: %+v", moved)
	}
}

func TestColumnCRUD(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/x", "dev", "ria")

	review, err := db.CreateBoardColumn(ctx, p.ID, "Review")
	if err != nil {
		t.Fatal(err)
	}
	cols := boardColumns(t, db, p.ID)
	if len(cols) != 5 || cols[3].Name != "Review" || cols[4].Name != "Done" || cols[4].Position != 4 {
		t.Fatalf("after add: %+v", cols)
	}

	got, err := db.UpdateBoardColumn(ctx, review.ID, ptr("QA"), ptr("ria"), ptr(true))
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "QA" || got.DefaultOwner != "ria" || !got.Gate {
		t.Fatalf("updated column: %+v", got)
	}
	if _, err := db.UpdateBoardColumn(ctx, columnNamed(t, db, p.ID, "To do").ID, nil, nil, ptr(true)); err == nil {
		t.Fatal("a gate on the first column was accepted")
	}
	if _, err := db.UpdateBoardColumn(ctx, columnNamed(t, db, p.ID, "Done").ID, nil, nil, ptr(true)); err == nil {
		t.Fatal("a gate on Done was accepted")
	}

	cols = boardColumns(t, db, p.ID)
	ids := []int64{cols[0].ID, cols[3].ID, cols[1].ID, cols[2].ID, cols[4].ID}
	cols, err = db.ReorderBoardColumns(ctx, p.ID, ids)
	if err != nil || len(cols) != 5 || cols[1].Name != "QA" || cols[2].Name != "Doing" {
		t.Fatalf("reorder: %+v, %v", cols, err)
	}
	if _, err := db.ReorderBoardColumns(ctx, p.ID, ids[:4]); err == nil {
		t.Fatal("a partial reorder was accepted")
	}

	if err := db.DeleteBoardColumn(ctx, review.ID); err != nil {
		t.Fatal(err)
	}
	if got := boardColumns(t, db, p.ID); len(got) != 4 || got[3].Name != "Done" {
		t.Fatalf("after delete: %+v", got)
	}

	cardIn(t, db, p, "Doing", "dev", "Keep this column")
	if err := db.DeleteBoardColumn(ctx, columnNamed(t, db, p.ID, "Doing").ID); !errors.Is(err, store.ErrColumnNotEmpty) {
		t.Fatalf("delete non-empty: %v (want ErrColumnNotEmpty)", err)
	}

	two := boardProject(t, db, "Two", "", "ria")
	for _, name := range []string{"Sign off", "Doing"} {
		if err := db.DeleteBoardColumn(ctx, columnNamed(t, db, two.ID, name).ID); err != nil {
			t.Fatalf("clear %s: %v", name, err)
		}
	}
	if err := db.DeleteBoardColumn(ctx, columnNamed(t, db, two.ID, "To do").ID); !errors.Is(err, store.ErrTooFewColumns) {
		t.Fatalf("delete under two: %v (want ErrTooFewColumns)", err)
	}
}

func TestResultsStayInOrder(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/x", "dev")
	card := cardIn(t, db, p, "Doing", "dev", "Results")

	if _, err := db.FinishCard(ctx, card.ID, "dev", "dev", "first", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MoveCard(ctx, card.ID, columnNamed(t, db, p.ID, "Doing").ID, "me", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishCard(ctx, card.ID, "dev", "dev", "second", nil); err != nil {
		t.Fatal(err)
	}
	results, err := db.CardResults(ctx, card.ID)
	if err != nil || len(results) != 2 || results[0].Text != "first" || results[1].Text != "second" {
		t.Fatalf("results: %+v, %v", results, err)
	}
	if results[0].Author != "dev" || results[0].Kind != "result" {
		t.Fatalf("result author/kind: %+v", results[0])
	}
	latest, err := db.LatestCardResults(ctx, p.ID)
	if err != nil || latest[card.ID].Text != "second" {
		t.Fatalf("latest results: %+v, %v", latest, err)
	}
	tasks, err := db.CardTasks(ctx, card.ID)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("tasks: %+v, %v", tasks, err)
	}
}

func TestSendBackRecordsNoteAndMovesLeft(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/x", "dev")
	card := cardIn(t, db, p, "Doing", "dev", "Send me back")

	moved, err := db.SendBackCard(ctx, card.ID, "dev", "add tests first")
	if err != nil {
		t.Fatal(err)
	}
	if moved.ColumnID != columnNamed(t, db, p.ID, "To do").ID || moved.State != "idle" {
		t.Fatalf("after send back: %+v", moved)
	}
	events, err := db.CardEvents(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	var back *store.CardEvent
	for i := range events {
		if events[i].Kind == "send_back" {
			back = &events[i]
		}
	}
	if back == nil || back.Note != "add tests first" || back.Actor != "dev" || back.FromColumnID == nil || back.ToColumnID == nil {
		t.Fatalf("send_back event: %+v", back)
	}
	if _, err := db.SendBackCard(ctx, card.ID, "dev", "again"); err == nil {
		t.Fatal("a send back from the first column was accepted")
	}
}

func TestStatesAndNeedsYou(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/p", "dev", "ria")
	q := boardProject(t, db, "Site", "/tmp/q", "dev")

	gateCard := cardIn(t, db, p, "Sign off", "dev", "gate")
	stalled := cardIn(t, db, p, "Doing", "ria", "stalled")
	if _, ok, err := db.StallCard(ctx, stalled.ID, "Ria can't work cards yet", "cannot_work", "system"); err != nil || !ok {
		t.Fatalf("stall: %v %v", ok, err)
	}
	if _, ok, err := db.StallCard(ctx, stalled.ID, "again", "cannot_work", "system"); err != nil || ok {
		t.Fatalf("second stall: %v %v", ok, err)
	}
	queued := cardIn(t, db, p, "Doing", "dev", "queued")
	if _, ok, err := db.QueueCard(ctx, queued.ID, "waiting for the folder", "system"); err != nil || !ok {
		t.Fatalf("queue: %v %v", ok, err)
	}

	withApproval := cardIn(t, db, p, "Doing", "dev", "approval")
	task, err := db.CreateCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: withApproval.Title, Cwd: p.Path, CardID: withApproval.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.ClaimCard(ctx, withApproval.ID, []string{"idle"}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, err := db.AddCodeApproval(ctx, store.CodeApproval{TaskID: task.ID, Request: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	awaiting, err := db.CardsWithPendingApprovals(ctx, p.ID)
	if err != nil || !awaiting[withApproval.ID] {
		t.Fatalf("approvals: %+v, %v", awaiting, err)
	}

	n, err := db.NeedsYou(ctx, p.ID)
	if err != nil || n != 3 {
		t.Fatalf("needs you: %d, %v (want 3: gate, stalled, approval)", n, err)
	}
	if n, err := db.NeedsYou(ctx, 0); err != nil || n != 3 {
		t.Fatalf("all needs you: %d, %v", n, err)
	}

	// First, Done and queued never count.
	cardIn(t, db, p, "To do", "dev", "backlog")
	cardIn(t, db, p, "Done", "dev", "done")
	if n, err := db.NeedsYou(ctx, p.ID); err != nil || n != 3 {
		t.Fatalf("first/done/queued counted: %d, %v", n, err)
	}
	_ = gateCard

	projectB := cardIn(t, db, q, "Sign off", "dev", "other gate")
	needs, err := db.ProjectNeeds(ctx)
	if err != nil || needs[p.ID] != 3 || needs[q.ID] != 1 || projectB.ID == 0 {
		t.Fatalf("project needs: %+v, %v", needs, err)
	}
}

func TestCreateStartedCodeTaskLinksCard(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/p", "dev")
	card := cardIn(t, db, p, "Doing", "dev", "Task me")

	task, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: card.Title, Cwd: p.Path, CardID: card.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.CardID != card.ID || task.StartedAt == nil || task.ConversationID != fmt.Sprintf("task:%d", task.ID) {
		t.Fatalf("task: %+v", task)
	}
	tasks, err := db.CardTasks(ctx, card.ID)
	if err != nil || len(tasks) != 1 || tasks[0].ID != task.ID {
		t.Fatalf("card tasks: %+v, %v", tasks, err)
	}
	open, err := db.OpenCardTask(ctx, card.ID)
	if err != nil || open.ID != task.ID {
		t.Fatalf("open card task: %+v, %v", open, err)
	}
	if _, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "second", Cwd: p.Path,
	}); !errors.Is(err, store.ErrBusy) {
		t.Fatalf("second open task: %v (want ErrBusy)", err)
	}
}

func TestTaskDoneIsIdempotent(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/p", "dev")
	card := cardIn(t, db, p, "Doing", "dev", "Once")
	task, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: card.Title, Cwd: p.Path, CardID: card.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishCard(ctx, card.ID, "dev", "dev", "done once", &task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishCard(ctx, card.ID, "dev", "dev", "done twice", &task.ID); err != nil {
		t.Fatal(err)
	}
	results, err := db.CardResults(ctx, card.ID)
	if err != nil || len(results) != 1 || results[0].Text != "done once" {
		t.Fatalf("results: %+v, %v", results, err)
	}
	events, err := db.CardEvents(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	var moves int
	for _, e := range events {
		if e.Kind == "moved" {
			moves++
		}
	}
	if moves != 1 {
		t.Fatalf("moves: %d, events: %+v", moves, events)
	}
}

func TestBoardEventTimestampsMoveForward(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "/tmp/p", "dev")
	card := cardIn(t, db, p, "To do", "dev", "Time")
	if _, err := db.MoveCard(ctx, card.ID, columnNamed(t, db, p.ID, "Doing").ID, "me", ""); err != nil {
		t.Fatal(err)
	}
	events, err := db.CardEvents(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 2 || events[1].CreatedAt.Before(events[0].CreatedAt) {
		t.Fatalf("events out of time order: %+v", events)
	}
	if events[0].Kind != "created" {
		t.Fatalf("first event: %+v", events[0])
	}
}

func TestGateAtAnEdgeIsCleared(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "Shop", "", "dev")
	cols := boardColumns(t, db, p.ID)
	// Move Sign off (a gate in the middle) to Done's place: the last column
	// never starts work, so the gate flag is redundant and must go.
	ids := []int64{cols[0].ID, cols[1].ID, cols[3].ID, cols[2].ID}
	got, err := db.ReorderBoardColumns(ctx, p.ID, ids)
	if err != nil {
		t.Fatal(err)
	}
	if got[3].Name != "Sign off" || got[3].Gate {
		t.Fatalf("gate at the last position: %+v", got[3])
	}
	// Moving it back to the middle does not restore the flag; a gate is an
	// explicit workflow choice made again by the user.
	got, err = db.ReorderBoardColumns(ctx, p.ID, []int64{cols[0].ID, cols[1].ID, cols[2].ID, cols[3].ID})
	if err != nil {
		t.Fatal(err)
	}
	if got[2].Gate {
		t.Fatalf("a moved gate kept its flag: %+v", got[2])
	}
}
