package runner

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"squad/llm"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

func TestMentions(t *testing.T) {
	m := []Member{{ID: "socrates", Name: "Socrates"}, {ID: "ria", Name: "Ria"}, {ID: "assistant", Name: "Assistant"}, {ID: "mo", Name: "Marguerite Okafor"}, {ID: "rianna", Name: "Rianna"}}
	cases := []struct {
		name, text, current string
		want                []string
	}{
		{"by name", "@Ria find this", "", []string{"ria"}},
		{"by id, case-insensitive", "@SOCRATES?", "", []string{"socrates"}},
		{"non-member", "@bob hi", "", nil},
		{"none", "hello", "", nil},
		{"self mention skipped", "@Ria I'll do it", "ria", nil},
		{"all others, in order", "@Ria and @Socrates", "ria", []string{"socrates"}},
		{"several, in order", "@socrates, can you say hi to @ria", "", []string{"socrates", "ria"}},
		{"deduped", "@Ria @Assistant @ria", "", []string{"ria", "assistant"}},
		{"email is not a mention", "mail ria@x.com", "", nil},
		{"name with a space", "hie @Marguerite Okafor", "", []string{"mo"}},
		{"first name only is not a mention", "@Marguerite hi", "", nil},
		{"longest match wins", "@Rianna and @Ria", "", []string{"rianna", "ria"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Mentions(tc.text, m, tc.current); !slices.Equal(got, tc.want) {
				t.Fatalf("Mentions(%q, current %q) = %q, want %q", tc.text, tc.current, got, tc.want)
			}
		})
	}
}

