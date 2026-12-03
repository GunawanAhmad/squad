package projects

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"squad/httpx"
	"squad/store"
)

// Board limits, matching the migration and the spec.
const (
	maxCardTitle       = 120
	maxCardDescription = 20_000
)

// boardJSON is the board the project screen draws.
func (a *API) boardJSON(ctx context.Context, projectID int64) (map[string]any, error) {
	cols, err := a.Store.BoardColumns(ctx, projectID)
	if err != nil {
		return nil, err
	}
	cards, err := a.Store.ProjectCards(ctx, projectID)
	if err != nil {
		return nil, err
	}
	latest, err := a.Store.LatestCardResults(ctx, projectID)
	if err != nil {
		return nil, err
	}
	approvals, err := a.Store.CardsWithPendingApprovals(ctx, projectID)
	if err != nil {
		return nil, err
	}
	needs, err := a.Store.NeedsYou(ctx, projectID)
	if err != nil {
		return nil, err
	}
	columns := make([]map[string]any, 0, len(cols))
	for _, c := range cols {
		columns = append(columns, a.columnJSON(c, cols))
	}
	out := make([]map[string]any, 0, len(cards))
	for _, c := range cards {
		out = append(out, a.cardSummary(ctx, c, cols, approvals, latest))
	}
	return map[string]any{
		"projectId": projectID, "columns": columns, "cards": out, "needsYou": needs,
	}, nil
}

func (a *API) columnJSON(c store.BoardColumn, cols []store.BoardColumn) map[string]any {
	return map[string]any{
		"id": c.ID, "name": c.Name, "position": c.Position,
		"defaultOwner": c.DefaultOwner, "gate": c.Gate,
		"isFirst": c.Position == 0, "isLast": c.Position == len(cols)-1,
		"work": c.Position > 0 && c.Position < len(cols)-1 && !c.Gate,
	}
}

// cardSummary is one card in a board or a card detail. tasks gives the newest
// card task id; card detail replaces it with the full task list.
func (a *API) cardSummary(ctx context.Context, c store.Card, cols []store.BoardColumn, approvals map[int64]bool, latest map[int64]store.CardResult) map[string]any {
	out := map[string]any{
		"id": c.ID, "projectId": c.ProjectID, "columnId": c.ColumnID,
		"title": c.Title, "description": c.Description,
		"assignee": c.Assignee, "assigneeName": a.name(c.Assignee),
		"state": c.State, "stateReason": c.StateReason, "stallCode": c.StallCode,
		"needsApproval": approvals[c.ID], "createdAt": c.CreatedAt, "updatedAt": c.UpdatedAt,
	}
	var latestResult any
	if r, ok := latest[c.ID]; ok {
		latestResult = map[string]any{
			"eventId": r.EventID, "kind": r.Kind, "text": r.Text,
			"author": r.Author, "authorName": a.name(r.Author),
			"taskId": r.TaskID, "createdAt": r.CreatedAt,
		}
	}
	out["latestResult"] = latestResult
	var latestTask int64
	latestTaskOpen := false
	if tasks, err := a.Store.CardTasks(ctx, c.ID); err == nil && len(tasks) > 0 {
		latestTask = tasks[len(tasks)-1].ID
		latestTaskOpen = tasks[len(tasks)-1].Status == "open"
	}
	out["latestTaskId"] = latestTask
	out["latestTaskOpen"] = latestTaskOpen
	out["latestTaskRunning"] = latestTaskOpen && a.TaskRunning != nil && a.TaskRunning(latestTask)
	return out
}

func (a *API) name(id string) string {
	if id == "" {
		return ""
	}
	if c, ok := a.Roster.Get(id); ok {
		return c.Name
	}
	return id
}

