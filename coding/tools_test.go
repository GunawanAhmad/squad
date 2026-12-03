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

func toolEnv(db *store.Store, conv string, project int64) tools.Env {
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

func TestStartTaskInProject(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	run(t, toolEnv(db, "c1", p.ID), "start_task", `{"goal":"fix login"}`)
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

// Work starts only from a project's chat: a 1:1 turn has no project.
func TestStartTaskRefusedOutsideProject(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	got := run(t, toolEnv(db, "c1", 0), "start_task", `{"goal":"x"}`)
	if got != "Coding tasks start in a project: ask me in the project's chat." {
		t.Fatalf("text: %q", got)
	}
	if tasks, err := db.ProjectTasks(context.Background(), p.ID); err != nil || len(tasks) != 0 {
		t.Fatalf("a task was created: %+v, %v", tasks, err)
	}
}

func TestStartTaskNeedsFolder(t *testing.T) {
	db := storetest.New(t)
	p, err := db.CreateProject(context.Background(), store.Project{Name: "talk"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	got := run(t, toolEnv(db, "c1", p.ID), "start_task", `{"goal":"x"}`)
	if got != "This project has no folder to work in." {
		t.Fatalf("text: %q", got)
	}
	if tasks, err := db.ProjectTasks(context.Background(), p.ID); err != nil || len(tasks) != 0 {
		t.Fatalf("a task was created: %+v, %v", tasks, err)
	}
}

func TestStartTaskRefusesIsolatedForNow(t *testing.T) {
	db := storetest.New(t)
	p, err := db.CreateProject(context.Background(), store.Project{Name: "p", Path: t.TempDir(), DefaultMode: "isolated"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	got := run(t, toolEnv(db, "c1", p.ID), "start_task", `{"goal":"x"}`)
	if got != "Isolated mode isn't available yet." {
		t.Fatalf("text: %q", got)
	}
}

func TestStartTaskBusyFolder(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	run(t, toolEnv(db, "c1", p.ID), "start_task", `{"goal":"one"}`)
	sam := toolEnv(db, "c2", p.ID)
	sam.CharacterID = "sam"
	got := run(t, sam, "start_task", `{"goal":"two"}`)
	if !strings.HasPrefix(got, "Another task is already editing this folder (task #") {
		t.Fatalf("text: %q", got)
	}
}

func TestStartTaskOneOpenPerCoder(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := project(t, db)
	run(t, toolEnv(db, "c1", p.ID), "start_task", `{"goal":"one"}`)
	first, err := db.OpenProjectTask(ctx, p.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	got := run(t, toolEnv(db, "c2", p.ID), "start_task", `{"goal":"two"}`)
	want := fmt.Sprintf("You already have an open task in this project (task #%d).", first.ID)
	if got != want {
		t.Fatalf("text: %q, want %q", got, want)
	}
}

func TestFinishTaskEndsOpenTask(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	run(t, toolEnv(db, "c1", p.ID), "start_task", `{"goal":"one"}`)
	task, _ := db.OpenDirectTask(context.Background(), p.ID)
	run(t, toolEnv(db, task.ConversationID, 0), "finish_task", `{"summary":"done it"}`)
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
	got := run(t, toolEnv(db, "c1", 0), "finish_task", `{"summary":"x"}`)
	if got != "There is no open task in this chat." {
		t.Fatalf("text: %q", got)
	}
}

func TestStartTaskNeedsCodingModel(t *testing.T) {
	db := storetest.New(t)
	p := project(t, db)
	env := toolEnv(db, "c1", p.ID)
	env.TaskAgent = "openai"
	if got := run(t, env, "start_task", `{"goal":"x"}`); got != ErrNoCodingAgent.Error() {
		t.Fatalf("text: %q", got)
	}
	if _, err := db.OpenDirectTask(context.Background(), p.ID); err != store.ErrNotFound {
		t.Fatalf("a task was created: %v", err)
	}
}
