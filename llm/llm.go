// Package llm is the seam between the turn runner and a model provider.
// Types here are provider-neutral; adapters translate to their own wire format.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Message is one stored conversation message in the neutral format.
type Message struct {
	// Role is user, assistant, tool or trigger. Trigger is stored but sent as a
	// user message by the adapters.
	Role       string
	Content    string
	ToolCalls  []ToolCall // assistant messages only
	ToolCallID string     // tool messages only
	// Reasoning is echoed back within a tool loop only; it is not persisted.
	Reasoning string
}

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // raw JSON, as the model produced it
}

type ToolSpec struct {
	Name        string
	Description string
	Parameters  json.RawMessage // JSON schema, passed through untouched
}

type Usage struct {
	InputTokens  int
	OutputTokens int
}

type Request struct {
	Model    string
	System   string
	Messages []Message
	Tools    []ToolSpec
	Session  string // provider session header; unused by ACP
	// CharacterID picks the agent's working folder for providers that run one.
	CharacterID string
	// Exec runs one tool call for an agent that calls tools itself. preamble is
	// the text streamed since the previous call. The string is always what the
	// agent sees; a non-nil error marks it as a failed call. Stream never calls
	// onText and Exec at the same time.
	Exec func(ctx context.Context, preamble string, call ToolCall) (string, error)
}

// ErrStepLimit is the error a Request.Exec returns once the turn's step cap is
// reached, so the adapter can tell that case from a tool failure.
var ErrStepLimit = errors.New("too many tool steps")

type Response struct {
	Text      string // full text of this model response
	ToolCalls []ToolCall
	Reasoning string
	Usage     Usage
}

// Model is one model call, not the tool loop. Stream calls onText as text
// arrives (it may be called many times, or not at all) and returns the
// completed response.
type Model interface {
	Stream(ctx context.Context, req Request, onText func(string)) (Response, error)
}

// Provider identifies which adapter a character uses.
type Provider string

const (
	OpenCodeProvider Provider = "opencode"
	ClaudeProvider   Provider = "claude"
)

// OpenCodeGoPrefix is what an OpenCode model id starts with when the stored
// value is a bare name: earlier versions stored "deepseek-v4.1-flash".
const OpenCodeGoPrefix = "opencode-go/"

// NormalizeChoice turns a stored picker value into a picker id: an empty value
// stays empty, and a bare model name gets the OpenCode Go prefix. A value with
// a provider already ("claude/opus", "openrouter/a/b") is left alone.
func NormalizeChoice(choice string) string {
	if choice == "" || strings.Contains(choice, "/") {
		return choice
	}
	return OpenCodeGoPrefix + choice
}

// SplitChoice is the one rule for which agent and model a picker id names:
// "claude/x" is Claude Code, anything else is OpenCode's own model id.
func SplitChoice(choice string) (provider Provider, model string) {
	if m, ok := strings.CutPrefix(choice, "claude/"); ok {
		return ClaudeProvider, m
	}
	return OpenCodeProvider, NormalizeChoice(choice)
}
