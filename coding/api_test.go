package coding

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"squad/store"
)

func apiRig(t *testing.T) (*API, string, http.Handler, *rig) {
	t.Helper()
	r := newRig(t)
	home := t.TempDir()
	a := &API{Store: r.db, Engine: r.e, Home: home, AgentHome: filepath.Join(home, "squad", "agent-home"),
		Policy: func(p store.CodeProject) SrtSettings { return Policy(PolicyInput{Home: home, Folder: p.Path}) }}
	mux := http.NewServeMux()
	a.Routes(mux)
	return a, home, mux, r
}

func call(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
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

func TestAddProjectResolvesSymlinkDuplicate(t *testing.T) {
	_, home, h, _ := apiRig(t)
	p := mkdir(t, filepath.Join(home, "p"))
	if err := os.Symlink(p, filepath.Join(home, "link-to-p")); err != nil {
		t.Fatal(err)
	}
	if w := call(t, h, "POST", "/api/coding/projects", `{"path":"`+p+`","name":"p"}`); w.Code != http.StatusCreated {
		t.Fatalf("first add: %d %s", w.Code, w.Body)
	}
	w := call(t, h, "POST", "/api/coding/projects", `{"path":"`+filepath.Join(home, "link-to-p")+`/","name":"again"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "That folder is already a project.") {
		t.Fatalf("duplicate through a link: %d %s", w.Code, w.Body)
	}
}

func TestAddProjectRejectsHomeAndAgentHome(t *testing.T) {
	a, home, h, _ := apiRig(t)
	mkdir(t, filepath.Join(a.AgentHome, "x"))
	for _, path := range []string{"~", home, filepath.Join(a.AgentHome, "x"), "/etc", filepath.Join(home, "missing")} {
		if w := call(t, h, "POST", "/api/coding/projects", `{"path":"`+path+`","name":"x"}`); w.Code != http.StatusBadRequest {
			t.Fatalf("add %s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestAddProjectDetectsGit(t *testing.T) {
	_, home, h, _ := apiRig(t)
	p := mkdir(t, filepath.Join(home, "repo"))
	if out, err := exec.Command("git", "-C", p, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w := call(t, h, "POST", "/api/coding/projects", `{"path":"~/repo","name":"repo"}`)
	var got struct {
		IsGit bool   `json:"isGit"`
		Path  string `json:"path"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !got.IsGit || got.Path != p {
		t.Fatalf("project: %v %s", err, w.Body)
	}
}

func TestDirsListsFoldersOnly(t *testing.T) {
	_, home, h, _ := apiRig(t)
	root := mkdir(t, filepath.Join(home, "code"))
	mkdir(t, filepath.Join(root, "a", ".git"))
	mkdir(t, filepath.Join(root, ".hidden"))
	write(t, root, "f.txt", "x")
	var got struct {
		Path string `json:"path"`
		Dirs []struct {
			Name string `json:"name"`
			Git  bool   `json:"git"`
		} `json:"dirs"`
	}
	w := call(t, h, "GET", "/api/coding/dirs?path=~/code", "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if len(got.Dirs) != 1 || got.Dirs[0].Name != "a" || !got.Dirs[0].Git {
		t.Fatalf("dirs: %+v", got.Dirs)
	}
	w = call(t, h, "GET", "/api/coding/dirs?path=~/code&hidden=1", "")
	if !strings.Contains(w.Body.String(), `".hidden"`) || strings.Contains(w.Body.String(), "f.txt") {
		t.Fatalf("hidden=1: %s", w.Body)
	}
}

func TestDirsOutsideHome(t *testing.T) {
	_, _, h, _ := apiRig(t)
	if w := call(t, h, "GET", "/api/coding/dirs?path=/etc", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("dirs /etc: %d %s", w.Code, w.Body)
	}
}

func TestUndoOutOfOrderIs409(t *testing.T) {
	_, _, h, r := apiRig(t)
	ctx := context.Background()
	var ids []int64
	for i := 0; i < 2; i++ {
		turn, err := r.db.StartCodeTurn(ctx, r.task.ID, nil, "b")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.db.FinishCodeTurn(ctx, turn.ID, "a"); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, turn.ID)
	}
	w := call(t, h, "POST", "/api/coding/turns/"+itoa(ids[0])+"/undo", `{"paths":["a.go"]}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Undo the newer turn first.") {
		t.Fatalf("undo out of order: %d %s", w.Code, w.Body)
	}
}

func TestDecideUnknownApprovalIs404(t *testing.T) {
	_, _, h, _ := apiRig(t)
	if w := call(t, h, "POST", "/api/coding/approvals/999", `{"choice":"allow"}`); w.Code != http.StatusNotFound {
		t.Fatalf("decide: %d %s", w.Code, w.Body)
	}
}

func TestOpenTaskForConversation(t *testing.T) {
	_, _, h, r := apiRig(t)
	w := call(t, h, "GET", "/api/coding/tasks/open?conversation=c1", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"goal":"fix the login"`) {
		t.Fatalf("open task: %d %s", w.Code, w.Body)
	}
	if err := r.e.CloseTask(context.Background(), r.task.ID, "closed"); err != nil {
		t.Fatal(err)
	}
	if w := call(t, h, "GET", "/api/coding/tasks/open?conversation=c1", ""); w.Code != http.StatusNoContent {
		t.Fatalf("after close: %d %s", w.Code, w.Body)
	}
}

// A chat that reopens mid-turn follows the task by id: running while the turn
// runs, then the finished task with its end.
func TestTaskByIDReportsRunning(t *testing.T) {
	_, _, h, r := apiRig(t)
	path := "/api/coding/tasks/" + itoa(r.task.ID)
	r.e.touch(r.task.ID)
	w := call(t, h, "GET", path, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"running":true`) || !strings.Contains(w.Body.String(), `"activeAt":"`) {
		t.Fatalf("running task: %d %s", w.Code, w.Body)
	}
	r.e.mu.Lock()
	delete(r.e.active, r.task.ID)
	r.e.mu.Unlock()
	if err := r.e.CloseTask(context.Background(), r.task.ID, "done"); err != nil {
		t.Fatal(err)
	}
	w = call(t, h, "GET", path, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"running":false`) || !strings.Contains(w.Body.String(), `"status":"done"`) {
		t.Fatalf("finished task: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "GET", "/api/coding/tasks/99999", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown task: %d %s", w.Code, w.Body)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestAddProjectRejectsFolderContainingAgentHome(t *testing.T) {
	a, home, h, _ := apiRig(t)
	mkdir(t, a.AgentHome)
	// The app's own repo (agent-home's parent) and anything above it hold the
	// chat agents' unsandboxed homes, backups and .env.
	for _, path := range []string{filepath.Join(home, "squad"), filepath.Dir(filepath.Join(home, "squad"))} {
		if path == home {
			continue // refused for being the home folder already
		}
		w := call(t, h, "POST", "/api/coding/projects", `{"path":"`+path+`","name":"x"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("add %s: %d %s", path, w.Code, w.Body)
		}
	}
	// A sibling folder is fine.
	sib := mkdir(t, filepath.Join(home, "other"))
	if w := call(t, h, "POST", "/api/coding/projects", `{"path":"`+sib+`","name":"other"}`); w.Code != http.StatusCreated {
		t.Fatalf("sibling: %d %s", w.Code, w.Body)
	}
}

func TestSetAutoApprove(t *testing.T) {
	_, _, h, r := apiRig(t)
	pid := itoa(r.project.ID)
	if w := call(t, h, "PATCH", "/api/coding/projects/"+pid, `{"autoApprove":true}`); w.Code != http.StatusNoContent {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "GET", "/api/coding/projects", ""); !strings.Contains(w.Body.String(), `"autoApprove":true`) {
		t.Fatalf("projects: %s", w.Body)
	}
	if w := call(t, h, "PATCH", "/api/coding/projects/"+pid, `{"defaultMode":"isolated"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("isolated: %d %s", w.Code, w.Body)
	}
}

func TestStatusReportsBothAgents(t *testing.T) {
	a, _, _, _ := apiRig(t)
	a.Status = func(context.Context) StatusInfo {
		return StatusInfo{Srt: true, Claude: AgentStatus{SignedIn: true}}
	}
	mux := http.NewServeMux()
	a.Routes(mux)
	body := call(t, mux, "GET", "/api/coding/status", "").Body.String()
	if !strings.Contains(body, `"claude":{"signedIn":true`) || !strings.Contains(body, `"opencode":{"signedIn":false`) {
		t.Fatalf("status: %s", body)
	}
}
