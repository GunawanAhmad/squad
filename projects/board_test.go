package projects_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"squad/board"
	"squad/character"
	"squad/coding"
	"squad/projects"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

type boardColumn struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Position     int    `json:"position"`
	DefaultOwner string `json:"defaultOwner"`
	Gate         bool   `json:"gate"`
	IsFirst      bool   `json:"isFirst"`
	IsLast       bool   `json:"isLast"`
	Work         bool   `json:"work"`
}

type cardResult struct {
	EventID int64  `json:"eventId"`
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Author  string `json:"author"`
}

type boardCard struct {
	ID                int64       `json:"id"`
	ProjectID         int64       `json:"projectId"`
	ColumnID          int64       `json:"columnId"`
	Title             string      `json:"title"`
	Description       string      `json:"description"`
	Assignee          string      `json:"assignee"`
	AssigneeName      string      `json:"assigneeName"`
	State             string      `json:"state"`
	StateReason       string      `json:"stateReason"`
	StallCode         string      `json:"stallCode"`
	NeedsApproval     bool        `json:"needsApproval"`
	LatestResult      *cardResult `json:"latestResult"`
	LatestTaskID      int64       `json:"latestTaskId"`
	LatestTaskOpen    bool        `json:"latestTaskOpen"`
	LatestTaskRunning bool        `json:"latestTaskRunning"`
}

type boardResponse struct {
	ProjectID int64         `json:"projectId"`
	Columns   []boardColumn `json:"columns"`
	Cards     []boardCard   `json:"cards"`
	NeedsYou  int           `json:"needsYou"`
}

type cardEvent struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	Actor    string `json:"actor"`
	Note     string `json:"note"`
	FromCol  *int64 `json:"fromColumnId"`
	ToCol    *int64 `json:"toColumnId"`
	TaskID   *int64 `json:"taskId"`
	Assigned string `json:"toAssignee"`
}

type cardTask struct {
	ID       int64  `json:"id"`
	Status   string `json:"status"`
	Summary  string `json:"summary"`
	Assignee string `json:"characterId"`
}

type cardDetail struct {
	boardCard
	Results []cardResult `json:"results"`
	Events  []cardEvent  `json:"events"`
	Tasks   []cardTask   `json:"tasks"`
}

func boardRig(t *testing.T) (*projects.API, *store.Store, http.Handler) {
	t.Helper()
	db := storetest.New(t)
	home := t.TempDir()
	roster := character.NewRoster([]character.Character{
		{ID: "dev", Name: "Dev", Model: "fake-model", Coding: true},
		{ID: "sam", Name: "Sam", Model: "fake-model"},
		{ID: "ria", Name: "Ria", Model: "fake-model"},
	}, tools.New())
	be := &board.Engine{Store: db, Roster: roster}
	closer := &coding.Engine{Store: db, OnEnd: func(ctx context.Context, task store.CodeTask) {
		if err := be.TaskEnded(ctx, task.ID); err != nil {
			t.Logf("task end: %v", err)
		}
	}}
	a := &projects.API{
		Store: db, Roster: roster, Tasks: closer, Board: be,
		Home: home, AgentHome: filepath.Join(home, "squad", "agent-home"),
	}
	mux := http.NewServeMux()
	a.Routes(mux)
	return a, db, mux
}

func makeProject(t *testing.T, h http.Handler, body string) projectJSON {
	t.Helper()
	w := call(t, h, "POST", "/api/projects", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", w.Code, w.Body)
	}
	var p projectJSON
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return p
}

func readBoard(t *testing.T, h http.Handler, projectID int64) boardResponse {
	t.Helper()
	w := call(t, h, "GET", fmt.Sprintf("/api/projects/%d/board", projectID), "")
	if w.Code != http.StatusOK {
		t.Fatalf("board: %d %s", w.Code, w.Body)
	}
	var b boardResponse
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return b
}

