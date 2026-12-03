package coding

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func apiRig(t *testing.T) (*API, http.Handler, *rig) {
	t.Helper()
	r := newRig(t)
	a := &API{Store: r.db, Engine: r.e}
	mux := http.NewServeMux()
	a.Routes(mux)
	return a, mux, r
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

func TestUndoOutOfOrderIs409(t *testing.T) {
	_, h, r := apiRig(t)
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
	_, h, _ := apiRig(t)
	if w := call(t, h, "POST", "/api/coding/approvals/999", `{"choice":"allow"}`); w.Code != http.StatusNotFound {
		t.Fatalf("decide: %d %s", w.Code, w.Body)
	}
}

// A chat that reopens mid-turn follows the task by id: running while the turn
// runs, then the finished task with its end.
func TestTaskByIDReportsRunning(t *testing.T) {
	_, h, r := apiRig(t)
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

func TestStatusReportsBothAgents(t *testing.T) {
	a, _, _ := apiRig(t)
	a.Status = func(context.Context) StatusInfo {
		return StatusInfo{Claude: AgentStatus{SignedIn: true}}
	}
	mux := http.NewServeMux()
	a.Routes(mux)
	body := call(t, mux, "GET", "/api/coding/status", "").Body.String()
	if !strings.Contains(body, `"claude":{"signedIn":true`) || !strings.Contains(body, `"opencode":{"signedIn":false`) {
		t.Fatalf("status: %s", body)
	}
}
