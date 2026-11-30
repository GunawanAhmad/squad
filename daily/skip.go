package daily

import (
	"context"
	"encoding/json"
	"fmt"
	"squad/tools"
	"strings"

	"squad/store"
)

// skip_checkin lets the user say "no check-in tomorrow morning". The row is
// written ahead of time, so the engine never even claims it.

func skipCheckinTool() *tools.Tool {
	return &tools.Tool{
		Name: "skip_checkin",
		Description: "Skip a check-in the user does not want (\"no check-in tomorrow morning\"). " +
			"day defaults to today and cannot be in the past. kind is morning, evening or all.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"day":  map[string]any{"type": "string", "description": "today, tomorrow or YYYY-MM-DD"},
				"kind": map[string]any{"type": "string", "enum": []string{"morning", "evening", "all"}},
			},
		},
		Run: func(ctx context.Context, env tools.Env, raw string) (tools.Result, error) {
			day, err := tools.RecordDay(env)
			if err != nil {
				return tools.Result{}, err
			}
			var args struct {
				Day  string `json:"day"`
				Kind string `json:"kind"`
			}
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				return tools.Result{}, fmt.Errorf("bad arguments: %w", err)
			}
			if strings.TrimSpace(args.Day) != "" {
				if day, err = tools.ParseDay(args.Day, day); err != nil {
					return tools.Result{}, err
				}
			}
			today := tools.RecordToday(env)
			if day.Before(today) {
				return tools.Result{}, fmt.Errorf("%w: that day is over", tools.ErrInvalid)
			}
			var kinds []string
			switch strings.ToLower(strings.TrimSpace(args.Kind)) {
			case "", "all":
				kinds = []string{"morning", "evening"}
			case "morning", "evening":
				kinds = []string{strings.ToLower(strings.TrimSpace(args.Kind))}
			default:
				return tools.Result{}, fmt.Errorf("%w: kind must be morning, evening or all", tools.ErrInvalid)
			}

			var skipped []string
			var undo []tools.UndoOp
			for _, kind := range kinds {
				if err := env.DB.SkipCheckin(ctx, day, kind, env.CharacterID); err != nil {
					return tools.Result{}, err
				}
				skipped = append(skipped, kind)
				undo = append(undo, tools.UndoOp{
					Op: "unskip_checkin", CheckinDay: store.DayString(day), CheckinKind: kind,
				})
			}
			return tools.Result{
				Text: fmt.Sprintf("skipped the %s check-in on %s", strings.Join(skipped, " and "), store.DayString(day)),
				Undo: undo,
			}, nil
		},
	}
}
