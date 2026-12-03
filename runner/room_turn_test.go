package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"squad/llm"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

func roomRunner(t *testing.T, db *store.Store, fake *llm.Fake, profile func() string) *Runner {
	t.Helper()
	return New(Config{
		Store: db, Tools: tools.New(), DB: db,
		Models: map[string]llm.Model{
			string(llm.OpenCodeProvider): fake,
			string(llm.ClaudeProvider):   fake,
		},
		Memory:    func(string) string { return "<memory>one-to-one core facts</memory>" },
		Profile:   profile,
		Available: func() []string { return []string{"fake"} },
		Now:       func() time.Time { return testNow },
		Location:  testLoc,
	})
}

func seedRoomFacts(t *testing.T, db *store.Store, charID string) (a, b store.Fact) {
	t.Helper()
	ctx := context.Background()
	var err error
	a, err = db.AddFact(ctx, store.Fact{CharacterID: charID, Text: "behind on thesis", Category: "circumstance", Core: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err = db.AddFact(ctx, store.Fact{CharacterID: charID, Text: "supervisor annoyed", Category: "work", Core: true})
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func TestRoomTurnLoadsOnlySharedFacts(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	a, b := seedRoomFacts(t, db, "socrates")

	fake := llm.NewFake(
		llm.FakeStep{Text: fmt.Sprintf(`{"share":["f%d"]}`, a.ID)},
		llm.FakeStep{Text: "They mention a thesis."},
	)
	r := roomRunner(t, db, fake, func() string { return "<memory>profile only</memory>" })

	char := Character{ID: "socrates", Name: "Socrates", Provider: "opencode", Model: "fake",
		Persona: "You are Socrates.", Context: "memory", Discretion: 8, Tools: []string{"remember"}}
	_, err := r.Turn(ctx, TurnRequest{
		ConversationID: "room:abc:socrates", Character: char, Input: "what's up with the user?",
		Speaker: "ria", Names: map[string]string{"me": "the user", "ria": "Ria", "socrates": "Socrates"},
		Listeners: []string{"Ria"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests: %d (want a gate call, then the turn)", len(reqs))
	}
	system := reqs[1].System
	if !strings.Contains(system, "behind on thesis") {
		t.Fatalf("shared fact missing from the prompt:\n%s", system)
	}
	if strings.Contains(system, "supervisor annoyed") {
		t.Fatalf("kept fact leaked into the prompt:\n%s", system)
	}
	if !strings.Contains(system, "profile only") || strings.Contains(system, "one-to-one core facts") {
		t.Fatalf("room memory must be the profile only:\n%s", system)
	}
	if !strings.Contains(system, "<room>") || !strings.Contains(system, "hand the turn") || !strings.Contains(system, "Ria") {
		t.Fatalf("room note missing from the prompt:\n%s", system)
	}

	runs, err := db.Runs(ctx, "room:abc:socrates")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs: %+v, %v", runs, err)
	}
	var trace struct {
		Shared []string `json:"gate_shared_ids"`
		Kept   []string `json:"gate_kept_ids"`
	}
	if err := json.Unmarshal(runs[0].Context, &trace); err != nil {
		t.Fatalf("trace: %v (%s)", err, runs[0].Context)
	}
	if len(trace.Shared) != 1 || trace.Shared[0] != fmt.Sprintf("f%d", a.ID) {
		t.Fatalf("shared ids in trace: %+v", trace.Shared)
	}
	if len(trace.Kept) != 1 || trace.Kept[0] != fmt.Sprintf("f%d", b.ID) {
		t.Fatalf("kept ids in trace: %+v", trace.Kept)
	}
}

func TestRoomTurnGateFailsClosed(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	seedRoomFacts(t, db, "socrates")

	fake := llm.NewFake(
		llm.FakeStep{Text: "sure!"}, // prose, not JSON
		llm.FakeStep{Text: "They mention a thesis."},
	)
	r := roomRunner(t, db, fake, func() string { return "" })
	char := Character{ID: "socrates", Name: "Socrates", Provider: "opencode", Model: "fake",
		Persona: "You are Socrates.", Context: "memory", Discretion: 8}
	res, err := r.Turn(ctx, TurnRequest{
		ConversationID: "room:abc:socrates", Character: char, Input: "what's up with the user?",
		Speaker: "ria", Listeners: []string{"Ria"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusOK {
		t.Fatalf("status: %s", res.Status)
	}
	system := fake.Requests()[1].System
	if strings.Contains(system, "behind on thesis") || strings.Contains(system, "supervisor annoyed") {
		t.Fatalf("a failed gate shared something:\n%s", system)
	}
}

func TestRoomTurnHasNoRecall(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(llm.FakeStep{Text: "Who is asking?"})
	r := roomRunner(t, db, fake, func() string { return "" })
	char := Character{ID: "socrates", Name: "Socrates", Provider: "opencode", Model: "fake",
		Persona: "You are Socrates.", Context: "memory",
		Tools: []string{"remember", "recall", "get_overview", "get_summary", "query_activities", "list_tasks", "list_reminders"}}
	if _, err := r.Turn(ctx, TurnRequest{
		ConversationID: "room:abc:socrates", Character: char, Input: "hello",
		Speaker: "ria", Listeners: []string{"Ria"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	got := fake.Requests()[0].Tools
	if len(got) != 1 || got[0].Name != "remember" {
		t.Fatalf("room tools: %+v (want remember only)", got)
	}
}

func TestOneToOneTurnUnchanged(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	seedRoomFacts(t, db, "socrates")

	fake := llm.NewFake(llm.FakeStep{Text: "Who is asking?"})
	r := roomRunner(t, db, fake, func() string { return "<memory>profile only</memory>" })
	char := Character{ID: "socrates", Name: "Socrates", Provider: "opencode", Model: "fake",
		Persona: "You are Socrates.", Context: "memory", Tools: []string{"remember", "recall"}}
	if _, err := r.Turn(ctx, TurnRequest{ConversationID: "socrates-chat", Character: char, Input: "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(fake.Requests()) != 1 {
		t.Fatalf("a 1:1 turn made %d model calls (want 1)", len(fake.Requests()))
	}
	system := fake.Requests()[0].System
	if !strings.Contains(system, "one-to-one core facts") {
		t.Fatalf("1:1 memory changed:\n%s", system)
	}
	if len(fake.Requests()[0].Tools) != 2 {
		t.Fatalf("1:1 tools changed: %+v", fake.Requests()[0].Tools)
	}
	if strings.Contains(system, "<room>") {
		t.Fatalf("1:1 prompt got the room note:\n%s", system)
	}
}

func TestRoomTurnHasNoDailyRecords(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(llm.FakeStep{Text: "ok"})
	r := roomRunner(t, db, fake, func() string { return "" })
	r.dayContext = func(context.Context, string, time.Time, time.Time, Settings) (string, string) {
		return "\n<today>\nsecret plan\n</today>\n", ""
	}
	char := Character{ID: "assistant", Name: "Assistant", Provider: "opencode", Model: "fake",
		Persona: "You are the assistant.", Context: "memory", Daily: true, Tools: []string{"remember"}}
	if _, err := r.Turn(ctx, TurnRequest{
		ConversationID: "room:abc:assistant", Character: char, Input: "hello",
		Speaker: "ria", Listeners: []string{"Ria"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	system := fake.Requests()[0].System
	if strings.Contains(system, "<today>") || strings.Contains(system, "secret plan") {
		t.Fatalf("the assistant's day leaked into a room:\n%s", system)
	}
}

func TestRoomGateKeepsFactProvenance(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	f, err := db.AddFact(ctx, store.Fact{
		CharacterID: "socrates", Text: "is behind on the thesis", Category: "work",
		Core: true, About: "ria", ToldBy: "socrates",
	})
	if err != nil {
		t.Fatal(err)
	}
	fake := llm.NewFake(
		llm.FakeStep{Text: fmt.Sprintf(`{"share":["f%d"]}`, f.ID)},
		llm.FakeStep{Text: "They mention a thesis."},
	)
	r := roomRunner(t, db, fake, func() string { return "" })
	char := Character{ID: "socrates", Name: "Socrates", Provider: "opencode", Model: "fake",
		Persona: "You are Socrates.", Context: "memory", Tools: []string{"remember"}}
	if _, err := r.Turn(ctx, TurnRequest{
		ConversationID: "room:abc:socrates", Character: char, Input: "what's up with the user?",
		Speaker: "ria", Listeners: []string{"Ria"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests: %d", len(reqs))
	}
	for name, text := range map[string]string{
		"gate":   reqs[0].Messages[0].Content,
		"prompt": reqs[1].System,
	} {
		if !strings.Contains(text, "about ria") || !strings.Contains(text, "heard from socrates") {
			t.Fatalf("%s lost the fact's provenance:\n%s", name, text)
		}
	}
}

// A room turn never offers a Private tool: its results would bypass the
// share gate. The same tool is offered 1:1.
func TestRoomTurnHidesPrivateTools(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(llm.FakeStep{Text: "ok"}, llm.FakeStep{Text: "ok"})
	r := roomRunner(t, db, fake, func() string { return "" })
	noop := func(context.Context, tools.Env, string) (tools.Result, error) { return tools.Result{Text: "ok"}, nil }
	r.tools.Add(&tools.Tool{Name: "peek", Description: "reads records", Parameters: map[string]any{"type": "object"}, Run: noop, Private: true})
	char := Character{ID: "ria", Name: "Ria", Provider: "opencode", Model: "fake", Persona: "You are Ria.",
		Context: "memory", Tools: []string{"peek", "remember"}}

	offered := func(i int) []string {
		var names []string
		for _, spec := range fake.Requests()[i].Tools {
			names = append(names, spec.Name)
		}
		return names
	}
	if _, err := r.Turn(ctx, TurnRequest{ConversationID: "room:x:ria", Character: char, Input: "hi", Speaker: "me", Listeners: []string{"Socrates"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Turn(ctx, TurnRequest{ConversationID: "one-to-one", Character: char, Input: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := offered(0); slices.Contains(got, "peek") || !slices.Contains(got, "remember") {
		t.Fatalf("room offered %v", got)
	}
	if got := offered(1); !slices.Contains(got, "peek") {
		t.Fatalf("1:1 offered %v", got)
	}
}

// A project room works with one member; a social room still needs two.
func TestProjectRoomTurnWithOneMember(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(llm.FakeStep{Text: "Hello there."})
	r := roomRunner(t, db, fake, func() string { return "" })
	members := []Member{{ID: "dev", Name: "Dev", Character: Character{
		ID: "dev", Name: "Dev", Provider: "opencode", Model: "fake", Persona: "You are Dev.", Context: "memory",
	}}}

	project, err := db.CreateRoom(ctx, "shop", store.RoomProject, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RoomTurn(ctx, RoomRequest{Room: project, Members: members, Input: "hi"}, nil); err != nil {
		t.Fatalf("one-member project room: %v", err)
	}

	social, err := db.CreateRoom(ctx, "office", store.RoomSocial, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RoomTurn(ctx, RoomRequest{Room: social, Members: members, Input: "hi"}, nil); err == nil {
		t.Fatal("a one-member social room answered")
	}
}

// A coder in a project with a folder gets the project block and the project's
// id for start_task; a non-coder, and a coder without a project, get neither.
func TestCoderInProjectGetsTaskProject(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(
		llm.FakeStep{Exec: []llm.FakeExec{{Call: llm.ToolCall{Name: "record", Arguments: `{}`}}}, Text: "ok"},
		llm.FakeStep{Exec: []llm.FakeExec{{Call: llm.ToolCall{Name: "record", Arguments: `{}`}}}, Text: "ok"},
	)
	r := roomRunner(t, db, fake, func() string { return "" })
	var got []int64
	r.tools.Add(&tools.Tool{
		Name: "record", Parameters: map[string]any{"type": "object"},
		Run: func(_ context.Context, env tools.Env, _ string) (tools.Result, error) {
			got = append(got, env.TaskProject)
			return tools.Result{Text: "ok"}, nil
		},
	})
	block := "<project>\nProject \"shop\" has a folder at /tmp/shop.\n</project>"
	members := []Member{
		{ID: "dev", Name: "Dev", Project: block, Character: Character{
			ID: "dev", Name: "Dev", Provider: "opencode", Model: "fake", Persona: "You are Dev.",
			Context: "memory", Coding: true, Tools: []string{"record"},
		}},
		{ID: "sam", Name: "Sam", Character: Character{
			ID: "sam", Name: "Sam", Provider: "opencode", Model: "fake", Persona: "You are Sam.",
			Context: "memory", Tools: []string{"record"},
		}},
	}
	room, err := db.CreateRoom(ctx, "shop", store.RoomProject, []string{"dev", "sam"})
	if err != nil {
		t.Fatal(err)
	}

	if err := r.RoomTurn(ctx, RoomRequest{Room: room, Members: members, Input: "@Dev hi", TaskProject: 7}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.RoomTurn(ctx, RoomRequest{Room: room, Members: members, Input: "@Sam hi", TaskProject: 7}, nil); err != nil {
		t.Fatal(err)
	}
	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests: %d", len(reqs))
	}
	if !strings.Contains(reqs[0].System, block) {
		t.Fatalf("dev's prompt lacks the project block:\n%s", reqs[0].System)
	}
	if strings.Contains(reqs[1].System, "<project>") {
		t.Fatalf("sam's prompt got a project block:\n%s", reqs[1].System)
	}
	if len(got) != 2 || got[0] != 7 || got[1] != 0 {
		t.Fatalf("tools saw TaskProject %v, want [7 0]", got)
	}
}

// start_task is offered only in a project room, and finish_task only in a
// task's own thread (never in a room turn).
func TestStartTaskOnlyOfferedInProject(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(llm.FakeStep{Text: "chat"}, llm.FakeStep{Text: "room"})
	r := roomRunner(t, db, fake, func() string { return "" })
	noop := func(context.Context, tools.Env, string) (tools.Result, error) { return tools.Result{Text: "ok"}, nil }
	for _, name := range []string{"start_task", "finish_task"} {
		r.tools.Add(&tools.Tool{Name: name, Parameters: map[string]any{"type": "object"}, Run: noop})
	}
	char := Character{ID: "dev", Name: "Dev", Provider: "opencode", Model: "fake",
		Persona: "You are Dev.", Context: "memory", Coding: true, Tools: []string{"start_task", "finish_task"}}

	if _, err := r.Turn(ctx, TurnRequest{ConversationID: "dm", Character: char, Input: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	room, err := db.CreateRoom(ctx, "shop", store.RoomProject, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	members := []Member{{ID: "dev", Name: "Dev", Project: "<project>shop</project>", Character: char}}
	if err := r.RoomTurn(ctx, RoomRequest{Room: room, Members: members, Input: "hi", TaskProject: 7}, nil); err != nil {
		t.Fatal(err)
	}

	names := func(i int) []string {
		var out []string
		for _, spec := range fake.Requests()[i].Tools {
			out = append(out, spec.Name)
		}
		return out
	}
	dm := names(0)
	if slices.Contains(dm, "start_task") || !slices.Contains(dm, "finish_task") {
		t.Fatalf("1:1 offered %v (want finish_task, no start_task)", dm)
	}
	projectRoom := names(1)
	if !slices.Contains(projectRoom, "start_task") || slices.Contains(projectRoom, "finish_task") {
		t.Fatalf("project room offered %v (want start_task, no finish_task)", projectRoom)
	}
}
