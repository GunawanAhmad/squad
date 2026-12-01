package acp

import (
	"strings"
	"testing"
	"unicode/utf8"

	"squad/llm"
)

func TestTranscript(t *testing.T) {
	t.Run("one user message is its content", func(t *testing.T) {
		got := Transcript([]llm.Message{{Role: "user", Content: "hi"}})
		if got != "hi" {
			t.Fatalf("Transcript = %q, want %q", got, "hi")
		}
	})

	t.Run("a conversation keeps the frame", func(t *testing.T) {
		got := Transcript([]llm.Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: "Hello."},
			{Role: "user", Content: "how are you?"},
		})
		want := "<conversation>\n\nConversation so far:\n\n" +
			"User: hi\n\n" +
			"You: Hello.\n\n" +
			"Reply to the user's latest message:\n\n" +
			"how are you?\n\n</conversation>\n"
		if got != want {
			t.Fatalf("Transcript:\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("a trigger is a user line", func(t *testing.T) {
		got := Transcript([]llm.Message{
			{Role: "trigger", Content: "morning check-in"},
			{Role: "user", Content: "hi"},
		})
		if !strings.Contains(got, "User: morning check-in\n\n") {
			t.Fatalf("trigger line missing:\n%s", got)
		}
	})

	t.Run("a tool call is a called line", func(t *testing.T) {
		got := Transcript([]llm.Message{
			{Role: "user", Content: "go"},
			{Role: "assistant", Content: "Checking.", ToolCalls: []llm.ToolCall{
				{Name: "remember", Arguments: `{"text":"likes tea"}`},
			}},
			{Role: "user", Content: "thanks"},
		})
		want := "You: Checking.\n[called remember {\"text\":\"likes tea\"}]"
		if !strings.Contains(got, want) {
			t.Fatalf("tool call line missing:\n%s", got)
		}
	})

	t.Run("a tool result is cut but keeps the undo hint", func(t *testing.T) {
		hint := "(undo: tool_call_id=42)"
		got := Transcript([]llm.Message{
			{Role: "user", Content: "go"},
			{Role: "assistant", Content: "Checking.", ToolCalls: []llm.ToolCall{{Name: "remember"}}},
			{Role: "tool", ToolCallID: "call_1_0", Content: strings.Repeat("a", 2000) + "\n\n" + hint},
			{Role: "user", Content: "thanks"},
		})
		want := "[result: " + strings.Repeat("a", 500) + "…] " + hint
		if !strings.Contains(got, want) {
			t.Fatalf("tool result missing or not cut:\n%s", got)
		}
	})

	t.Run("a room label is not the user", func(t *testing.T) {
		got := Transcript([]llm.Message{
			{Role: "user", Content: "[Socrates]: hello"},
			{Role: "assistant", Content: "Hi."},
			{Role: "user", Content: "my turn"},
		})
		if !strings.Contains(got, "\n\n[Socrates]: hello\n\n") {
			t.Fatalf("room line missing:\n%s", got)
		}
		if strings.Contains(got, "User: [Socrates]") {
			t.Fatalf("another character's words were credited to the user:\n%s", got)
		}
	})

	t.Run("the cut is valid utf-8", func(t *testing.T) {
		got := Transcript([]llm.Message{
			{Role: "user", Content: "go"},
			{Role: "assistant", Content: "Checking.", ToolCalls: []llm.ToolCall{{Name: "fetch_url"}}},
			{Role: "tool", ToolCallID: "call_1_0", Content: strings.Repeat("🙂", 600)},
			{Role: "user", Content: "thanks"},
		})
		if !utf8.ValidString(got) {
			t.Fatal("transcript is not valid UTF-8")
		}
		if n := strings.Count(got, "🙂"); n != 500 {
			t.Fatalf("emoji = %d, want 500", n)
		}
	})
}
