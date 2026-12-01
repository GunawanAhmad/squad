package llm_test

import (
	"context"
	"testing"

	"squad/llm"
)

func TestFakeOrdersSteps(t *testing.T) {
	f := llm.NewFake(
		llm.FakeStep{Text: "first"},
		llm.FakeStep{ToolCalls: []llm.ToolCall{{ID: "1", Name: "t", Arguments: `{}`}}},
	)
	var texts []string
	for i := range 2 {
		if i == 0 {
			resp, err := f.Stream(context.Background(), llm.Request{Model: "m"}, func(s string) { texts = append(texts, s) })
			if err != nil || resp.Text != "first" {
				t.Fatalf("step 0: %+v %v", resp, err)
			}
		} else {
			resp, err := f.Stream(context.Background(), llm.Request{Model: "m"}, func(string) {})
			if err != nil || len(resp.ToolCalls) != 1 {
				t.Fatalf("step 1: %+v %v", resp, err)
			}
		}
	}
	if f.Remaining() != 0 || len(f.Requests()) != 2 {
		t.Fatalf("remaining=%d requests=%d", f.Remaining(), len(f.Requests()))
	}
	if _, err := f.Stream(context.Background(), llm.Request{Model: "m"}, func(string) {}); err == nil {
		t.Fatal("expected an error when the script is empty")
	}
}

func TestNormalizeChoice(t *testing.T) {
	cases := map[string]string{
		"":                     "",
		"deepseek-v4.1-flash":  "opencode-go/deepseek-v4.1-flash",
		"claude/opus":          "claude/opus",
		"openrouter/a/b":       "openrouter/a/b",
		"opencode-go/qwen-max": "opencode-go/qwen-max",
	}
	for in, want := range cases {
		if got := llm.NormalizeChoice(in); got != want {
			t.Fatalf("NormalizeChoice(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitChoice(t *testing.T) {
	cases := []struct {
		in       string
		provider llm.Provider
		model    string
	}{
		{"claude/opus", llm.ClaudeProvider, "opus"},
		{"deepseek-v4.1-flash", llm.OpenCodeProvider, "opencode-go/deepseek-v4.1-flash"},
		{"openrouter/a/b", llm.OpenCodeProvider, "openrouter/a/b"},
	}
	for _, tc := range cases {
		provider, model := llm.SplitChoice(tc.in)
		if provider != tc.provider || model != tc.model {
			t.Fatalf("SplitChoice(%q) = (%q, %q), want (%q, %q)", tc.in, provider, model, tc.provider, tc.model)
		}
	}
}
