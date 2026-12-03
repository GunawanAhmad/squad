package runner

import (
	"context"
	"slices"
	"testing"

	"squad/llm"
	"squad/store/storetest"
)

func TestCardRunOffersWebAndFolderTools(t *testing.T) {
	db := storetest.New(t)
	fake := llm.NewFake(llm.FakeStep{Text: "ok"}, llm.FakeStep{Text: "ok"}, llm.FakeStep{Text: "ok"})
	r := roomRunner(t, db, fake, func() string { return "" })
	char := Character{ID: "ria", Name: "Ria", Provider: "opencode", Model: "fake",
		Persona: "You are Ria.", Context: "memory", Tools: []string{"remember"}}

	if _, err := r.Turn(context.Background(), TurnRequest{
		ConversationID: "card_run:1", Character: char, Input: "work", Kind: "card",
		CardID: 1, BoardProject: 1, Folder: t.TempDir(),
	}, nil); err != nil {
		t.Fatal(err)
	}
	names := offered(fake.Requests(), 0)
	for _, want := range []string{"web_search", "fetch_url", "list_files", "read_file", "finish_card", "send_back", "create_card"} {
		if !slices.Contains(names, want) {
			t.Fatalf("card run lacks %s: %v", want, names)
		}
	}
	for _, unwanted := range []string{"finish_task", "start_task"} {
		if slices.Contains(names, unwanted) {
			t.Fatalf("card run offered %s: %v", unwanted, names)
		}
	}

	if _, err := r.Turn(context.Background(), TurnRequest{
		ConversationID: "card_run:2", Character: char, Input: "work", Kind: "card",
		CardID: 1, BoardProject: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}
	noFolder := offered(fake.Requests(), 1)
	if !slices.Contains(noFolder, "web_search") || slices.Contains(noFolder, "list_files") || slices.Contains(noFolder, "read_file") {
		t.Fatalf("folderless card run offered %v", noFolder)
	}

	if _, err := r.Turn(context.Background(), TurnRequest{
		ConversationID: "dm-folder", Character: char, Input: "hi", Folder: t.TempDir(),
	}, nil); err != nil {
		t.Fatal(err)
	}
	direct := offered(fake.Requests(), 2)
	if slices.Contains(direct, "list_files") || slices.Contains(direct, "read_file") || slices.Contains(direct, "web_search") {
		t.Fatalf("a 1:1 got card tools: %v", direct)
	}
}