// cardDetailJSON adds the results, events and tasks to the summary.
func (a *API) cardDetailJSON(ctx context.Context, card store.Card) (map[string]any, error) {
	cols, err := a.Store.BoardColumns(ctx, card.ProjectID)
	if err != nil {
		return nil, err
	}
	approvals, err := a.Store.CardsWithPendingApprovals(ctx, card.ProjectID)
	if err != nil {
		return nil, err
	}
	latest, err := a.Store.LatestCardResults(ctx, card.ProjectID)
	if err != nil {
		return nil, err
	}
	out := a.cardSummary(ctx, card, cols, approvals, latest)
	results, err := a.Store.CardResults(ctx, card.ID)
	if err != nil {
		return nil, err
	}
	rs := make([]map[string]any, 0, len(results))
	for _, r := range results {
		rs = append(rs, map[string]any{
			"eventId": r.EventID, "kind": r.Kind, "text": r.Text,
			"author": r.Author, "authorName": a.name(r.Author),
			"taskId": r.TaskID, "createdAt": r.CreatedAt,
		})
	}
	events, err := a.Store.CardEvents(ctx, card.ID)
	if err != nil {
		return nil, err
	}
	es := make([]map[string]any, 0, len(events))
	for _, e := range events {
		es = append(es, map[string]any{
			"id": e.ID, "kind": e.Kind, "actor": e.Actor, "actorName": a.name(e.Actor),
			"characterId": e.CharacterID, "characterName": a.name(e.CharacterID),
			"fromColumnId": e.FromColumnID, "toColumnId": e.ToColumnID,
			"fromAssignee": e.FromAssignee, "toAssignee": e.ToAssignee,
			"taskId": e.TaskID, "note": e.Note, "createdAt": e.CreatedAt,
		})
	}
	tasks, err := a.Store.CardTasks(ctx, card.ID)
	if err != nil {
		return nil, err
	}
	ts := make([]map[string]any, 0, len(tasks))
	for _, t := range tasks {
		ts = append(ts, taskJSON(t))
	}
	out["results"] = rs
	out["events"] = es
	out["tasks"] = ts
	runs, err := a.Store.CardRuns(ctx, card.ID)
	if err != nil {
		return nil, err
	}
	rj := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		rj = append(rj, a.runJSON(run))
	}
	out["runs"] = rj
	if len(rj) > 0 {
		out["latestRun"] = rj[len(rj)-1]
	} else {
		out["latestRun"] = nil
	}
	return out, nil
}

func (a *API) runJSON(run store.CardRun) map[string]any {
	return map[string]any{
		"id": run.ID, "cardId": run.CardID, "characterId": run.CharacterID,
		"characterName": a.name(run.CharacterID), "conversationId": run.ConversationID,
		"status": run.Status, "summary": run.Summary, "createdAt": run.CreatedAt, "endedAt": run.EndedAt,
	}
}

func (a *API) handleGetCardRun(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	run, err := a.Store.GetCardRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such card run", http.StatusNotFound)
		return
	}
	if err != nil {
		httpx.ServerError(w, "card run", err)
		return
	}
	card, err := a.Store.GetCard(r.Context(), run.CardID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such card", http.StatusNotFound)
		return
	}
	if err != nil {
		httpx.ServerError(w, "card", err)
		return
	}
	detail, err := a.cardDetailJSON(r.Context(), card)
	if err != nil {
		httpx.ServerError(w, "card", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"run": a.runJSON(run), "card": detail})
}

