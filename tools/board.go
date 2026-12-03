package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"squad/store"
)

func cardToolSchema(name, description string) map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{name: map[string]any{"type": "string", "description": description}},
		"required":   []string{name},
	}
}

func cardToolString(raw, name string) (string, error) {
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	v, _ := args[name].(string)
	v = strings.TrimSpace(v)
	if v == "" {
		return "", fmt.Errorf("%w: %s is required", ErrInvalid, name)
	}
	return v, nil
}

// createCardTool creates a card on the project's board. In a project chat it
// defaults to the first work column, so asking for work starts it; while
// working a card it always files the follow-up in the first column.
func createCardTool() *Tool {
	return &Tool{
		Name:        "create_card",
		Description: "Create a card on this project's board. title is one line; description is the brief; assignee is a project member (a name or id); column is a board column name (optional).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title":       map[string]any{"type": "string", "description": "one line: what the card is"},
				"description": map[string]any{"type": "string", "description": "what the worker needs to know"},
				"assignee":    map[string]any{"type": "string", "description": "a project member's name or id"},
				"column":      map[string]any{"type": "string", "description": "a board column name; optional"},
			},
			"required": []string{"title", "assignee"},
		},
		Run: func(ctx context.Context, env Env, raw string) (Result, error) {
			var args struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				Assignee    string `json:"assignee"`
				Column      string `json:"column"`
			}
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				return Result{}, fmt.Errorf("bad arguments: %w", err)
			}
			title := strings.TrimSpace(args.Title)
			if title == "" || len([]rune(title)) > 120 {
				return text("Give the card a title of 1–120 characters."), nil
			}
			projectID := env.BoardProject
			if projectID == 0 && env.CardID != 0 {
				card, err := env.DB.GetCard(ctx, env.CardID)
				if err != nil {
					return Result{}, err
				}
				projectID = card.ProjectID
			}
			if projectID == 0 {
				return text("Cards are created in a project's chat."), nil
			}
			project, err := env.DB.GetProject(ctx, projectID)
			if errors.Is(err, store.ErrNotFound) {
				return text("That project no longer exists."), nil
			}
			if err != nil {
				return Result{}, err
			}
			room, err := env.DB.GetRoom(ctx, project.RoomID)
			if err != nil {
				return Result{}, err
			}
			assignee, why := assigneeID(strings.TrimSpace(args.Assignee), env, room.Members)
			if why != "" {
				return text(why), nil
			}
			cols, err := env.DB.BoardColumns(ctx, projectID)
			if err != nil || len(cols) == 0 {
				return text("This project's board has no columns yet."), nil
			}
			col, why := cardColumn(cols, strings.TrimSpace(args.Column), env.CardID != 0)
			if why != "" {
				return text(why), nil
			}
			card, err := env.DB.CreateCard(ctx, store.Card{
				ProjectID: projectID, ColumnID: col.ID, Title: title,
				Description: strings.TrimSpace(args.Description), Assignee: assignee,
				CreatedBy: env.CharacterID,
			})
			if err != nil {
				return Result{}, err
			}
			name := assignee
			if c, ok := env.People[card.Assignee]; ok && c != "" {
				name = c
			}
			return text(fmt.Sprintf("Card #%d created in %s for %s.", card.ID, col.Name, name)), nil
		},
	}
}

// finishCardTool writes the result and lets the board move the card on. It is
// only offered to a non-coding card run; a coder calls finish_task.
func finishCardTool() *Tool {
	return &Tool{
		Name:        "finish_card",
		Description: "Finish this card: result says what you did or found, in a sentence or two. The card moves to the next column.",
		Parameters:  cardToolSchema("result", "what you did or found"),
		Run: func(ctx context.Context, env Env, raw string) (Result, error) {
			result, err := cardToolString(raw, "result")
			if err != nil {
				return Result{}, err
			}
			if env.CardID == 0 {
				return text("There is no card in this turn."), nil
			}
			card, err := env.DB.GetCard(ctx, env.CardID)
			if err != nil {
				return Result{}, err
			}
			if card.Assignee != env.CharacterID {
				return text("This card belongs to someone else."), nil
			}
			if card.State != "working" {
				return text("This card is not working."), nil
			}
			card, err = env.DB.FinishCard(ctx, card.ID, env.CharacterID, env.CharacterID, result, nil)
			if err != nil {
				return Result{}, err
			}
			cols, err := env.DB.BoardColumns(ctx, card.ProjectID)
			if err != nil {
				return Result{}, err
			}
			return text(fmt.Sprintf("Card #%d finished; it is now in %s.", card.ID, columnName(cols, card.ColumnID))), nil
		},
	}
}