// Everyone the user mentions gets a turn, even when the first speaker's reply
// doesn't @mention the next one.
func TestRoomTurnEveryUserMentionSpeaks(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(
		llm.FakeStep{Text: "Hi Ria!"},
		llm.FakeStep{Text: "Hi Socrates!"},
	)
	runner, room, members := roomFixture(t, db, fake, "socrates", "ria")

	var spoke []string
	err := runner.RoomTurn(ctx, RoomRequest{Room: room, Members: members, Input: "@socrates, can you say hi to @ria"}, func(e Event) {
		if e.Type == "speaker" {
			spoke = append(spoke, e.Name)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(spoke, []string{"socrates", "ria"}) {
		t.Fatalf("speaker events: %v", spoke)
	}
	// Ria answers what Socrates said, and her copy holds the user's message once.
	last := fake.Requests()[1].Messages
	if got := last[len(last)-1].Content; got != "[Socrates]: Hi Ria!" {
		t.Fatalf("ria's input = %q", got)
	}
	ria, err := db.Messages(ctx, room.ConversationID("ria"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	userRows := 0
	for _, m := range ria {
		if m.Speaker == "me" {
			userRows++
		}
	}
	if userRows != 1 {
		t.Fatalf("ria's copy has the user's message %d times: %+v", userRows, ria)
	}
}

func roomFixture(t *testing.T, db *store.Store, fake *llm.Fake, members ...string) (*Runner, store.Room, []Member) {
	t.Helper()
	r, err := db.CreateRoom(context.Background(), "office", store.RoomSocial, members)
	if err != nil {
		t.Fatal(err)
	}
	runner := New(Config{
		Store: db, Tools: tools.New(), DB: db,
		Models: map[string]llm.Model{
			string(llm.OpenCodeProvider): fake,
			string(llm.ClaudeProvider):   fake,
		},
		Profile:   func() string { return "" },
		Available: func() []string { return []string{"fake"} },
		Now:       func() time.Time { return testNow },
		Location:  testLoc,
	})
	out := make([]Member, 0, len(members))
	for _, id := range members {
		out = append(out, Member{
			ID: id, Name: strings.ToUpper(id[:1]) + id[1:],
			Character: Character{ID: id, Name: strings.ToUpper(id[:1]) + id[1:], Provider: "opencode", Model: "fake",
				Persona: "You are " + id + ".", Context: "memory", Discretion: 5},
		})
	}
	return runner, r, out
}

func TestRoomTurnChainAndFanOut(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	fake := llm.NewFake(
		llm.FakeStep{Text: "@Socrates what do you think?"},
		llm.FakeStep{Text: "Ask them."},
	)
	runner, room, members := roomFixture(t, db, fake, "socrates", "ria")

	var spoke []string
	err := runner.RoomTurn(ctx, RoomRequest{Room: room, Members: members, Input: "@Ria hi"}, func(e Event) {
		if e.Type == "speaker" {
			spoke = append(spoke, e.Name)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(spoke) != 2 || spoke[0] != "ria" || spoke[1] != "socrates" {
		t.Fatalf("speaker events: %v", spoke)
	}

	me, err := db.Messages(ctx, room.ConversationID("me"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ role, speaker, text string }{
		{"user", "me", "@Ria hi"},
		{"assistant", "ria", "@Socrates what do you think?"},
		{"assistant", "socrates", "Ask them."},
	}
	if len(me) != len(want) {
		t.Fatalf("me transcript: %+v", me)
	}
	for i, w := range want {
		if me[i].Role != w.role || me[i].Speaker != w.speaker || me[i].Content != w.text {
			t.Fatalf("me[%d] = %+v, want %+v", i, me[i], w)
		}
	}

	soc, err := db.Messages(ctx, room.ConversationID("socrates"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var sawUser, sawOwn bool
	for _, m := range soc {
		if m.Role == "user" && m.Speaker == "me" && m.Content == "@Ria hi" {
			sawUser = true
		}
		if m.Role == "assistant" && m.Content == "Ask them." {
			sawOwn = true
		}
		if m.Speaker == "ria" && m.Role == "assistant" {
			t.Fatalf("socrates's copy has ria's assistant row: %+v", m)
		}
	}
	if !sawUser || !sawOwn {
		t.Fatalf("socrates's copy: %+v", soc)
	}

	ria, err := db.Messages(ctx, room.ConversationID("ria"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ria {
		if m.Speaker == "socrates" && m.Role == "assistant" {
			t.Fatalf("ria's copy has socrates's assistant row: %+v", m)
		}
	}
}

func TestRoomTurnCapsAtFour(t *testing.T) {
	db := storetest.New(t)
	fake := llm.NewFake(
		llm.FakeStep{Text: "@Socrates keep going"},
		llm.FakeStep{Text: "@Ria keep going"},
		llm.FakeStep{Text: "@Socrates keep going"},
		llm.FakeStep{Text: "@Ria keep going"},
		llm.FakeStep{Text: "this fifth turn must never run"},
	)
	runner, room, members := roomFixture(t, db, fake, "socrates", "ria")
	if err := runner.RoomTurn(context.Background(), RoomRequest{Room: room, Members: members, Input: "@Ria go"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := len(fake.Requests()); got != maxRoomTurns {
		t.Fatalf("turn runs: %d, want %d", got, maxRoomTurns)
	}
	// The fourth reply mentions Ria, but the cap stops anyone from running her
	// turn. Her copy must still receive the words said in the room.
	ria, err := db.Messages(context.Background(), room.ConversationID("ria"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range ria {
		if m.Role == "user" && m.Speaker == "socrates" && m.Content == "@Ria keep going" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the capped reply never reached ria's copy: %+v", ria)
	}
}

func TestRoomTurnDefaultsToLastSpeaker(t *testing.T) {
	db := storetest.New(t)
	fake := llm.NewFake(
		llm.FakeStep{Text: "Hello."}, // ria, first
		llm.FakeStep{Text: "Again."}, // ria, because she spoke last
	)
	runner, room, members := roomFixture(t, db, fake, "socrates", "ria")
	ctx := context.Background()
	if err := runner.RoomTurn(ctx, RoomRequest{Room: room, Members: members, Input: "@Ria hi"}, nil); err != nil {
		t.Fatal(err)
	}

	var spoke []string
	if err := runner.RoomTurn(ctx, RoomRequest{Room: room, Members: members, Input: "anyone there?"}, func(e Event) {
		if e.Type == "speaker" {
			spoke = append(spoke, e.Name)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if len(spoke) != 1 || spoke[0] != "ria" {
		t.Fatalf("second message answered by %v, want ria", spoke)
	}
}

func TestRoomTurnLastSpeakerBeyondTheWindow(t *testing.T) {
	db := storetest.New(t)
	fake := llm.NewFake(llm.FakeStep{Text: "Hello again."})
	runner, room, members := roomFixture(t, db, fake, "socrates", "ria")
	ctx := context.Background()
	meID := room.ConversationID("me")

	add := func(role, speaker, content string) {
		t.Helper()
		if _, err := db.AddMessage(ctx, store.Message{ConversationID: meID, Role: role, Content: content, Speaker: speaker}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 60; i++ {
		add("user", "me", "filler")
	}
	add("assistant", "socrates", "I spoke last.")
	for i := 0; i < 60; i++ {
		add("user", "me", "filler")
	}

	var spoke []string
	if err := runner.RoomTurn(ctx, RoomRequest{Room: room, Members: members, Input: "anyone there?"}, func(e Event) {
		if e.Type == "speaker" {
			spoke = append(spoke, e.Name)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if len(spoke) != 1 || spoke[0] != "socrates" {
		t.Fatalf("answered by %v, want socrates (the last speaker, 61 messages back)", spoke)
	}
}

func TestRoomRememberCanBeAboutAnotherMember(t *testing.T) {
	db := storetest.New(t)
	fake := llm.NewFake(
		llm.FakeStep{ToolCalls: []llm.ToolCall{{ID: "r1", Name: "remember",
			Arguments: `{"text":"ria hates mornings","category":"preference","about":"ria"}`}}},
		llm.FakeStep{Text: "Noted."},
	)
	runner, room, members := roomFixture(t, db, fake, "socrates", "ria")
	for i := range members {
		members[i].Character.Tools = []string{"remember"}
	}
	if err := runner.RoomTurn(context.Background(), RoomRequest{
		Room: room, Members: members, Input: "@Socrates note that Ria hates mornings",
	}, nil); err != nil {
		t.Fatal(err)
	}
	facts, err := db.Facts(context.Background(), "socrates", store.FactFilter{Status: []string{"active"}})
	if err != nil || len(facts) != 1 {
		t.Fatalf("facts: %+v, %v", facts, err)
	}
	if facts[0].About != "ria" || facts[0].ToldBy != "" {
		t.Fatalf("a room fact about ria: %+v", facts[0])
	}
}

// A task's outcome is posted into the room like a reply: the speaker's copy
// and the user's transcript store it as assistant, every other member hears it
// as a user message from the speaker.
func TestPostToRoomReachesEveryCurrentMember(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	r, err := db.CreateRoom(ctx, "shop", store.RoomProject, []string{"dev", "sam"})
	if err != nil {
		t.Fatal(err)
	}
	runner := New(Config{Store: db, Tools: tools.New(), DB: db})
	if err := runner.PostToRoom(ctx, r, "dev", "Started task #3: fix login"); err != nil {
		t.Fatal(err)
	}

	check := func(conversationID, wantRole, wantSpeaker string) {
		t.Helper()
		msgs, err := db.Messages(ctx, conversationID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("%s has %d messages: %+v", conversationID, len(msgs), msgs)
		}
		m := msgs[0]
		if m.Role != wantRole || m.Speaker != wantSpeaker || m.Content != "Started task #3: fix login" {
			t.Fatalf("%s stored %+v (want %s from %s)", conversationID, m, wantRole, wantSpeaker)
		}
	}
	check(r.ConversationID("me"), "assistant", "dev")
	check(r.ConversationID("dev"), "assistant", "dev")
	check(r.ConversationID("sam"), "user", "dev")
}