func (a *API) handleBoard(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	out, err := a.boardJSON(r.Context(), p.ID)
	if err != nil {
		httpx.ServerError(w, "board", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a *API) handleGetCard(w http.ResponseWriter, r *http.Request) {
	card, ok := a.card(w, r)
	if !ok {
		return
	}
	out, err := a.cardDetailJSON(r.Context(), card)
	if err != nil {
		httpx.ServerError(w, "card", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// card resolves {id}, writing the error response itself.
func (a *API) card(w http.ResponseWriter, r *http.Request) (store.Card, bool) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return store.Card{}, false
	}
	card, err := a.Store.GetCard(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such card", http.StatusNotFound)
		return store.Card{}, false
	}
	if err != nil {
		httpx.ServerError(w, "card", err)
		return store.Card{}, false
	}
	return card, true
}

// projectMember reports whether id is a current member of the project's room.
func (a *API) projectMember(ctx context.Context, p store.Project, id string) bool {
	room, err := a.Store.GetRoom(ctx, p.RoomID)
	if err != nil {
		return false
	}
	for _, member := range room.Members {
		if member == id {
			return true
		}
	}
	return false
}

func (a *API) handleCreateCard(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	var req struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		ColumnID    int64  `json:"columnId"`
		Assignee    string `json:"assignee"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" || utf8.RuneCountInString(title) > maxCardTitle {
		http.Error(w, "a card needs a title of 1–120 characters", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(req.Description) > maxCardDescription {
		http.Error(w, "the description is too long", http.StatusBadRequest)
		return
	}
	cols, err := a.Store.BoardColumns(r.Context(), p.ID)
	if err != nil {
		httpx.ServerError(w, "board", err)
		return
	}
	col, found := boardColumnByID(cols, req.ColumnID)
	if !found {
		http.Error(w, "unknown column", http.StatusBadRequest)
		return
	}
	assignee := strings.TrimSpace(req.Assignee)
	if assignee == "" || assignee == store.UserSpeaker || !a.projectMember(r.Context(), p, assignee) {
		http.Error(w, "the assignee must be a current member", http.StatusBadRequest)
		return
	}
	card, err := a.Store.CreateCard(r.Context(), store.Card{
		ProjectID: p.ID, ColumnID: col.ID, Title: title, Description: req.Description,
		Assignee: assignee, CreatedBy: store.UserSpeaker,
	})
	if err != nil {
		httpx.ServerError(w, "create card", err)
		return
	}
	a.startCard(r.Context(), card.ID)
	card, err = a.Store.GetCard(r.Context(), card.ID)
	if err != nil {
		httpx.ServerError(w, "card", err)
		return
	}
	out, err := a.cardDetailJSON(r.Context(), card)
	if err != nil {
		httpx.ServerError(w, "card", err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, out)
}

func (a *API) handlePatchCard(w http.ResponseWriter, r *http.Request) {
	ctx := context.WithoutCancel(r.Context())
	card, ok := a.card(w, r)
	if !ok {
		return
	}
	p, err := a.Store.GetProject(ctx, card.ProjectID)
	if err != nil {
		httpx.ServerError(w, "project", err)
		return
	}
	var req struct {
		Title       *string `json:"title"`
		Description *string `json:"description"`
		ColumnID    *int64  `json:"columnId"`
		Assignee    *string `json:"assignee"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	cols, err := a.Store.BoardColumns(ctx, p.ID)
	if err != nil {
		httpx.ServerError(w, "board", err)
		return
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" || utf8.RuneCountInString(title) > maxCardTitle {
			http.Error(w, "a card needs a title of 1–120 characters", http.StatusBadRequest)
			return
		}
		req.Title = &title
	}
	if req.Description != nil && utf8.RuneCountInString(*req.Description) > maxCardDescription {
		http.Error(w, "the description is too long", http.StatusBadRequest)
		return
	}
	if req.ColumnID != nil && *req.ColumnID != card.ColumnID {
		if _, found := boardColumnByID(cols, *req.ColumnID); !found {
			http.Error(w, "unknown column", http.StatusBadRequest)
			return
		}
	}
	if req.Assignee != nil {
		assignee := strings.TrimSpace(*req.Assignee)
		if assignee == store.UserSpeaker || !a.projectMember(ctx, p, assignee) {
			http.Error(w, "the assignee must be a current member", http.StatusBadRequest)
			return
		}
		req.Assignee = &assignee
	}
	runChanges := (req.ColumnID != nil && *req.ColumnID != card.ColumnID) ||
		(req.Assignee != nil && *req.Assignee != card.Assignee)
	var stopped *store.CodeTask
	if runChanges && a.Board != nil {
		if task, ok, err := a.Board.StopCard(ctx, card.ID, "me", "edited"); err != nil {
			httpx.ServerError(w, "stop card", err)
			return
		} else if ok {
			stopped = &task
		}
	}
	if req.Title != nil || req.Description != nil {
		title, description := card.Title, card.Description
		if req.Title != nil {
			title = *req.Title
		}
		if req.Description != nil {
			description = *req.Description
		}
		card, err = a.Store.UpdateCardText(ctx, card.ID, title, description)
		if err != nil {
			httpx.ServerError(w, "update card", err)
			return
		}
	}
	if req.ColumnID != nil && *req.ColumnID != card.ColumnID {
		card, err = a.Store.MoveCard(ctx, card.ID, *req.ColumnID, store.UserSpeaker, "")
		if err != nil {
			httpx.ServerError(w, "move card", err)
			return
		}
	}
	if req.Assignee != nil && *req.Assignee != card.Assignee {
		card, _, err = a.Store.AssignCard(ctx, card.ID, *req.Assignee, store.UserSpeaker, "you reassigned the card")
		if err != nil {
			httpx.ServerError(w, "assign card", err)
			return
		}
	}
	// Close the stopped task after the card has its new column/assignee: its
	// end hook then sees a card that is no longer that run and leaves it alone.
	if stopped != nil && a.Tasks != nil {
		if err := a.Tasks.CloseTask(ctx, stopped.ID, "closed"); err != nil {
			log.Printf("card %d: closing task %d: %v", card.ID, stopped.ID, err)
		}
	}
	if runChanges {
		a.startCard(ctx, card.ID)
	}
	card, err = a.Store.GetCard(ctx, card.ID)
	if err != nil {
		httpx.ServerError(w, "card", err)
		return
	}
	out, err := a.cardDetailJSON(ctx, card)
	if err != nil {
		httpx.ServerError(w, "card", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a *API) handleRetryCard(w http.ResponseWriter, r *http.Request) {
	ctx := context.WithoutCancel(r.Context())
	card, ok := a.card(w, r)
	if !ok {
		return
	}
	if card.State != "stalled" {
		http.Error(w, "This card is not stalled.", http.StatusConflict)
		return
	}
	if a.Board == nil {
		http.Error(w, "the board is not available", http.StatusConflict)
		return
	}
	card, err := a.Board.RetryCard(ctx, card.ID, store.UserSpeaker)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such card", http.StatusNotFound)
		return
	}
	if err != nil {
		httpx.ServerError(w, "retry card", err)
		return
	}
	out, err := a.cardDetailJSON(ctx, card)
	if err != nil {
		httpx.ServerError(w, "card", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a *API) handleDeleteCard(w http.ResponseWriter, r *http.Request) {
	ctx := context.WithoutCancel(r.Context())
	card, ok := a.card(w, r)
	if !ok {
		return
	}
	var stopped *store.CodeTask
	if a.Board != nil {
		if task, ok, err := a.Board.StopCard(ctx, card.ID, "me", "deleted"); err != nil {
			httpx.ServerError(w, "stop card", err)
			return
		} else if ok {
			stopped = &task
		}
	}
	if _, err := a.Store.DeleteCard(ctx, card.ID, store.UserSpeaker); err != nil {
		httpx.ServerError(w, "delete card", err)
		return
	}
	if stopped != nil && a.Tasks != nil {
		if err := a.Tasks.CloseTask(ctx, stopped.ID, "closed"); err != nil {
			log.Printf("card %d: closing task %d: %v", card.ID, stopped.ID, err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleCreateColumn(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxRoomName {
		http.Error(w, "a column needs a name of 1–60 characters", http.StatusBadRequest)
		return
	}
	col, err := a.Store.CreateBoardColumn(r.Context(), p.ID, name)
	if err != nil {
		httpx.ServerError(w, "create column", err)
		return
	}
	a.reconcile(r.Context(), p.ID)
	cols, _ := a.Store.BoardColumns(r.Context(), p.ID)
	httpx.WriteJSON(w, http.StatusCreated, a.columnJSON(col, cols))
}

func (a *API) column(w http.ResponseWriter, r *http.Request) (store.BoardColumn, bool) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return store.BoardColumn{}, false
	}
	col, err := a.Store.GetBoardColumn(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such column", http.StatusNotFound)
		return store.BoardColumn{}, false
	}
	if err != nil {
		httpx.ServerError(w, "column", err)
		return store.BoardColumn{}, false
	}
	return col, true
}

func (a *API) handleUpdateColumn(w http.ResponseWriter, r *http.Request) {
	col, ok := a.column(w, r)
	if !ok {
		return
	}
	cols, err := a.Store.BoardColumns(r.Context(), col.ProjectID)
	if err != nil {
		httpx.ServerError(w, "board", err)
		return
	}
	var req struct {
		Name         *string `json:"name"`
		DefaultOwner *string `json:"defaultOwner"`
		Gate         *bool   `json:"gate"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || utf8.RuneCountInString(name) > maxRoomName {
			http.Error(w, "a column needs a name of 1–60 characters", http.StatusBadRequest)
			return
		}
		req.Name = &name
	}
	if req.DefaultOwner != nil {
		owner := strings.TrimSpace(*req.DefaultOwner)
		p, err := a.Store.GetProject(r.Context(), col.ProjectID)
		if err != nil {
			httpx.ServerError(w, "project", err)
			return
		}
		if owner != "" && (owner == store.UserSpeaker || !a.projectMember(r.Context(), p, owner)) {
			http.Error(w, "the default owner must be a current member", http.StatusBadRequest)
			return
		}
		req.DefaultOwner = &owner
	}
	if req.Gate != nil && *req.Gate && (col.Position == 0 || col.Position == len(cols)-1) {
		http.Error(w, "the first and last columns cannot be gates", http.StatusBadRequest)
		return
	}
	col, err = a.Store.UpdateBoardColumn(r.Context(), col.ID, req.Name, req.DefaultOwner, req.Gate)
	if err != nil {
		httpx.ServerError(w, "update column", err)
		return
	}
	if req.Gate != nil || req.DefaultOwner != nil {
		a.reconcile(r.Context(), col.ProjectID)
	}
	cols, _ = a.Store.BoardColumns(r.Context(), col.ProjectID)
	httpx.WriteJSON(w, http.StatusOK, a.columnJSON(col, cols))
}

func (a *API) handleDeleteColumn(w http.ResponseWriter, r *http.Request) {
	col, ok := a.column(w, r)
	if !ok {
		return
	}
	err := a.Store.DeleteBoardColumn(r.Context(), col.ID)
	switch {
	case errors.Is(err, store.ErrColumnNotEmpty):
		http.Error(w, "This column still has cards.", http.StatusConflict)
		return
	case errors.Is(err, store.ErrTooFewColumns):
		http.Error(w, "A board needs at least two columns.", http.StatusConflict)
		return
	case err != nil:
		httpx.ServerError(w, "delete column", err)
		return
	}
	a.reconcile(r.Context(), col.ProjectID)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleOrderColumns(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	var req struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	cols, err := a.Store.ReorderBoardColumns(r.Context(), p.ID, req.IDs)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, store.ErrEdgeColumnNotEmpty) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	a.reconcile(r.Context(), p.ID)
	out := make([]map[string]any, 0, len(cols))
	for _, c := range cols {
		out = append(out, a.columnJSON(c, cols))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a *API) handleNeeds(w http.ResponseWriter, r *http.Request) {
	needs, err := a.Store.ProjectNeeds(r.Context())
	if err != nil {
		httpx.ServerError(w, "needs", err)
		return
	}
	projects, err := a.Store.Projects(r.Context())
	if err != nil {
		httpx.ServerError(w, "projects", err)
		return
	}
	total := 0
	list := make([]map[string]any, 0, len(projects))
	for _, p := range projects {
		total += needs[p.ID]
		list = append(list, map[string]any{"id": p.ID, "name": p.Name, "needsYou": needs[p.ID]})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"total": total, "projects": list})
}

func (a *API) startCard(ctx context.Context, id int64) {
	if a.Board == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := a.Board.StartCard(ctx, id); err != nil {
		log.Printf("card %d: %v", id, err)
	}
}

func (a *API) reconcile(ctx context.Context, projectID int64) {
	if a.Board == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := a.Board.ReconcileProject(ctx, projectID); err != nil {
		log.Printf("project %d: board: %v", projectID, err)
	}
}

func boardColumnByID(cols []store.BoardColumn, id int64) (store.BoardColumn, bool) {
	for _, c := range cols {
		if c.ID == id {
			return c, true
		}
	}
	return store.BoardColumn{}, false
}