func findColumn(t *testing.T, b boardResponse, name string) boardColumn {
	t.Helper()
	for _, c := range b.Columns {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no column %q in %+v", name, b.Columns)
	return boardColumn{}
}

func readCard(t *testing.T, h http.Handler, id int64) cardDetail {
	t.Helper()
	w := call(t, h, "GET", fmt.Sprintf("/api/cards/%d", id), "")
	if w.Code != http.StatusOK {
		t.Fatalf("card: %d %s", w.Code, w.Body)
	}
	var c cardDetail
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return c
}

func TestBoardDefaults(t *testing.T) {
	_, _, h := boardRig(t)
	p := makeProject(t, h, `{"name":"Shop","members":["dev","ria"]}`)
	b := readBoard(t, h, p.ID)
	if b.ProjectID != p.ID || b.NeedsYou != 0 || len(b.Columns) != 4 || len(b.Cards) != 0 {
		t.Fatalf("board: %+v", b)
	}
	want := []string{"To do", "Doing", "Sign off", "Done"}
	for i, c := range b.Columns {
		if c.Name != want[i] || c.Position != i || c.IsFirst != (i == 0) || c.IsLast != (i == 3) || c.Work != (i == 1) {
			t.Fatalf("column %d: %+v", i, c)
		}
	}
	if !b.Columns[2].Gate {
		t.Fatal("Sign off is not a gate")
	}
}

func TestCreateCardMoveAndDelete(t *testing.T) {
	_, _, h := boardRig(t)
	p := makeProject(t, h, `{"name":"Shop","members":["dev","ria"]}`)
	b := readBoard(t, h, p.ID)
	doing := findColumn(t, b, "Doing")
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Write a note","description":"The brief","columnId":%d,"assignee":"dev"}`, doing.ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create card: %d %s", w.Code, w.Body)
	}
	var made cardDetail
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	// A coder in a folderless project is the stall that remains in piece 3.
	if made.State != "stalled" || made.StateReason != "this project has no folder" || made.ColumnID != doing.ID || made.Assignee != "dev" {
		t.Fatalf("created card: %+v", made)
	}
	if b := readBoard(t, h, p.ID); b.NeedsYou != 1 {
		t.Fatalf("stalled card not in needs you: %+v", b)
	}

	todo := findColumn(t, readBoard(t, h, p.ID), "To do")
	w = call(t, h, "PATCH", fmt.Sprintf("/api/cards/%d", made.ID), fmt.Sprintf(`{"columnId":%d}`, todo.ID))
	if w.Code != http.StatusOK {
		t.Fatalf("move card: %d %s", w.Code, w.Body)
	}
	got := readCard(t, h, made.ID)
	if got.ColumnID != todo.ID || got.State != "idle" || got.StateReason != "" {
		t.Fatalf("moved card: %+v", got)
	}
	if b := readBoard(t, h, p.ID); b.NeedsYou != 0 || len(b.Cards) != 1 {
		t.Fatalf("board after move: %+v", b)
	}

	done := findColumn(t, readBoard(t, h, p.ID), "Done")
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/cards/%d", made.ID), fmt.Sprintf(`{"columnId":%d}`, done.ID)); w.Code != http.StatusOK {
		t.Fatalf("move to done: %d %s", w.Code, w.Body)
	}
	if got := readCard(t, h, made.ID); got.State != "idle" || got.ColumnID != done.ID {
		t.Fatalf("done card: %+v", got)
	}
	if w := call(t, h, "DELETE", fmt.Sprintf("/api/cards/%d", made.ID), ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "GET", fmt.Sprintf("/api/cards/%d", made.ID), ""); w.Code != http.StatusNotFound {
		t.Fatalf("deleted card: %d %s", w.Code, w.Body)
	}
	if b := readBoard(t, h, p.ID); len(b.Cards) != 0 {
		t.Fatalf("board after delete: %+v", b)
	}
}

