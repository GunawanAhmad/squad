// Package acp runs a character's chat turn through an ACP agent: an
// llm.Model that opens one session per turn, hands the agent the app's tools
// over a local MCP server, and closes the session afterwards.
package acp

import (
	"fmt"
	"regexp"
	"strings"

	"squad/llm"
)

// maxToolResult is how many runes of a stored tool result reach the agent. The
// next turn only needs enough to know what the tool found.
const maxToolResult = 500

// undoHintRe finds the hint the runner appends to a write tool's result, so a
// cut result keeps the id the user's "undo that" needs.
var undoHintRe = regexp.MustCompile(`\(undo: tool_call_id=\d+\)`)

// roomLineRe matches the label speakerLine puts in front of another
// character's words, so they are not credited to the user.
var roomLineRe = regexp.MustCompile(`^\[[^\]]+\]:`)

// Transcript renders stored history as the text block an agent reads. It is
// the same format claude -p used, extended with tool calls and results: ACP
// keeps no history of its own, so every turn starts from Postgres.
func Transcript(msgs []llm.Message) string {
	conv := make([]llm.Message, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case "user", "assistant", "trigger", "tool":
			conv = append(conv, m)
		}
	}
	if len(conv) == 0 {
		return ""
	}
	if len(conv) == 1 {
		return conv[0].Content
	}

	var b strings.Builder
	b.WriteString("<conversation>\n\n")
	b.WriteString("Conversation so far:\n\n")
	for _, m := range conv[:len(conv)-1] {
		writeMessage(&b, m)
	}
	b.WriteString("Reply to the user's latest message:\n\n")
	b.WriteString(conv[len(conv)-1].Content)
	b.WriteString("\n\n</conversation>\n")
	return b.String()
}

// writeMessage writes one earlier message followed by the blank line that
// separates messages in the frame.
func writeMessage(b *strings.Builder, m llm.Message) {
	switch m.Role {
	case "tool":
		text, hint := toolResultText(m.Content)
		b.WriteString("[result: " + text + "]")
		if hint != "" {
			b.WriteString(" " + hint)
		}
	case "assistant":
		b.WriteString("You:")
		if m.Content != "" {
			b.WriteString(" " + m.Content)
		}
		for _, tc := range m.ToolCalls {
			call := tc.Name
			if tc.Arguments != "" {
				call += " " + tc.Arguments
			}
			fmt.Fprintf(b, "\n[called %s]", call)
		}
	default:
		// A user line that already carries a room label is another
		// character's words: no "User:" prefix.
		if roomLineRe.MatchString(m.Content) {
			b.WriteString(m.Content)
		} else {
			b.WriteString("User: " + m.Content)
		}
	}
	b.WriteString("\n\n")
}

// toolResultText cuts a stored result to maxToolResult runes at a rune
// boundary. It also returns the undo hint when the cut dropped it, so the
// caller can keep it in full.
func toolResultText(text string) (string, string) {
	runes := []rune(text)
	if len(runes) <= maxToolResult {
		return text, ""
	}
	return string(runes[:maxToolResult]) + "…", undoHintRe.FindString(text)
}
