package board

import (
	"context"
	"fmt"
	"strings"

	"squad/store"
)

// Prompt is the board block for a project room: the columns and the members
// who can be assigned. Every member of a project room gets it, so any of them
// can answer "add a card" with create_card.
func (e *Engine) Prompt(ctx context.Context, projectID int64) (string, error) {
	project, err := e.Store.GetProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	cols, err := e.Store.BoardColumns(ctx, projectID)
	if err != nil {
		return "", err
	}
	room, err := e.Store.GetRoom(ctx, project.RoomID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n<board>\nProject %q has these columns, left to right:\n", project.Name)
	for _, c := range cols {
		fmt.Fprintf(&b, "- %s (%s)\n", c.Name, columnUse(cols, c))
	}
	fmt.Fprintf(&b, "Members: %s.\n", e.members(room))
	fmt.Fprintf(&b, "When the user asks for work, call create_card with a title, a description, an assignee (a member id or name) and optionally a column. Without a column it goes to %s. A card in a work column starts its assignee immediately.\n</board>\n", e.defaultColumnName(cols))
	return b.String(), nil
}

// CardContext is the hand-off a worker sees: the card, the board, and every
// earlier result, oldest first.
func (e *Engine) CardContext(ctx context.Context, cardID int64) (string, error) {
	card, err := e.Store.GetCard(ctx, cardID)
	if err != nil {
		return "", err
	}
	project, err := e.Store.GetProject(ctx, card.ProjectID)
	if err != nil {
		return "", err
	}
	cols, err := e.Store.BoardColumns(ctx, card.ProjectID)
	if err != nil {
		return "", err
	}
	room, err := e.Store.GetRoom(ctx, project.RoomID)
	if err != nil {
		return "", err
	}
	results, err := e.Store.CardResults(ctx, card.ID)
	if err != nil {
		return "", err
	}
	col, _ := columnByID(cols, card.ColumnID)
	assignee := card.Assignee
	if c, ok := e.Roster.Get(card.Assignee); ok {
		assignee = fmt.Sprintf("%s (%s)", c.Name, c.ID)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Card #%d: %s\n", card.ID, card.Title)
	if strings.TrimSpace(card.Description) != "" {
		fmt.Fprintf(&b, "Description: %s\n", card.Description)
	} else {
		b.WriteString("Description: (none)\n")
	}
	fmt.Fprintf(&b, "Project: %q. Current column: %s. Assignee: %s.\n", project.Name, col.Name, assignee)
	fmt.Fprintf(&b, "Board, left to right: %s\n", columnList(cols))
	fmt.Fprintf(&b, "Members: %s.\n", e.members(room))
	b.WriteString("Earlier results, oldest first:\n")
	if len(results) == 0 {
		b.WriteString("- none\n")
	}
	for _, r := range results {
		author := r.Author
		if c, ok := e.Roster.Get(r.Author); ok {
			author = c.Name
		}
		label := "result"
		if r.Kind == "send_back" {
			label = "sent it back"
		}
		fmt.Fprintf(&b, "- %s (%s): %s\n", author, label, r.Text)
	}
	b.WriteString("When the work is done, write the result on the card: call finish_task with a summary if you are a coder, or finish_card if you are not. To hand it back one column, call send_back with a note. You can file a follow-up card with create_card.\n")
	return b.String(), nil
}

// members is "Name (id), ..." for a room's current members.
func (e *Engine) members(room store.Room) string {
	parts := make([]string, 0, len(room.Members))
	for _, id := range room.Members {
		if c, ok := e.Roster.Get(id); ok {
			parts = append(parts, fmt.Sprintf("%s (%s)", c.Name, c.ID))
		} else {
			parts = append(parts, id)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// defaultColumnName is where create_card puts a card when no column is named:
// the first work column, so asking for work starts it.
func (e *Engine) defaultColumnName(cols []store.BoardColumn) string {
	for _, c := range cols {
		if workColumn(cols, c) {
			return c.Name
		}
	}
	if len(cols) > 0 {
		return cols[0].Name
	}
	return "the first column"
}

func columnUse(cols []store.BoardColumn, c store.BoardColumn) string {
	switch {
	case c.Position == 0:
		return "intake; cards wait here for the user"
	case c.Position == len(cols)-1:
		return "done; never starts work"
	case c.Gate:
		return "waits for the user"
	default:
		return "starts work"
	}
}

func columnList(cols []store.BoardColumn) string {
	parts := make([]string, 0, len(cols))
	for _, c := range cols {
		use := ""
		switch {
		case c.Gate:
			use = ", gate"
		case c.Position == 0:
			use = ", intake"
		case c.Position == len(cols)-1:
			use = ", done"
		}
		parts = append(parts, c.Name+use)
	}
	return strings.Join(parts, " → ")
}
