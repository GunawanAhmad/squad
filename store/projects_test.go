package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"squad/store"
	"squad/store/storetest"
)

func newProject(t *testing.T, db *store.Store, name, path string, members ...string) store.Project {
	t.Helper()
	p, err := db.CreateProject(context.Background(), store.Project{Name: name, Path: path}, members)
	if err != nil {
		t.Fatalf("create project %q: %v", name, err)
	}
	return p
}

func newTask(t *testing.T, db *store.Store, projectID int64, coder, goal string) store.CodeTask {
	t.Helper()
	task, err := db.CreateCodeTask(context.Background(), store.CodeTask{
		CharacterID: coder, ProjectID: projectID, Mode: "direct", Goal: goal, Cwd: "/tmp/p",
	})
	if err != nil {
		t.Fatalf("create task for %s: %v", coder, err)
	}
	return task
}

// A project owns a room: its members are the room's, and its name is the
// room's name.
func TestCreateProjectOwnsARoom(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()

	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: "/tmp/x"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == 0 || p.Name != "Shop" || p.Path != "/tmp/x" {
		t.Fatalf("project: %+v", p)
	}
	room, err := db.GetRoom(ctx, p.RoomID)
	if err != nil {
		t.Fatal(err)
	}
	if room.Kind != store.RoomProject || strings.Join(room.Members, " ") != "dev" || room.Name != "Shop" {
		t.Fatalf("room: %+v", room)
	}

	got, err := db.GetProject(ctx, p.ID)
	if err != nil || got.RoomID != p.RoomID || got.Name != "Shop" {
		t.Fatalf("get: %+v, %v", got, err)
	}
	byRoom, err := db.ProjectByRoom(ctx, p.RoomID)
	if err != nil || byRoom.ID != p.ID {
		t.Fatalf("by room: %+v, %v", byRoom, err)
	}
	list, err := db.Projects(ctx)
	if err != nil || len(list) != 1 || list[0].ID != p.ID {
		t.Fatalf("projects: %+v, %v", list, err)
	}
}

func TestProjectWithoutFolder(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()

	p := newProject(t, db, "Talk", "", "socrates")
	q := newProject(t, db, "Notes", "", "ria")
	if p.Path != "" || q.Path != "" {
		t.Fatalf("folderless projects have paths: %+v %+v", p, q)
	}
	if _, err := db.CreateProject(ctx, store.Project{Name: "Again", Path: ""}, []string{"dev"}); err != nil {
		t.Fatalf("a third folderless project: %v", err)
	}
	// A folder can belong to one live project only.
	folder := newProject(t, db, "Folder", "/tmp/shared", "dev")
	if _, err := db.CreateProject(ctx, store.Project{Name: "Dup", Path: "/tmp/shared"}, []string{"dev"}); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate folder: %v (want ErrDuplicate)", err)
	}
	if err := db.DeleteProject(ctx, folder.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateProject(ctx, store.Project{Name: "Reused", Path: "/tmp/shared"}, []string{"dev"}); err != nil {
		t.Fatalf("folder after delete: %v", err)
	}
}

// A task works in its own thread conversation, owned by the coder, and that
// thread is not one of the coder's own 1:1 chats.
func TestTaskGetsItsOwnThread(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := newProject(t, db, "Shop", "/tmp/x", "dev")

	task := newTask(t, db, p.ID, "dev", "fix login")
	want := fmt.Sprintf("task:%d", task.ID)
	if task.ConversationID != want {
		t.Fatalf("conversation: %q (want %q)", task.ConversationID, want)
	}
	conv, err := db.GetConversation(ctx, want)
	if err != nil || conv.CharacterID != "dev" {
		t.Fatalf("thread: %+v, %v", conv, err)
	}
	list, err := db.ListConversations(ctx, "dev", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.ID == want {
			t.Fatalf("the task thread is listed as a 1:1 chat: %+v", list)
		}
	}
}

func TestOneOpenTaskPerCoderPerProject(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := newProject(t, db, "Shop", "/tmp/p", "dev")
	q := newProject(t, db, "Site", "/tmp/q", "dev")

	newTask(t, db, p.ID, "dev", "first")
	if _, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "second"}); !errors.Is(err, store.ErrBusy) {
		t.Fatalf("second open task for dev in the project: %v (want ErrBusy)", err)
	}
	// But a coder may hold one open task in each project.
	if _, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: q.ID, Mode: "direct", Goal: "other project"}); err != nil {
		t.Fatalf("open task in another project: %v", err)
	}
	// The open task is found by project and coder.
	got, err := db.OpenProjectTask(ctx, p.ID, "dev")
	if err != nil || got.Goal != "first" {
		t.Fatalf("open project task: %+v, %v", got, err)
	}
	if _, err := db.OpenProjectTask(ctx, p.ID, "sam"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no open task for sam: %v (want ErrNotFound)", err)
	}
}

// Two project-chat messages close together must not start the same new task
// twice: the claim is atomic.
func TestClaimNewTasksOnce(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := newProject(t, db, "Shop", "/tmp/p", "dev")
	task := newTask(t, db, p.ID, "dev", "fix it")

	first, err := db.ClaimNewCodeTasks(ctx, p.ID)
	if err != nil || len(first) != 1 || first[0].ID != task.ID || first[0].StartedAt == nil {
		t.Fatalf("first claim: %+v, %v", first, err)
	}
	second, err := db.ClaimNewCodeTasks(ctx, p.ID)
	if err != nil || len(second) != 0 {
		t.Fatalf("second claim: %+v, %v (want none)", second, err)
	}
}

func TestProjectTasksOpenFirst(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := newProject(t, db, "Shop", "/tmp/p", "dev")
	done := newTask(t, db, p.ID, "dev", "old")
	if err := db.EndCodeTask(ctx, done.ID, "done", "done"); err != nil {
		t.Fatal(err)
	}
	open := newTask(t, db, p.ID, "dev", "now")

	tasks, err := db.ProjectTasks(ctx, p.ID)
	if err != nil || len(tasks) != 2 || tasks[0].ID != open.ID || tasks[1].ID != done.ID {
		t.Fatalf("project tasks: %+v, %v", tasks, err)
	}
}

func TestRenameAndAutoProject(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := newProject(t, db, "Shop", "/tmp/p", "dev")

	got, err := db.RenameProject(ctx, p.ID, "Store")
	if err != nil || got.Name != "Store" {
		t.Fatalf("rename: %+v, %v", got, err)
	}
	if room, _ := db.GetRoom(ctx, p.RoomID); room.Name != "Store" {
		t.Fatalf("room name after rename: %+v", room)
	}
	if err := db.SetProjectAuto(ctx, p.ID, true); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetProject(ctx, p.ID)
	if err != nil || !got.AutoApprove {
		t.Fatalf("auto: %+v, %v", got, err)
	}
	if _, err := db.GetProject(ctx, 9999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
}

func TestDeleteProjectHidesRoomAndProject(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := newProject(t, db, "Shop", "/tmp/p", "dev")

	if err := db.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetProject(ctx, p.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("project after delete: %v", err)
	}
	if _, err := db.GetRoom(ctx, p.RoomID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("room after delete: %v", err)
	}
	// Everyone keeps their copy, so the members still remember it.
	if _, err := db.GetConversation(ctx, "room:"+p.RoomID+":me"); err != nil {
		t.Fatalf("the transcript after delete: %v", err)
	}
}
