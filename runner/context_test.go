package runner

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"squad/store"
)

func TestBuildContextWindow(t *testing.T) {
	loc := mustLoc("UTC")
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	char := Character{ID: "c", Persona: "p"}

	// 500 stored messages: the window keeps the last 40, starting at a user turn.
	var history []store.Message
	for i := int64(1); i <= 500; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		history = append(history, store.Message{ID: i, Role: role, Content: "m"})
	}
	got := BuildContext(ContextInput{
		Character: char, History: history, Window: DefaultWindow, Now: now,
		Settings: Settings{Loc: loc, DayStartsAt: 4 * time.Hour},
	})
	if len(got.Messages) != DefaultWindow || got.MessageIDs[0] != 461 || got.MessageIDs[len(got.MessageIDs)-1] != 500 {
		t.Fatalf("window: %d messages, ids %v..%v", len(got.Messages), got.MessageIDs[0], got.MessageIDs[len(got.MessageIDs)-1])
	}
	if got.Messages[0].Role != "user" {
		t.Fatalf("window starts with %q", got.Messages[0].Role)
	}

	// A window that would start inside a tool pair is cut forward to the next
	// user turn; an incomplete assistant/tool pair never reaches the model.
	pair := []store.Message{
		{ID: 1, Role: "user", Content: "u"},
		{ID: 2, Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"c","name":"t","arguments":"{}"}]`)},
		{ID: 3, Role: "tool", ToolCallID: "c", Content: "r"},
	}
	if got := BuildContext(ContextInput{
		Character: char, History: pair, Window: 2, Now: now,
		Settings: Settings{Loc: loc, DayStartsAt: 4 * time.Hour},
	}); len(got.Messages) != 0 {
		t.Fatalf("dangling tool pair kept: %+v", got.Messages)
	}

	// No history means no history section.
	empty := BuildContext(ContextInput{
		Character: char, Window: 10, Now: now,
		Settings: Settings{Loc: loc, DayStartsAt: 4 * time.Hour},
	})
	for _, s := range empty.Sections {
		if s == "history" {
			t.Fatalf("empty history section: %v", empty.Sections)
		}
	}
}

func TestBuildContextMemorySection(t *testing.T) {
	loc := mustLoc("UTC")
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	char := Character{ID: "c", Persona: "persona"}

	withMemory := BuildContext(ContextInput{
		Character: char, Memory: "<memory>x</memory>", Window: 10, Now: now,
		Settings: Settings{Loc: loc, DayStartsAt: 4 * time.Hour},
	})
	if !containsSection(withMemory.Sections, "memory") || !containsSection(withMemory.Sections, "persona") {
		t.Fatalf("sections: %v", withMemory.Sections)
	}
	without := BuildContext(ContextInput{
		Character: char, Memory: "  ", Window: 10, Now: now,
		Settings: Settings{Loc: loc, DayStartsAt: 4 * time.Hour},
	})
	if containsSection(without.Sections, "memory") {
		t.Fatalf("empty memory section: %v", without.Sections)
	}
}

func ptrInt(v int) *int { return &v }

func containsSection(sections []string, want string) bool {
	for _, s := range sections {
		if s == want {
			return true
		}
	}
	return false
}

func TestBuildContextLabelsSpeakers(t *testing.T) {
	c := BuildContext(ContextInput{Character: Character{ID: "socrates"},
		Names: map[string]string{"me": "the user", "ria": "Ria"},
		History: []store.Message{
			{ID: 1, Role: "user", Speaker: "me", Content: "hi all"},
			{ID: 2, Role: "user", Speaker: "ria", Content: "@Socrates what's up?"},
			{ID: 3, Role: "assistant", Content: "Who is asking?"},
			{ID: 4, Role: "user", Content: "plain 1:1"}, // no speaker: unchanged
		}})
	want := []string{"[the user]: hi all", "[Ria]: @Socrates what's up?", "Who is asking?", "plain 1:1"}
	for i, w := range want {
		if c.Messages[i].Content != w {
			t.Fatalf("message %d = %q, want %q", i, c.Messages[i].Content, w)
		}
	}
}

func TestBuildContextDutiesFollowPersona(t *testing.T) {
	in := ContextInput{Character: Character{ID: "dev", Persona: "You are Dev.", Duties: "Your job: Developer."},
		Memory: "<memory>x</memory>", Window: 10, Now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	got := BuildContext(in)
	if !strings.HasPrefix(got.System, "You are Dev.\n\nYour job: Developer.\n\n<memory>") {
		t.Fatalf("system:\n%s", got.System)
	}
	if len(got.Sections) < 3 || got.Sections[1] != "duties" {
		t.Fatalf("sections: %v", got.Sections)
	}
	in.Character.Duties = ""
	if containsSection(BuildContext(in).Sections, "duties") {
		t.Fatal("empty duties still make a section")
	}
}