func TestDefaultOwnerAndAssigneeOverride(t *testing.T) {
	a, _, h := boardRig(t)
	mkdir(t, filepath.Join(a.Home, "shop"))
	p := makeProject(t, h, `{"name":"Shop","path":"~/shop","members":["dev","ria"]}`)
	b := readBoard(t, h, p.ID)
	doing := findColumn(t, b, "Doing")
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/board/columns/%d", doing.ID), `{"defaultOwner":"ria"}`); w.Code != http.StatusOK {
		t.Fatalf("set owner: %d %s", w.Code, w.Body)
	}
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Owned","columnId":%d,"assignee":"dev"}`, doing.ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var made cardDetail
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	if made.Assignee != "ria" {
		t.Fatalf("default owner did not win: %+v", made)
	}
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/cards/%d", made.ID), `{"assignee":"dev"}`); w.Code != http.StatusOK {
		t.Fatalf("override: %d %s", w.Code, w.Body)
	}
	got := readCard(t, h, made.ID)
	if got.Assignee != "dev" || got.State != "working" || got.LatestTaskID == 0 {
		t.Fatalf("override card: %+v", got)
	}
	var assigned *cardEvent
	for i := range got.Events {
		if got.Events[i].Kind == "assigned" && got.Events[i].Actor == "me" {
			assigned = &got.Events[i]
		}
	}
	if assigned == nil || assigned.Assigned != "dev" {
		t.Fatalf("assigned event: %+v", got.Events)
	}
}

func TestUserMoveStopsTheTask(t *testing.T) {
	a, _, h := boardRig(t)
	mkdir(t, filepath.Join(a.Home, "shop"))
	p := makeProject(t, h, `{"name":"Shop","path":"~/shop","members":["dev"]}`)
	b := readBoard(t, h, p.ID)
	doing := findColumn(t, b, "Doing")
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Fix it","columnId":%d,"assignee":"dev"}`, doing.ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var made cardDetail
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	if made.State != "working" || made.LatestTaskID == 0 {
		t.Fatalf("card did not start: %+v", made)
	}
	signoff := findColumn(t, readBoard(t, h, p.ID), "Sign off")
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/cards/%d", made.ID), fmt.Sprintf(`{"columnId":%d}`, signoff.ID)); w.Code != http.StatusOK {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	got := readCard(t, h, made.ID)
	if got.ColumnID != signoff.ID || got.State != "idle" {
		t.Fatalf("card after user move: %+v", got)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].Status != "closed" {
		t.Fatalf("the task was not closed: %+v", got.Tasks)
	}
	for _, e := range got.Events {
		if e.Kind == "stalled" {
			t.Fatalf("the stopped task stalled the card: %+v", got.Events)
		}
	}
	if b := readBoard(t, h, p.ID); b.NeedsYou != 1 {
		t.Fatalf("gate card not in needs you: %+v", b)
	}
}

