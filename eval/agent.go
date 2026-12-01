package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"squad/llm"
	"squad/tools"
)

// The evals reach a model through the same ACP adapters the app uses. Every
// eval session lives in agent-home/<kind>/work/_eval.

// evalModel pins every eval request to the _eval work folder, including the
// gate and the judges, which do not go through agentTurn.
type evalModel struct{ llm.Model }

func (m evalModel) Stream(ctx context.Context, req llm.Request, onText func(string)) (llm.Response, error) {
	req.CharacterID = "_eval"
	return m.Model.Stream(ctx, req, onText)
}

// agentTurn is the app's turn loop without persistence: one Stream call whose
// Exec runs the registry's tools for real, then the reply. It returns the
// stored-history shape the runner would write: the user messages, an assistant
// stub and a tool message per call, and the final reply.
func agentTurn(ctx context.Context, client llm.Model, req llm.Request, reg *tools.Registry, env tools.Env, maxSteps int) (text string, calls []llm.ToolCall, history []llm.Message, err error) {
	history = append(history, req.Messages...)
	req.CharacterID = "_eval"
	n, limited := 0, false
	req.Exec = func(ctx context.Context, preamble string, call llm.ToolCall) (string, error) {
		if n >= maxSteps {
			limited = true
			return "error: stopped: too many tool steps", fmt.Errorf("%w", llm.ErrStepLimit)
		}
		call.ID = fmt.Sprintf("call_eval_%d", n)
		n++
		res, runErr := reg.Run(ctx, env, call.Name, call.Arguments)
		out := res.Text
		if runErr != nil {
			out = "error: " + runErr.Error()
		}
		calls = append(calls, call)
		history = append(history,
			llm.Message{Role: "assistant", Content: preamble, ToolCalls: []llm.ToolCall{call}},
			llm.Message{Role: "tool", ToolCallID: call.ID, Content: out},
		)
		if runErr != nil {
			return out, runErr
		}
		return out, nil
	}
	resp, err := streamCall(ctx, client, req, func(string) {})
	history = append(history, llm.Message{Role: "assistant", Content: resp.Text})
	if err != nil {
		return resp.Text, calls, history, err
	}
	if limited {
		return resp.Text, calls, history, fmt.Errorf("step limit")
	}
	return resp.Text, calls, history, nil
}

// firstCall grades the model's first tool call without running it: Exec
// records the call and stops the agent with the step-limit error.
func firstCall(ctx context.Context, client llm.Model, req llm.Request) (text string, calls []llm.ToolCall, err error) {
	req.CharacterID = "_eval"
	req.Exec = func(_ context.Context, _ string, call llm.ToolCall) (string, error) {
		call.ID = fmt.Sprintf("call_eval_%d", len(calls))
		calls = append(calls, call)
		return "stopped", fmt.Errorf("%w", llm.ErrStepLimit)
	}
	resp, err := streamCall(ctx, client, req, func(string) {})
	return resp.Text, calls, err
}

// pick resolves a picker id to its adapter and bare model, or fails with the
// available list so a typo stops the run before any case.
func pick(models map[string]llm.Model, available []string, choice string) (llm.Model, string, error) {
	if chosen := llm.NormalizeChoice(choice); len(available) > 0 && !slices.Contains(available, chosen) {
		return nil, "", fmt.Errorf("model %q is not available; available: %s", choice, strings.Join(available, ", "))
	}
	provider, model := llm.SplitChoice(choice)
	client, ok := models[string(provider)]
	if !ok {
		return nil, "", fmt.Errorf("no adapter for provider %q", provider)
	}
	return client, model, nil
}