// sendBackTool moves the card one column left with a note and ends the coding
// task that was working it. The previous worker reads the note in its context.
func sendBackTool() *Tool {
	return &Tool{
		Name:        "send_back",
		Description: "Send this card back one column with note: what needs to change. A coder's task is closed; the card moves one column left.",
		Parameters:  cardToolSchema("note", "what needs to change"),
		Run: func(ctx context.Context, env Env, raw string) (Result, error) {
			note, err := cardToolString(raw, "note")
			if err != nil {
				return Result{}, err
			}
			if env.CardID == 0 {
				return text("There is no card in this turn."), nil
			}
			card, err := env.DB.GetCard(ctx, env.CardID)
			if err != nil {
				return Result{}, err
			}
			if card.Assignee != env.CharacterID {
				return text("This card belongs to someone else."), nil
			}
			if card.State != "working" {
				return text("This card is not working."), nil
			}
			if strings.HasPrefix(env.ConversationID, "task:") {
				if _, err := env.DB.OpenCodeTask(ctx, env.ConversationID); errors.Is(err, store.ErrNotFound) {
					return text("This task has ended."), nil
				} else if err != nil {
					return Result{}, err
				}
			}
			moved, err := env.DB.SendBackCard(ctx, card.ID, env.CharacterID, note)
			if errors.Is(err, store.ErrFirstColumn) {
				return text("The card is already in the first column."), nil
			}
			if err != nil {
				return Result{}, err
			}
			if strings.HasPrefix(env.ConversationID, "task:") {
				task, err := env.DB.OpenCodeTask(ctx, env.ConversationID)
				if err == nil {
					if err := env.DB.EndCodeTask(ctx, task.ID, "closed", "Sent back: "+note); err != nil {
						return Result{}, err
					}
				} else if !errors.Is(err, store.ErrNotFound) {
					return Result{}, err
				}
			}
			cols, err := env.DB.BoardColumns(ctx, moved.ProjectID)
			if err != nil {
				return Result{}, err
			}
			return text(fmt.Sprintf("Card #%d sent back to %s.", moved.ID, columnName(cols, moved.ColumnID))), nil
		},
	}
}

// assigneeID resolves an assignee by id or by display name. It refuses the
// user and anyone not in the project.
func assigneeID(raw string, env Env, members []string) (string, string) {
	if raw == "" {
		return "", "Who should the card be assigned to? Give a member's name or id."
	}
	if strings.EqualFold(raw, "me") {
		raw = env.CharacterID
	}
	for _, id := range members {
		if strings.EqualFold(id, raw) {
			return id, ""
		}
	}
	var found string
	for id, name := range env.People {
		if !strings.EqualFold(name, raw) {
			continue
		}
		for _, member := range members {
			if member == id {
				if found != "" && found != id {
					return "", fmt.Sprintf("More than one member is called %s; use an id.", raw)
				}
				found = id
			}
		}
	}
	if found != "" {
		return found, ""
	}
	return "", fmt.Sprintf("%s isn't in this project. Use a member's name or id.", raw)
}

// cardColumn picks a column by name, or the first work column (or first
// column) when none is named. A follow-up card always lands in the first
// column.
func cardColumn(cols []store.BoardColumn, name string, followUp bool) (store.BoardColumn, string) {
	if followUp {
		return cols[0], ""
	}
	if name == "" {
		for _, c := range cols {
			if c.Position > 0 && c.Position < len(cols)-1 && !c.Gate {
				return c, ""
			}
		}
		return cols[0], ""
	}
	for _, c := range cols {
		if strings.EqualFold(c.Name, name) || strconv.FormatInt(c.ID, 10) == name {
			return c, ""
		}
	}
	names := make([]string, 0, len(cols))
	for _, c := range cols {
		names = append(names, c.Name)
	}
	return store.BoardColumn{}, fmt.Sprintf("No column %q. Columns: %s.", name, strings.Join(names, ", "))
}

func columnName(cols []store.BoardColumn, id int64) string {
	for _, c := range cols {
		if c.ID == id {
			return c.Name
		}
	}
	return "another column"
}
