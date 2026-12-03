package projects_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"squad/character"
	"squad/coding"
	"squad/projects"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

func rig(t *testing.T) (*projects.API, *store.Store, http.Handler) {
	t.Helper()
	db := storetest.New(t)
	home := t.TempDir()
	roster := character.NewRoster([]character.Character{
		{ID: "dev", Name: "Dev", Model: "fake-model", Coding: true},
		{ID: "sam", Name: "Sam", Model: "fake-model"},
		{ID: "ria", Name: "Ria", Model: "fake-model"},
	}, tools.New())
	a := &projects.API{
		Store: db, Roster: roster, Tasks: &coding.Engine{Store: db},
		Home: home, AgentHome: filepath.Join(home, "squad", "agent-home"),
	}
	mux := http.NewServeMux()
	a.Routes(mux)
	return a, db, mux
}

func call(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type projectJSON struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	IsGit       bool   `json:"isGit"`
	AutoApprove bool   `json:"autoApprove"`
	CreatedAt   string `json:"createdAt"`
	Room        struct {
		ID      string   `json:"id"`
		Name    string   `json:"name"`
		Kind    string   `json:"kind"`
		Members []string `json:"members"`
		Session int      `json:"session"`
	} `json:"room"`
}

func TestCreateProjectValidation(t *testing.T) {
	a, db, h := rig(t)
	mkdir(t, filepath.Join(a.Home, "shop"))
	file := filepath.Join(a.Home, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	w := call(t, h, "POST", "/api/projects", `{"name":"Shop","path":"~/shop","members":["dev"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var made projectJSON
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if made.Name != "Shop" || made.Path != filepath.Join(a.Home, "shop") || made.Room.Kind != "project" ||
		strings.Join(made.Room.Members, " ") != "dev" || made.Room.Name != "Shop" {
		t.Fatalf("project: %+v", made)
	}

	cases := []struct {
		name string
		body string
		want int
	}{
		{"empty name", `{"name":"  ","members":["dev"]}`, http.StatusBadRequest},
		{"long name", `{"name":"` + strings.Repeat("x", 61) + `","members":["dev"]}`, http.StatusBadRequest},
		{"unknown character", `{"name":"x","members":["bob"]}`, http.StatusBadRequest},
		{"me as a member", `{"name":"x","members":["me"]}`, http.StatusBadRequest},
		{"no members", `{"name":"x","members":[]}`, http.StatusBadRequest},
		{"bad json", `{`, http.StatusBadRequest},
		{"outside home", `{"name":"x","path":"/etc","members":["dev"]}`, http.StatusBadRequest},
		{"not a folder", `{"name":"x","path":"` + file + `","members":["dev"]}`, http.StatusBadRequest},
		{"the whole home", `{"name":"x","path":"~","members":["dev"]}`, http.StatusBadRequest},
		{"duplicate folder", `{"name":"again","path":"~/shop","members":["dev"]}`, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if w := call(t, h, "POST", "/api/projects", tc.body); w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body)
			}
		})
	}

	// A folderless project is fine, and two of them don't collide.
	w = call(t, h, "POST", "/api/projects", `{"name":"Talk","members":["ria"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("folderless: %d %s", w.Code, w.Body)
	}
	w = call(t, h, "POST", "/api/projects", `{"name":"Notes","members":["sam"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("second folderless: %d %s", w.Code, w.Body)
	}

	list := call(t, h, "GET", "/api/projects", "")
	var all []projectJSON
	if err := json.Unmarshal(list.Body.Bytes(), &all); err != nil || len(all) != 3 {
		t.Fatalf("projects: %+v, %v (%s)", all, err, list.Body)
	}
	if w := call(t, h, "GET", fmt.Sprintf("/api/projects/%d", made.ID), ""); w.Code != http.StatusOK {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "GET", "/api/projects/9999", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown project: %d %s", w.Code, w.Body)
	}
	_ = db
}

func TestPatchProject(t *testing.T) {
	_, db, h := rig(t)
	p, err := db.CreateProject(context.Background(), store.Project{Name: "Shop"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	w := call(t, h, "PATCH", fmt.Sprintf("/api/projects/%d", p.ID), `{"name":"Store","autoApprove":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	var got projectJSON
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Name != "Store" || !got.AutoApprove {
		t.Fatalf("patched: %+v, %v", got, err)
	}
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/projects/%d", p.ID), `{"name":"`+strings.Repeat("x", 61)+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("long name: %d %s", w.Code, w.Body)
	}
}

func TestProjectMembers(t *testing.T) {
	_, db, h := rig(t)
	p, err := db.CreateProject(context.Background(), store.Project{Name: "Shop"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/projects/%d/members", p.ID)

	w := call(t, h, "POST", path, `{"characterId":"sam"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sam"`) {
		t.Fatalf("invite: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "POST", path, `{"characterId":"nobody"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown character: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "POST", path, `{"characterId":"me"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("me: %d %s", w.Code, w.Body)
	}

	w = call(t, h, "DELETE", path+"/sam", "")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"sam"`) {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	w = call(t, h, "DELETE", path+"/dev", "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "A project needs at least one character.") {
		t.Fatalf("last member: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "DELETE", path+"/ria", ""); w.Code != http.StatusNotFound {
		t.Fatalf("non-member: %d %s", w.Code, w.Body)
	}
}

func TestRemoveCoderClosesItsTask(t *testing.T) {
	_, db, h := rig(t)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: "/tmp/shop"}, []string{"dev", "sam"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "fix it", Cwd: "/tmp/shop"})
	if err != nil {
		t.Fatal(err)
	}

	w := call(t, h, "DELETE", fmt.Sprintf("/api/projects/%d/members/dev", p.ID), "")
	if w.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	got, err := db.GetCodeTask(ctx, task.ID)
	if err != nil || got.Status != "closed" {
		t.Fatalf("task after removal: %+v, %v", got, err)
	}
	room, err := db.GetRoom(ctx, p.RoomID)
	if err != nil || strings.Join(room.Members, " ") != "sam" {
		t.Fatalf("members: %+v, %v", room, err)
	}
}

func TestDeleteProjectClosesTasksKeepsCopies(t *testing.T) {
	_, db, h := rig(t)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: "/tmp/shop"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "fix it", Cwd: "/tmp/shop"})
	if err != nil {
		t.Fatal(err)
	}

	if w := call(t, h, "DELETE", fmt.Sprintf("/api/projects/%d", p.ID), ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	got, err := db.GetCodeTask(ctx, task.ID)
	if err != nil || got.Status != "closed" {
		t.Fatalf("task after delete: %+v, %v", got, err)
	}
	if _, err := db.GetProject(ctx, p.ID); err == nil {
		t.Fatal("the project is still live")
	}
	if _, err := db.GetRoom(ctx, p.RoomID); err == nil {
		t.Fatal("the project's room is still live")
	}
	// The members keep their copies, so they still remember the project.
	if _, err := db.GetConversation(ctx, "room:"+p.RoomID+":dev"); err != nil {
		t.Fatalf("dev's copy: %v", err)
	}
}

func TestProjectTasksList(t *testing.T) {
	_, db, h := rig(t)
	ctx := context.Background()
	p, err := db.CreateProject(ctx, store.Project{Name: "Shop", Path: "/tmp/shop"}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "fix it", Cwd: "/tmp/shop"})
	if err != nil {
		t.Fatal(err)
	}
	w := call(t, h, "GET", fmt.Sprintf("/api/projects/%d/tasks", p.ID), "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"goal":"fix it"`) ||
		!strings.Contains(w.Body.String(), fmt.Sprintf(`"id":%d`, task.ID)) ||
		!strings.Contains(w.Body.String(), `"conversationId":"task:`+fmt.Sprint(task.ID)+`"`) {
		t.Fatalf("tasks: %d %s", w.Code, w.Body)
	}
}

func TestDirsListsFoldersOnly(t *testing.T) {
	a, _, h := rig(t)
	root := mkdir(t, filepath.Join(a.Home, "code"))
	mkdir(t, filepath.Join(root, "a", ".git"))
	mkdir(t, filepath.Join(root, ".hidden"))
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Path string `json:"path"`
		Dirs []struct {
			Name string `json:"name"`
			Git  bool   `json:"git"`
		} `json:"dirs"`
	}
	w := call(t, h, "GET", "/api/projects/dirs?path=~/code", "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if len(got.Dirs) != 1 || got.Dirs[0].Name != "a" || !got.Dirs[0].Git {
		t.Fatalf("dirs: %+v", got.Dirs)
	}
	w = call(t, h, "GET", "/api/projects/dirs?path=~/code&hidden=1", "")
	if !strings.Contains(w.Body.String(), `".hidden"`) || strings.Contains(w.Body.String(), "f.txt") {
		t.Fatalf("hidden=1: %s", w.Body)
	}
	if w := call(t, h, "GET", "/api/projects/dirs?path=/etc", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("dirs /etc: %d %s", w.Code, w.Body)
	}
}

func TestCreateProjectDetectsGit(t *testing.T) {
	a, _, h := rig(t)
	p := mkdir(t, filepath.Join(a.Home, "repo"))
	if out, err := exec.Command("git", "-C", p, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w := call(t, h, "POST", "/api/projects", `{"name":"repo","path":"~/repo","members":["dev"]}`)
	var got projectJSON
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !got.IsGit || got.Path != p {
		t.Fatalf("project: %v %s", err, w.Body)
	}
}

func TestProjectPathRefusesAgentHome(t *testing.T) {
	a, _, h := rig(t)
	mkdir(t, filepath.Join(a.AgentHome, "x"))
	for _, path := range []string{filepath.Join(a.AgentHome, "x"), filepath.Dir(a.AgentHome), a.Home + "/other"} {
		if path == a.Home+"/other" {
			continue // a sibling folder is fine
		}
		w := call(t, h, "POST", "/api/projects", `{"name":"x","path":"`+path+`","members":["dev"]}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("add %s: %d %s", path, w.Code, w.Body)
		}
	}
	sib := mkdir(t, filepath.Join(a.Home, "other"))
	if w := call(t, h, "POST", "/api/projects", `{"name":"other","path":"`+sib+`","members":["dev"]}`); w.Code != http.StatusCreated {
		t.Fatalf("sibling: %d %s", w.Code, w.Body)
	}
}
