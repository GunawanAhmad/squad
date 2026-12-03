package tools_test

import (
	"context"
	"strings"
	"testing"

	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

func boardToolEnv(db *store.Store, projectID int64, characterID string) tools.Env {
	return tools.Env{
		CharacterID: characterID, DB: db, BoardProject: projectID,
		Allowed: []string{"create_card", "finish_card", "send_back"},
		People:  map[string]string{"dev": "Dev", "ria": "Ria", "me": "the user"},
	}
}

func boardProject(t *testing.T, db *store.Store, path string, members ...string) store.Project {
	t.Helper()
	p, err := db.CreateProject(context.Background(), store.Project{Name: "Shop", Path: path}, members)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func boardColumn(t *testing.T, db *store.Store, projectID int64, name string) store.BoardColumn {
	t.Helper()
	cols, err := db.BoardColumns(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no column %q", name)
	return store.BoardColumn{}
}

func boardCard(t *testing.T, db *store.Store, p store.Project, column, assignee string) store.Card {
	t.Helper()
	card, err := db.CreateCard(context.Background(), store.Card{
		ProjectID: p.ID, ColumnID: boardColumn(t, db, p.ID, column).ID,
		Title: "A card", Assignee: assignee, CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	return card
}

func TestCreateCardFromProjectChat(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "", "dev", "ria")
	env := boardToolEnv(db, p.ID, "ria")

	res := runTool(t, env, "create_card", `{"title":"Fix the login bug","description":"Users cannot sign in.","assignee":"Dev"}`)
	if !strings.Contains(res.Text, "Card #") || !strings.Contains(res.Text, "Doing") || !strings.Contains(res.Text, "Dev") {
		t.Fatalf("create_card: %q", res.Text)
	}
	cards, err := db.ProjectCards(ctx, p.ID)
	if err != nil || len(cards) != 1 {
		t.Fatalf("cards: %+v, %v", cards, err)
	}
	if cards[0].ColumnID != boardColumn(t, db, p.ID, "Doing").ID || cards[0].Assignee != "dev" ||
		cards[0].Title != "Fix the login bug" || cards[0].CreatedBy != "ria" || cards[0].State != "idle" {
		t.Fatalf("card: %+v", cards[0])
	}
}

func TestCreateCardRefusedOutsideProject(t *testing.T) {
	db := storetest.New(t)
	env := boardToolEnv(db, 0, "ria")
	res := runTool(t, env, "create_card", `{"title":"Orphan","assignee":"Dev"}`)
	if !strings.Contains(res.Text, "project") {
		t.Fatalf("outside a project: %q", res.Text)
	}
}

func TestCreateCardFollowUpGoesFirst(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "", "dev", "ria")
	card := boardCard(t, db, p, "Doing", "dev")
	env := boardToolEnv(db, p.ID, "dev")
	env.CardID = card.ID

	res := runTool(t, env, "create_card", `{"title":"A follow-up","description":"Spotted nearby.","assignee":"Ria","column":"Doing"}`)
	if !strings.Contains(res.Text, "To do") {
		t.Fatalf("follow-up: %q", res.Text)
	}
	cards, err := db.ProjectCards(ctx, p.ID)
	if err != nil || len(cards) != 2 {
		t.Fatalf("cards: %+v, %v", cards, err)
	}
	var follow *store.Card
	for i := range cards {
		if cards[i].ID != card.ID {
			follow = &cards[i]
		}
	}
	if follow == nil || follow.ColumnID != boardColumn(t, db, p.ID, "To do").ID || follow.Assignee != "ria" {
		t.Fatalf("follow-up card: %+v", follow)
	}
}

func TestCreateCardRejectsNonMember(t *testing.T) {
	db := storetest.New(t)
	p := boardProject(t, db, "", "dev", "ria")
	env := boardToolEnv(db, p.ID, "ria")
	res := runTool(t, env, "create_card", `{"title":"Nope","assignee":"Sam"}`)
	if !strings.Contains(res.Text, "isn't in this project") {
		t.Fatalf("non-member: %q", res.Text)
	}
	if cards, _ := db.ProjectCards(context.Background(), p.ID); len(cards) != 0 {
		t.Fatalf("a card was created: %+v", cards)
	}
}

func TestCreateCardAppliesDefaultOwner(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, "", "dev", "ria")
	doing := boardColumn(t, db, p.ID, "Doing")
	if _, err := db.UpdateBoardColumn(ctx, doing.ID, nil, ptr("ria"), nil); err != nil {
		t.Fatal(err)
	}
	env := boardToolEnv(db, p.ID, "dev")
	runTool(t, env, "create_card", `{"title":"Owned column","assignee":"Dev","column":"Doing"}`)
	cards, _ := db.ProjectCards(ctx, p.ID)
	if len(cards) != 1 || cards[0].Assignee != "ria" {
		t.Fatalf("default owner: %+v", cards)
	}
}

func TestSendBackMovesAndEndsTask(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, t.TempDir(), "dev")
	card := boardCard(t, db, p, "Doing", "dev")
	if _, ok, err := db.ClaimCard(ctx, card.ID, []string{"idle"}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	task, err := db.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: card.Title, Cwd: p.Path, CardID: card.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	env := boardToolEnv(db, p.ID, "dev")
	env.CardID = card.ID
	env.ConversationID = task.ConversationID

	res := runTool(t, env, "send_back", `{"note":"add tests first"}`)
	if !strings.Contains(res.Text, "To do") {
		t.Fatalf("send_back: %q", res.Text)
	}
	got, err := db.GetCard(ctx, card.ID)
	if err != nil || got.ColumnID != boardColumn(t, db, p.ID, "To do").ID {
		t.Fatalf("card: %+v, %v", got, err)
	}
	ended, err := db.GetCodeTask(ctx, task.ID)
	if err != nil || ended.Status != "closed" || ended.Summary != "Sent back: add tests first" {
		t.Fatalf("task: %+v, %v", ended, err)
	}
	results, _ := db.CardResults(ctx, card.ID)
	if len(results) != 1 || results[0].Kind != "send_back" || results[0].Text != "add tests first" {
		t.Fatalf("results: %+v", results)
	}
}

func TestFinishCardMoves(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	p := boardProject(t, db, t.TempDir(), "dev")
	card := boardCard(t, db, p, "Doing", "dev")
	if _, ok, err := db.ClaimCard(ctx, card.ID, []string{"idle"}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	env := boardToolEnv(db, p.ID, "dev")
	env.CardID = card.ID

	res := runTool(t, env, "finish_card", `{"result":"Finished the research."}`)
	if !strings.Contains(res.Text, "Sign off") {
		t.Fatalf("finish_card: %q", res.Text)
	}
	got, _ := db.GetCard(ctx, card.ID)
	if got.ColumnID != boardColumn(t, db, p.ID, "Sign off").ID || got.State != "idle" {
		t.Fatalf("card: %+v", got)
	}
	results, _ := db.CardResults(ctx, card.ID)
	if len(results) != 1 || results[0].Text != "Finished the research." || results[0].Author != "dev" {
		t.Fatalf("results: %+v", results)
	}
}

func TestFinishCardRefusesWithoutACard(t *testing.T) {
	db := storetest.New(t)
	p := boardProject(t, db, "", "dev")
	env := boardToolEnv(db, p.ID, "dev")
	res := runTool(t, env, "finish_card", `{"result":"nothing"}`)
	if !strings.Contains(res.Text, "no card") {
		t.Fatalf("no card: %q", res.Text)
	}
}

func ptr[T any](v T) *T { return &v }
