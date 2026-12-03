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

// startTaskTool opens a task in the project the room belongs to. The app
// starts the agent once the room turn ends; the tool only records it.
func startTaskTool() *tools.Tool {
	return &tools.Tool{
		Name:        "start_task",
		Description: "Start a coding task in this project, when the user asks for a change to their code. goal is one line saying what to do. After this, the work happens in the task.",
		Parameters:  oneString("goal", "one line: what the task should achieve"),
		Run: func(ctx context.Context, env tools.Env, raw string) (tools.Result, error) {
			goal, err := stringArg(raw, "goal")
			if err != nil {
				return tools.Result{}, err
			}
			if env.TaskProject == 0 {
				return text("Coding tasks start in a project: ask me in the project's chat."), nil
			}
			if env.TaskAgent != "opencode" && env.TaskAgent != "claude" {
				return text(ErrNoCodingAgent.Error()), nil
			}
			p, err := env.DB.GetProject(ctx, env.TaskProject)
			if errors.Is(err, store.ErrNotFound) {
				return text("That project no longer exists; pick another next to the message box."), nil
			}
			if err != nil {
				return tools.Result{}, err
			}
			if strings.TrimSpace(p.Path) == "" {
				return text("This project has no folder to work in."), nil
			}
			if p.DefaultMode != "direct" {
				return text("Isolated mode isn't available yet."), nil
			}
			if busy, err := env.DB.OpenDirectTask(ctx, p.ID); err == nil && busy.CharacterID != env.CharacterID {
				return text(fmt.Sprintf("Another task is already editing this folder (task #%d); wait for it to finish.", busy.ID)), nil
			}
			task, err := env.DB.CreateCodeTask(ctx, store.CodeTask{
				CharacterID: env.CharacterID, ProjectID: p.ID,
				Mode: p.DefaultMode, Goal: goal, Cwd: p.Path,
			})
			if errors.Is(err, store.ErrBusy) {
				open, oerr := env.DB.OpenProjectTask(ctx, p.ID, env.CharacterID)
				if errors.Is(oerr, store.ErrNotFound) {
					return text("You already have an open task in this project."), nil
				}
				if oerr != nil {
					return tools.Result{}, oerr
				}
				return text(fmt.Sprintf("You already have an open task in this project (task #%d).", open.ID)), nil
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
