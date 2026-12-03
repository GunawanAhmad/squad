package projects_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"squad/store"
)

func TestCardDetailHasRuns(t *testing.T) {
	_, db, h := boardRig(t)
	p := makeProject(t, h, `{"name":"Research","members":["ria"]}`)
	b := readBoard(t, h, p.ID)
	w := call(t, h, "POST", fmt.Sprintf("/api/projects/%d/cards", p.ID),
		fmt.Sprintf(`{"title":"Find the docs","columnId":%d,"assignee":"ria"}`, findColumn(t, b, "Doing").ID))
	if w.Code != http.StatusCreated {
		t.Fatalf("card: %d %s", w.Code, w.Body)
	}
	var made cardDetail
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	ctx := context.Background()
	run, err := db.CreateCardRun(ctx, made.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.EndCardRun(ctx, run.ID, "done", "found them"); err != nil {
		t.Fatal(err)
	}

	got := readCard(t, h, made.ID)
	var detail struct {
		boardCard
		Runs []struct {
			ID             int64  `json:"id"`
			Status         string `json:"status"`
			CharacterName  string `json:"characterName"`
			ConversationID string `json:"conversationId"`
			Summary        string `json:"summary"`
		} `json:"runs"`
		LatestRun *struct {
			ID int64 `json:"id"`
		} `json:"latestRun"`
	}
	w = call(t, h, "GET", fmt.Sprintf("/api/cards/%d", made.ID), "")
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if len(detail.Runs) != 1 || detail.Runs[0].ID != run.ID || detail.Runs[0].Status != "done" ||
		detail.Runs[0].CharacterName != "Ria" || detail.Runs[0].ConversationID != run.ConversationID ||
		detail.Runs[0].Summary != "found them" {
		t.Fatalf("runs: %+v", detail.Runs)
	}
	if detail.LatestRun == nil || detail.LatestRun.ID != run.ID {
		t.Fatalf("latest run: %+v", detail.LatestRun)
	}
	_ = got

	w = call(t, h, "GET", fmt.Sprintf("/api/card-runs/%d", run.ID), "")
	if w.Code != http.StatusOK {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	var out struct {
		Run  map[string]any `json:"run"`
		Card cardDetail     `json:"card"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if out.Run["conversationId"] != run.ConversationID || out.Run["status"] != "done" || out.Card.Title != "Find the docs" {
		t.Fatalf("run route: %+v", out)
	}
	if w := call(t, h, "GET", "/api/card-runs/9999", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown run: %d %s", w.Code, w.Body)
	}
}

func TestCardRunRouteShape(t *testing.T) {
	_, db, h := boardRig(t)
	p := makeProject(t, h, `{"name":"Research","members":["ria"]}`)
	cols, _ := db.BoardColumns(context.Background(), p.ID)
	card, err := db.CreateCard(context.Background(), store.Card{
		ProjectID: p.ID, ColumnID: cols[1].ID, Title: "Find", Assignee: "ria", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := db.CreateCardRun(context.Background(), card.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	w := call(t, h, "GET", fmt.Sprintf("/api/card-runs/%d", run.ID), "")
	var out struct {
		Run map[string]any `json:"run"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	for _, key := range []string{"id", "cardId", "characterId", "characterName", "conversationId", "status", "createdAt"} {
		if _, ok := out.Run[key]; !ok {
			t.Fatalf("run JSON lacks %s: %+v", key, out.Run)
		}
	}
}
