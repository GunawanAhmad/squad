package main

import (
	"context"
	"strings"
	"testing"

	"squad/llm"
	"squad/tools"
)

// echoTool is a registry tool that counts its runs.
func echoTool(runs *int) (*tools.Registry, tools.Env) {
	reg := tools.New()
	reg.Add(&tools.Tool{
		Name: "echo", Description: "echo", Parameters: map[string]any{"type": "object"},
		Run: func(context.Context, tools.Env, string) (tools.Result, error) {
			*runs++
			return tools.Result{Text: `ok: {"q":"a"}`}, nil
		},
	})
	return reg, tools.Env{Allowed: []string{"echo"}}
}

func TestAgentTurnRunsTools(t *testing.T) {
	runs := 0
	reg, env := echoTool(&runs)
	fake := llm.NewFake(llm.FakeStep{
		Exec: []llm.FakeExec{
			{Preamble: "stub 1", Call: llm.ToolCall{Name: "echo", Arguments: `{"q":"a"}`}},
			{Preamble: "stub 2", Call: llm.ToolCall{Name: "echo", Arguments: `{"q":"b"}`}},
		},
		Text: "done",
	})
	text, calls, history, err := agentTurn(context.Background(), fake, llm.Request{
		Model: "m", System: "s", Tools: reg.Specs([]string{"echo"}),
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
	}, reg, env, 5)
	if err != nil {
		t.Fatal(err)
	}
	if text != "done" || len(calls) != 2 || runs != 2 {
		t.Fatalf("text %q, calls %d, tool runs %d", text, len(calls), runs)
	}
	if len(history) != 6 {
		t.Fatalf("history has %d messages: %+v", len(history), history)
	}
	want := []string{"user", "assistant", "tool", "assistant", "tool", "assistant"}
	for i, role := range want {
		if history[i].Role != role {
			t.Fatalf("history[%d].Role = %q, want %q", i, history[i].Role, role)
		}
	}
	if history[1].Content != "stub 1" || len(history[1].ToolCalls) != 1 || history[1].ToolCalls[0].ID != calls[0].ID {
		t.Fatalf("first call stub = %+v", history[1])
	}
	if history[2].ToolCallID != calls[0].ID || !strings.Contains(history[2].Content, "ok:") {
		t.Fatalf("first tool message = %+v", history[2])
	}
	if history[5].Content != "done" {
		t.Fatalf("final reply = %+v", history[5])
	}
}

func TestAgentTurnStepLimit(t *testing.T) {
	runs := 0
	reg, env := echoTool(&runs)
	fake := llm.NewFake(llm.FakeStep{Exec: []llm.FakeExec{
		{Call: llm.ToolCall{Name: "echo", Arguments: `{}`}},
		{Call: llm.ToolCall{Name: "echo", Arguments: `{}`}},
	}})
	_, calls, _, err := agentTurn(context.Background(), fake, llm.Request{
		Model: "m", Tools: reg.Specs([]string{"echo"}),
	}, reg, env, 1)
	if err == nil || err.Error() != "step limit" {
		t.Fatalf("err = %v, want step limit", err)
	}
	if len(calls) != 1 || runs != 1 {
		t.Fatalf("calls %d, tool runs %d, want one of each", len(calls), runs)
	}
}

func TestFirstCallStops(t *testing.T) {
	runs := 0
	reg, _ := echoTool(&runs)
	fake := llm.NewFake(llm.FakeStep{Exec: []llm.FakeExec{
		{Call: llm.ToolCall{Name: "echo", Arguments: `{}`}},
		{Call: llm.ToolCall{Name: "echo", Arguments: `{}`}},
	}})
	_, calls, err := firstCall(context.Background(), fake, llm.Request{
		Model: "m", Tools: reg.Specs([]string{"echo"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want only the first", len(calls))
	}
	if runs != 0 {
		t.Fatalf("the tool ran %d times, want none", runs)
	}
	if fake.Remaining() != 0 {
		t.Fatalf("scripted steps left = %d", fake.Remaining())
	}
}

func TestPick(t *testing.T) {
	claude, openCode := llm.NewFake(), llm.NewFake()
	models := map[string]llm.Model{
		string(llm.ClaudeProvider):   claude,
		string(llm.OpenCodeProvider): openCode,
	}
	available := []string{"claude/haiku", "opencode-go/deepseek-v4.1-flash"}

	client, model, err := pick(models, available, "claude/haiku")
	if err != nil || client != claude || model != "haiku" {
		t.Fatalf("claude/haiku = %T %q %v", client, model, err)
	}
	client, model, err = pick(models, available, "deepseek-v4.1-flash")
	if err != nil || client != openCode || model != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("a bare old name = %T %q %v", client, model, err)
	}
	if _, _, err := pick(models, available, "nope/x"); err == nil || !strings.Contains(err.Error(), "not available") ||
		!strings.Contains(err.Error(), "claude/haiku") {
		t.Fatalf("unknown model err = %v", err)
	}
}
