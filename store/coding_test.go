package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"squad/store"
	"squad/store/storetest"
)

func addCodeProject(t *testing.T, db *store.Store, path string) store.CodeProject {
	t.Helper()
	p, err := db.AddCodeProject(context.Background(), store.CodeProject{Name: "p", Path: path, DefaultMode: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func openCodeTask(t *testing.T, db *store.Store, conv string, projectID int64) store.CodeTask {
	t.Helper()
	task, err := db.CreateCodeTask(context.Background(), store.CodeTask{
		CharacterID: "dev", ConversationID: conv, ProjectID: projectID, Mode: "direct", Goal: "fix it", Cwd: "/tmp/p",
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestProjectPathIsUnique(t *testing.T) {
	db := storetest.New(t)
	addCodeProject(t, db, "/tmp/p")
	_, err := db.AddCodeProject(context.Background(), store.CodeProject{Name: "again", Path: "/tmp/p", DefaultMode: "direct"})
	if !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("second add: %v, want ErrDuplicate", err)
	}
}

func TestRemoveProjectBusyWhileTaskOpen(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := addCodeProject(t, db, "/tmp/p")
	task := openCodeTask(t, db, "c1", p.ID)
	if err := db.RemoveCodeProject(ctx, p.ID); !errors.Is(err, store.ErrBusy) {
		t.Fatalf("remove with open task: %v, want ErrBusy", err)
	}
	if err := db.EndCodeTask(ctx, task.ID, "done", "ok"); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveCodeProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	list, err := db.CodeProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("projects after remove: %+v", list)
	}
	// The path is free again once the project is removed.
	addCodeProject(t, db, "/tmp/p")
}

func TestOneOpenTaskPerConversation(t *testing.T) {
	db := storetest.New(t)
	p := addCodeProject(t, db, "/tmp/p")
	q := addCodeProject(t, db, "/tmp/q")
	openCodeTask(t, db, "c1", p.ID)
	_, err := db.CreateCodeTask(context.Background(), store.CodeTask{CharacterID: "dev", ConversationID: "c1", ProjectID: q.ID, Mode: "direct", Goal: "x"})
	if !errors.Is(err, store.ErrBusy) {
		t.Fatalf("second open task in c1: %v, want ErrBusy", err)
	}
}

func TestOneOpenDirectTaskPerProject(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := addCodeProject(t, db, "/tmp/p")
	first := openCodeTask(t, db, "c1", p.ID)
	_, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ConversationID: "c2", ProjectID: p.ID, Mode: "direct", Goal: "x"})
	if !errors.Is(err, store.ErrBusy) {
		t.Fatalf("second direct task on project: %v, want ErrBusy", err)
	}
	if err := db.EndCodeTask(ctx, first.ID, "closed", ""); err != nil {
		t.Fatal(err)
	}
	openCodeTask(t, db, "c2", p.ID)
}

func TestTaskSessionAndOpenTask(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := addCodeProject(t, db, "/tmp/p")
	task := openCodeTask(t, db, "c1", p.ID)
	if err := db.SetCodeTaskSession(ctx, task.ID, "ses_1", "opencode", "kimi"); err != nil {
		t.Fatal(err)
	}
	got, err := db.OpenCodeTask(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != task.ID || got.SessionID != "ses_1" || got.Agent != "opencode" || got.Status != "open" {
		t.Fatalf("open task: %+v", got)
	}
	open, err := db.OpenCodeTasks(ctx)
	if err != nil || len(open) != 1 {
		t.Fatalf("open tasks: %v %+v", err, open)
	}
	if err := db.EndCodeTask(ctx, task.ID, "done", "fixed"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OpenCodeTask(ctx, "c1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("open task after end: %v, want ErrNotFound", err)
	}
	done, err := db.GetCodeTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != "done" || done.Summary != "fixed" || done.EndedAt == nil {
		t.Fatalf("ended task: %+v", done)
	}
}

func TestTaskTurnsOldestFirst(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := addCodeProject(t, db, "/tmp/p")
	task := openCodeTask(t, db, "c1", p.ID)
	a, err := db.StartCodeTurn(ctx, task.ID, nil, "b1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.StartCodeTurn(ctx, task.ID, nil, "b2")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishCodeTurn(ctx, a.ID, "a1"); err != nil {
		t.Fatal(err)
	}
	turns, err := db.CodeTurns(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[0].ID != a.ID || turns[1].ID != b.ID {
		t.Fatalf("turns: %+v", turns)
	}
	if turns[0].AfterCommit != "a1" || turns[0].BeforeCommit != "b1" {
		t.Fatalf("first turn: %+v", turns[0])
	}
	if err := db.MarkCodeTurnUndone(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetCodeTurn(ctx, a.ID)
	if err != nil || got.UndoneAt == nil {
		t.Fatalf("undone turn: %v %+v", err, got)
	}
}

func TestApprovalDecidesOnce(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := addCodeProject(t, db, "/tmp/p")
	task := openCodeTask(t, db, "c1", p.ID)
	a, err := db.AddCodeApproval(ctx, store.CodeApproval{TaskID: task.ID, ToolCallID: "t1", Request: json.RawMessage(`{"cmd":"ls"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != "pending" {
		t.Fatalf("new approval status %q", a.Status)
	}
	if err := db.DecideCodeApproval(ctx, a.ID, "allowed", "user"); err != nil {
		t.Fatal(err)
	}
	if err := db.DecideCodeApproval(ctx, a.ID, "rejected", "user"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second decision: %v, want ErrNotFound", err)
	}
}

func TestStaleCodeApprovals(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := addCodeProject(t, db, "/tmp/p")
	task := openCodeTask(t, db, "c1", p.ID)
	for _, id := range []string{"t1", "t2"} {
		if _, err := db.AddCodeApproval(ctx, store.CodeApproval{TaskID: task.ID, ToolCallID: id, Request: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := db.StaleCodeApprovals(ctx, task.ID)
	if err != nil || n != 2 {
		t.Fatalf("stale: %d %v, want 2", n, err)
	}
	pending, err := db.PendingCodeApprovals(ctx, task.ID)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after stale: %v %+v", err, pending)
	}
}

func TestTaskEventsRoundTrip(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := addCodeProject(t, db, "/tmp/p")
	task := openCodeTask(t, db, "c1", p.ID)
	if _, err := db.AddCodeEvent(ctx, store.CodeEvent{TaskID: task.ID, Kind: "tool_call", ToolCallID: "t1", Payload: json.RawMessage(`{"kind":"edit"}`)}); err != nil {
		t.Fatal(err)
	}
	events, err := db.CodeEvents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "tool_call" || events[0].ToolCallID != "t1" {
		t.Fatalf("events: %+v", events)
	}
	var got map[string]string
	if err := json.Unmarshal(events[0].Payload, &got); err != nil || got["kind"] != "edit" {
		t.Fatalf("payload: %s %v", events[0].Payload, err)
	}
}