func TestColumnsAPI(t *testing.T) {
	_, _, h := boardRig(t)
	p := makeProject(t, h, `{"name":"Shop","members":["dev","ria"]}`)
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/columns", p.ID), `{"name":"Review"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create column: %d %s", w.Code, w.Body)
	}
	var review boardColumn
	if err := json.Unmarshal(w.Body.Bytes(), &review); err != nil || review.Name != "Review" || review.Position != 3 {
		t.Fatalf("column: %+v, %v (%s)", review, err, w.Body)
	}
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/board/columns/%d", review.ID), `{"name":"QA","defaultOwner":"ria","gate":true}`); w.Code != http.StatusOK {
		t.Fatalf("update column: %d %s", w.Code, w.Body)
	}
	b := readBoard(t, h, p.ID)
	if c := findColumn(t, b, "QA"); c.DefaultOwner != "ria" || !c.Gate {
		t.Fatalf("updated column: %+v", c)
	}
	ids := make([]int64, 0, len(b.Columns))
	for _, c := range b.Columns {
		ids = append(ids, c.ID)
	}
	// Move QA to position 1.
	ids[3], ids[1] = ids[1], ids[3]
	body, _ := json.Marshal(map[string]any{"ids": ids})
	if w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/columns/order", p.ID), string(body)); w.Code != http.StatusOK {
		t.Fatalf("order: %d %s", w.Code, w.Body)
	}
	b = readBoard(t, h, p.ID)
	if b.Columns[1].Name != "QA" || b.Columns[1].Position != 1 {
		t.Fatalf("after order: %+v", b.Columns)
	}
	if w := call(t, h, "DELETE", fmt.Sprintf("/api/board/columns/%d", review.ID), ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete empty: %d %s", w.Code, w.Body)
	}

	b = readBoard(t, h, p.ID)
	doing := findColumn(t, b, "Doing")
	if w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Keep","columnId":%d,"assignee":"ria"}`, doing.ID)); w.Code != http.StatusCreated {
		t.Fatalf("card: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "DELETE", fmt.Sprintf("/api/board/columns/%d", doing.ID), ""); w.Code != http.StatusConflict {
		t.Fatalf("delete non-empty: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/board/columns/%d", findColumn(t, b, "To do").ID), `{"gate":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("gate on first: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/board/columns/%d", doing.ID), `{"defaultOwner":"bob"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad owner: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "PATCH", fmt.Sprintf("/api/board/columns/%d", doing.ID), `{"defaultOwner":"me"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("me as owner: %d %s", w.Code, w.Body)
	}

	// Two columns is the floor.
	two := makeProject(t, h, `{"name":"Two","members":["ria"]}`)
	for _, name := range []string{"Sign off", "Doing"} {
		id := findColumn(t, readBoard(t, h, two.ID), name).ID
		if w := call(t, h, "DELETE", fmt.Sprintf("/api/board/columns/%d", id), ""); w.Code != http.StatusNoContent {
			t.Fatalf("clear %s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := call(t, h, "DELETE", fmt.Sprintf("/api/board/columns/%d", findColumn(t, readBoard(t, h, two.ID), "To do").ID), ""); w.Code != http.StatusConflict {
		t.Fatalf("delete under two: %d %s", w.Code, w.Body)
	}
}

func TestNeedsEndpoint(t *testing.T) {
	_, _, h := boardRig(t)
	one := makeProject(t, h, `{"name":"One","members":["dev"]}`)
	two := makeProject(t, h, `{"name":"Two","members":["ria"]}`)
	b1 := readBoard(t, h, one.ID)
	if w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", one.ID),
		fmt.Sprintf(`{"title":"Gate","columnId":%d,"assignee":"dev"}`, findColumn(t, b1, "Sign off").ID)); w.Code != http.StatusCreated {
		t.Fatalf("gate card: %d %s", w.Code, w.Body)
	}
	b2 := readBoard(t, h, two.ID)
	if w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", two.ID),
		fmt.Sprintf(`{"title":"Stall","columnId":%d,"assignee":"ria"}`, findColumn(t, b2, "Doing").ID)); w.Code != http.StatusCreated {
		t.Fatalf("stalled card: %d %s", w.Code, w.Body)
	}
	w := call(t, h, "GET", "/api/board/needs", "")
	if w.Code != http.StatusOK {
		t.Fatalf("needs: %d %s", w.Code, w.Body)
	}
	var needs struct {
		Total    int `json:"total"`
		Projects []struct {
			ID       int64  `json:"id"`
			Name     string `json:"name"`
			NeedsYou int    `json:"needsYou"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &needs); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if needs.Total != 2 || len(needs.Projects) != 2 {
		t.Fatalf("needs: %+v", needs)
	}
	got := map[int64]int{}
	for _, p := range needs.Projects {
		got[p.ID] = p.NeedsYou
	}
	if !reflect.DeepEqual(got, map[int64]int{one.ID: 1, two.ID: 1}) {
		t.Fatalf("per project: %+v", got)
	}
}

func TestDeletingProjectStopsItsRuns(t *testing.T) {
	_, db, h := boardRig(t)
	ctx := context.Background()
	p := makeProject(t, h, `{"name":"Research","members":["ria"]}`)
	b := readBoard(t, h, p.ID)
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Running","columnId":%d,"assignee":"ria"}`, findColumn(t, b, "Doing").ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create card: %d %s", w.Code, w.Body)
	}
	var made cardDetail
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	run, err := db.CreateCardRun(ctx, made.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	if w := call(t, h, "DELETE", fmt.Sprintf("/api/projects/%d", p.ID), ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete project: %d %s", w.Code, w.Body)
	}
	got, err := db.GetCardRun(ctx, run.ID)
	if err != nil || got.Status != "stopped" {
		t.Fatalf("card run after delete: %+v, %v", got, err)
	}
	if _, err := db.GetProject(ctx, p.ID); err == nil {
		t.Fatal("the project was not deleted")
	}
}

