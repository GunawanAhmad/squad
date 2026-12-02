package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"squad/store"
	"squad/tools"
)

func oneString(name, description string) map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{name: map[string]any{"type": "string", "description": description}},
		"required":   []string{name},
	}
}

func stringArg(raw, name string) (string, error) {
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	v, _ := args[name].(string)
	v = strings.TrimSpace(v)
	if v == "" {
		return "", fmt.Errorf("%w: %s is required", tools.ErrInvalid, name)
	}
	return v, nil
}

func text(s string) tools.Result { return tools.Result{Text: s} }

// startTaskTool opens a task in the project and mode the composer showed. The
// app starts the agent once the chat turn ends; the tool only records it.
func startTaskTool() *tools.Tool {
	return &tools.Tool{
		Name:        "start_task",
		Description: "Start a coding task in the project the user picked, when they ask for a change to their code. goal is one line saying what to do. After this, the work happens in the task.",
		Parameters:  oneString("goal", "one line: what the task should achieve"),
		Run: func(ctx context.Context, env tools.Env, raw string) (tools.Result, error) {
			goal, err := stringArg(raw, "goal")
			if err != nil {
				return tools.Result{}, err
			}
			if env.TaskProject == 0 {
				return text("No project selected: pick one next to the message box."), nil
			}
			if env.TaskAgent != "opencode" && env.TaskAgent != "claude" {
				return text(ErrNoCodingAgent.Error()), nil
			}
			mode := env.TaskMode
			if mode == "" {
				mode = "direct"
			}
			if mode != "direct" {
				return text("Isolated mode isn't available yet; switch to Direct."), nil
			}
			p, err := env.DB.GetCodeProject(ctx, env.TaskProject)
			if errors.Is(err, store.ErrNotFound) {
				return text("That project no longer exists: pick another next to the message box."), nil
			}
			if err != nil {
				return tools.Result{}, err
			}
			if busy, err := env.DB.OpenDirectTask(ctx, p.ID); err == nil && busy.ConversationID != env.ConversationID {
				return text(fmt.Sprintf("Another task is already editing this folder (task #%d); wait for it to finish.", busy.ID)), nil
			}
			task, err := env.DB.CreateCodeTask(ctx, store.CodeTask{
				CharacterID: env.CharacterID, ConversationID: env.ConversationID, ProjectID: p.ID,
				Mode: mode, Goal: goal, Cwd: p.Path,
			})
			if errors.Is(err, store.ErrBusy) {
				return text("A task is already open in this chat."), nil
			}
			if err != nil {
				return tools.Result{}, err
			}
			return text(fmt.Sprintf("Task #%d started in %s: %s", task.ID, p.Name, goal)), nil
		},
	}
}

// finishTaskTool ends the chat's open task; the app stops its agent once the
// turn ends.
func finishTaskTool() *tools.Tool {
	return &tools.Tool{
		Name:        "finish_task",
		Description: "End the open coding task when the work is done. summary says what changed, in a sentence or two.",
		Parameters:  oneString("summary", "what changed"),
		Run: func(ctx context.Context, env tools.Env, raw string) (tools.Result, error) {
			summary, err := stringArg(raw, "summary")
			if err != nil {
				return tools.Result{}, err
			}
			task, err := env.DB.OpenCodeTask(ctx, env.ConversationID)
			if errors.Is(err, store.ErrNotFound) {
				return text("There is no open task in this chat."), nil
			}
			if err != nil {
				return tools.Result{}, err
			}
			if err := env.DB.EndCodeTask(ctx, task.ID, "done", summary); err != nil {
				return tools.Result{}, err
			}
			return text(fmt.Sprintf("Task #%d finished.", task.ID)), nil
		},
	}
}
