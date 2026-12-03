package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"squad/store"
	"squad/store/storetest"
)

func workerCard(t *testing.T, db *store.Store, assignee string) (store.Project, store.Card) {
	t.Helper()
	p := boardProject(t, db, "Research", "", "ria", "dev")
	card := cardIn(t, db, p, "Doing", assignee, "Find the docs")
	return p, card
}

func TestCreateCardRunGetsAThread(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	_, card := workerCard(t, db, "ria")

	run, err := db.CreateCardRun(ctx, card.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("card_run:%d", run.ID)
	if run.ConversationID != want || run.Status != "running" || run.CardID != card.ID || run.CharacterID != "ria" {
		t.Fatalf("run: %+v", run)
	}
	conv, err := db.GetConversation(ctx, want)
	if err != nil || conv.CharacterID != "ria" {
		t.Fatalf("thread: %+v, %v", conv, err)
	}
	got, err := db.OpenCardRun(ctx, card.ID)
	if err != nil || got.ID != run.ID {
		t.Fatalf("open: %+v, %v", got, err)
	}
	runs, err := db.CardRuns(ctx, card.ID)
	if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatalf("runs: %+v, %v", runs, err)
	}
	byConv, err := db.CardRunByConversation(ctx, want)
	if err != nil || byConv.ID != run.ID {
		t.Fatalf("by conversation: %+v, %v", byConv, err)
	}
	if _, err := db.CreateCardRun(ctx, card.ID, "ria"); !errors.Is(err, store.ErrBusy) {
		t.Fatalf("second running run: %v (want ErrBusy)", err)
	}
}

func TestCardRunIsNotAOneToOne(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	_, card := workerCard(t, db, "ria")
	run, err := db.CreateCardRun(ctx, card.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	list, err := db.ListConversations(ctx, "ria", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.ID == run.ConversationID {
			t.Fatalf("the card run is listed as a 1:1 chat: %+v", list)
		}
	}
}

func TestEndCardRunIsIdempotent(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	_, card := workerCard(t, db, "ria")
	run, err := db.CreateCardRun(ctx, card.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	done, err := db.EndCardRun(ctx, run.ID, "done", "found the docs")
	if err != nil || done.Status != "done" || done.Summary != "found the docs" || done.EndedAt == nil {
		t.Fatalf("end: %+v, %v", done, err)
	}
	if _, err := db.EndCardRun(ctx, run.ID, "failed", "again"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second end: %v (want ErrNotFound)", err)
	}
	if _, err := db.OpenCardRun(ctx, card.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("open after end: %v", err)
	}
}

func TestCardRunEventsCarryRunID(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	_, card := workerCard(t, db, "ria")
	run, err := db.CreateCardRun(ctx, card.ID, "ria")
	if err != nil {
		t.Fatal(err)
	}
	event, err := db.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_started", Actor: "ria", CharacterID: "ria", RunID: &run.ID, Note: "go",
	})
	if err != nil {
		t.Fatal(err)
	}
	if event.RunID == nil || *event.RunID != run.ID {
		t.Fatalf("stored event: %+v", event)
	}
	events, err := db.CardEvents(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range events {
		if e.Kind == "run_started" && e.RunID != nil && *e.RunID == run.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("run_started lost its run id: %+v", events)
	}
	latest, err := db.LatestCardEventForRun(ctx, run.ID, "run_started")
	if err != nil || latest.ID != event.ID {
		t.Fatalf("latest for run: %+v, %v", latest, err)
	}
}
