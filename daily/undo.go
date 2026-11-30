package daily

import (
	"context"
	"encoding/json"
	"fmt"
	"squad/tools"
)

// undo reverses one recorded write, using the inverse operation stored with
// that tool call. The chat calls it as a tool (the write's result prints the
// tool_call_id); the Today panel calls the same tools.ApplyUndo through the REST API.

func undoTool() *tools.Tool {
	return &tools.Tool{
		Name: "undo",
		Description: "Undo one recorded write. Every write result ends with \"(undo: tool_call_id=N)\"; pass that N. " +
			"Refuses when the record changed since (for example a task that is done now), and says so.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tool_call_id": map[string]any{"type": "integer", "description": "the id from the write's result"},
			},
			"required": []string{"tool_call_id"},
		},
		Run: func(ctx context.Context, env tools.Env, raw string) (tools.Result, error) {
			if _, err := tools.RecordDay(env); err != nil {
				return tools.Result{}, err
			}
			var args struct {
				ToolCallID int64 `json:"tool_call_id"`
			}
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				return tools.Result{}, fmt.Errorf("bad arguments: %w", err)
			}
			if args.ToolCallID <= 0 {
				return tools.Result{}, fmt.Errorf("%w: tool_call_id is required", tools.ErrInvalid)
			}
			summary, err := tools.ApplyUndo(ctx, env.DB, env.CharacterID, args.ToolCallID, "", 0)
			if err != nil {
				return tools.Result{}, err
			}
			return text("undone: " + summary), nil
		},
	}
}
