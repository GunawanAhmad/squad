package coding

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

func toolEnv(db *store.Store, conv string, project int64, mode string) tools.Env {
	return tools.Env{
		CharacterID: "dev", ConversationID: conv, DB: db,
		Allowed: []string{"start_task", "finish_task"}, TaskProject: project, TaskAgent: "opencode",
	}
}

func run(t *testing.T, env tools.Env, name, args string) string {
	t.Helper()
	reg := tools.New()
	Register(reg)
	res, err := reg.Run(context.Background(), env, name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res.Text
}

func project(t *testing.T, db *store.Store) store.Project {
	t.Helper()
	p, err := db.CreateProject(context.Background(), store.Project{Name: "p", Path: t.TempDir()}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStartTaskCreatesOpenTask(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	run(t, toolEnv(db, "c1", p.ID, "direct"), "start_task", `{"goal":"fix login"}`)
	task, err := db.OpenDirectTask(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Goal != "fix login" || task.ProjectID != p.ID || task.Mode != "direct" || task.Cwd != p.Path || task.CharacterID != "dev" {
		t.Fatalf("task: %+v", task)
	}
	if task.ConversationID != fmt.Sprintf("task:%d", task.ID) {
		t.Fatalf("thread conversation: %q", task.ConversationID)
	}
}

func TestStartTaskNeedsProject(t *testing.T) {
	db := storetest.New(t)
	got := run(t, toolEnv(db, "c1", 0, "direct"), "start_task", `{"goal":"x"}`)
	if got != "No project selected: pick one next to the message box." {
		t.Fatalf("text: %q", got)
	}
}

func TestStartTaskRefusesIsolatedForNow(t *testing.T) {
	db := storetest.New(t)
	p, err := db.CreateProject(context.Background(), store.Project{Name: "p", Path: t.TempDir(), DefaultMode: "isolated"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	got := run(t, toolEnv(db, "c1", p.ID, ""), "start_task", `{"goal":"x"}`)
	if got != "Isolated mode isn't available yet; switch to Direct." {
		t.Fatalf("text: %q", got)
	}
}

func TestStartTaskBusyFolder(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	run(t, toolEnv(db, "c1", p.ID, "direct"), "start_task", `{"goal":"one"}`)
	got := run(t, toolEnv(db, "c2", p.ID, "direct"), "start_task", `{"goal":"two"}`)
	if !strings.HasPrefix(got, "Another task is already editing this folder (task #") {
		t.Fatalf("text: %q", got)
	}
}

func TestFinishTaskEndsOpenTask(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	run(t, toolEnv(db, "c1", p.ID, "direct"), "start_task", `{"goal":"one"}`)
	task, _ := db.OpenDirectTask(context.Background(), p.ID)
	run(t, toolEnv(db, task.ConversationID, 0, ""), "finish_task", `{"summary":"done it"}`)
	got, err := db.GetCodeTask(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "done" || got.Summary != "done it" {
		t.Fatalf("task: %+v", got)
	}
}

func TestFinishTaskWithoutTask(t *testing.T) {
	db := storetest.New(t)
	got := run(t, toolEnv(db, "c1", 0, ""), "finish_task", `{"summary":"x"}`)
	if got != "There is no open task in this chat." {
		t.Fatalf("text: %q", got)
	}
}

func TestStartTaskNeedsCodingModel(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	env := toolEnv(db, "c1", p.ID, "direct")
	env.TaskAgent = "openai"
	if got := run(t, env, "start_task", `{"goal":"x"}`); got != ErrNoCodingAgent.Error() {
		t.Fatalf("text: %q", got)
	}
	if _, err := db.OpenDirectTask(context.Background(), p.ID); err != store.ErrNotFound {
		t.Fatalf("a task was created: %v", err)
	}
}