func TestRemovingMemberStopsTheirRun(t *testing.T) {
	_, db, h := boardRig(t)
	ctx := context.Background()
	p := makeProject(t, h, `{"name":"Research","members":["dev","ria"]}`)
	b := readBoard(t, h, p.ID)
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Ria's step","columnId":%d,"assignee":"ria"}`, findColumn(t, b, "Doing").ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create card: %d %s", w.Code, w.Body)
	}
	var made cardDetail
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	run, err := db.CreateCardRun(ctx, made.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	if w := call(t, h, "DELETE", fmt.Sprintf("/api/projects/%d/members/ria", p.ID), ""); w.Code != http.StatusOK {
		t.Fatalf("remove member: %d %s", w.Code, w.Body)
	}
	got, err := db.GetCardRun(ctx, run.ID)
	if err != nil || got.Status != "stopped" {
		t.Fatalf("card run after remove: %+v, %v", got, err)
	}
	card, err := db.GetCard(ctx, made.ID)
	if err != nil {
		t.Fatal(err)
	}
	if card.State != "stalled" || card.StallCode != "not_member" {
		t.Fatalf("card after removing its assignee: %+v", card)
	}
}

func TestRetryCardStartsItAgain(t *testing.T) {
	a, _, h := boardRig(t)
	p := makeProject(t, h, `{"name":"Research","members":["ria"]}`)
	b := readBoard(t, h, p.ID)
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Try again","columnId":%d,"assignee":"ria"}`, findColumn(t, b, "Doing").ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create card: %d %s", w.Code, w.Body)
	}
	var made cardDetail
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	if made.State != "stalled" {
		t.Fatalf("without a worker the card should stall: %+v", made)
	}
	a.Board.RunCard = func(ctx context.Context, card store.Card, _ store.CardRun, _ character.Character, _ string) error {
		return a.Board.FinishCard(ctx, card.ID, "ria", "it worked this time")
	}
	w = call(t, h, "POST", fmt.Sprintf("/api/cards/%d/retry", made.ID), "")
	if w.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := readCard(t, h, made.ID)
		if got.State == "idle" && got.ColumnID == findColumn(t, readBoard(t, h, p.ID), "Sign off").ID {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("retried card never finished: %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestReorderCannotMakeAnEdgeWorkable(t *testing.T) {
	_, _, h := boardRig(t)
	p := makeProject(t, h, `{"name":"Shop","members":["dev"]}`)
	b := readBoard(t, h, p.ID)
	done := findColumn(t, b, "Done")
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Finished","columnId":%d,"assignee":"dev"}`, done.ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	ids := make([]int64, 0, len(b.Columns))
	for _, c := range b.Columns {
		ids = append(ids, c.ID)
	}
	// Swap Done one place left; the first column stays the first, so the
	// store's guard is about the last column moving inward.
	ids[3], ids[2] = ids[2], ids[3]
	body, _ := json.Marshal(map[string]any{"ids": ids})
	if w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/columns/order", p.ID), string(body)); w.Code != http.StatusConflict {
		t.Fatalf("moving Done inward: %d %s", w.Code, w.Body)
	}
	if got := findColumn(t, readBoard(t, h, p.ID), "Done"); got.Position != len(b.Columns)-1 {
		t.Fatalf("Done moved anyway: %+v", got)
	}
}

func TestCardDetailReportsAnOpenWaitingTask(t *testing.T) {
	a, _, h := boardRig(t)
	mkdir(t, filepath.Join(a.Home, "shop"))
	p := makeProject(t, h, `{"name":"Shop","path":"~/shop","members":["dev"]}`)
	b := readBoard(t, h, p.ID)
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Waiting","columnId":%d,"assignee":"dev"}`, findColumn(t, b, "Doing").ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var made cardDetail
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	got := readCard(t, h, made.ID)
	if !got.LatestTaskOpen || got.LatestTaskRunning {
		t.Fatalf("open task flags: %+v", got)
	}
}
