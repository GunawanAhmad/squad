package runner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"squad/llm"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

func addFakeTools(r *Runner) {
	noop := func(context.Context, tools.Env, string) (tools.Result, error) { return tools.Result{Text: "ok"}, nil }
	for _, name := range []string{"start_task", "finish_task"} {
		r.tools.Add(&tools.Tool{Name: name, Parameters: map[string]any{"type": "object"}, Run: noop})
	}
}

func offered(reqs []llm.Request, i int) []string {
	if i >= len(reqs) {
		return nil
	}
	var out []string
	for _, spec := range reqs[i].Tools {
		out = append(out, spec.Name)
	}
	return out
}

func TestProjectRoomOffersCreateCardOnly(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(llm.FakeStep{Text: "hello"}, llm.FakeStep{Text: "dm"})
	r := roomRunner(t, db, fake, func() string { return "" })
	addFakeTools(r)
	char := Character{ID: "dev", Name: "Dev", Provider: "opencode", Model: "fake",
		Persona: "You are Dev.", Context: "memory", Coding: true,
		Tools: []string{"start_task", "finish_task", "remember"}}
	room, err := db.CreateRoom(ctx, "shop", store.RoomProject, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RoomTurn(ctx, RoomRequest{
		Room: room, Members: []Member{{ID: "dev", Name: "Dev", Character: char}},
		Input: "hi", BoardProject: 7, Board: "<board>Doing</board>",
	}, nil); err != nil {
		t.Fatal(err)
	}
	names := offered(fake.Requests(), 0)
	if !slices.Contains(names, "create_card") || slices.Contains(names, "start_task") || slices.Contains(names, "finish_task") {
		t.Fatalf("project room offered %v", names)
	}
	if !strings.Contains(fake.Requests()[0].System, "<board>") {
		t.Fatalf("project room lacks the board:\n%s", fake.Requests()[0].System)
	}

	if _, err := r.Turn(ctx, TurnRequest{ConversationID: "dm", Character: char, Input: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	dm := offered(fake.Requests(), 1)
	if slices.Contains(dm, "create_card") || slices.Contains(dm, "start_task") || slices.Contains(dm, "send_back") {
		t.Fatalf("1:1 offered card work: %v", dm)
	}
}

func TestCardTurnToolOfferAndPrompt(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(
		llm.FakeStep{Text: "task"},              // task turn
		llm.FakeStep{Text: "not json"},          // card gate (fails closed)
		llm.FakeStep{Text: "the card's answer"}, // card turn
	)
	r := roomRunner(t, db, fake, func() string { return "" })
	addFakeTools(r)
	char := Character{ID: "dev", Name: "Dev", Provider: "opencode", Model: "fake",
		Persona: "You are Dev.", Context: "memory", Coding: true,
		Tools: []string{"start_task", "finish_task", "remember"}}

	if _, err := r.Turn(ctx, TurnRequest{
		ConversationID: "task:1", Character: char, Input: "work",
		Kind: "task", CardID: 5, BoardProject: 7, Board: "<board>Doing</board>",
	}, nil); err != nil {
		t.Fatal(err)
	}
	task := offered(fake.Requests(), 0)
	if !slices.Contains(task, "create_card") || !slices.Contains(task, "send_back") || slices.Contains(task, "finish_card") {
		t.Fatalf("task offered %v (want create_card, send_back; no finish_card)", task)
	}
	if slices.Contains(task, "start_task") {
		t.Fatalf("a card task offered start_task: %v", task)
	}

	// A card run is shared like a room for memory, but it is not a room.
	if _, err := r.Turn(ctx, TurnRequest{
		ConversationID: "card_run:1", Character: char, Input: "work",
		Kind: "card", CardID: 5, BoardProject: 7, Board: "<board>Doing</board>",
		Speaker: "me", Names: map[string]string{"me": "the user", "ria": "Ria"}, Listeners: []string{"Ria"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("requests: %d (want task, gate, card)", len(reqs))
	}
	card := offered(reqs, 2)
	if !slices.Contains(card, "create_card") || !slices.Contains(card, "send_back") || !slices.Contains(card, "finish_card") {
		t.Fatalf("card offered %v", card)
	}
	system := reqs[2].System
	if !strings.Contains(system, "<board>") || strings.Contains(system, "<room>") {
		t.Fatalf("card prompt board/room note:\n%s", system)
	}
}
