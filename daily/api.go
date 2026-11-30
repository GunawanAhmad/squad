package daily

import (
	"context"
	"encoding/json"
	"net/http"
	"squad/httpx"
	"strings"
	"time"

	"squad/runner"
	"squad/store"
	"squad/tools"
)

// REST for the Today panel. These edits do not go through the model, so they
// share the tools' validation (CreateTask, ApplyTaskPatch, ...): a date
// the model may not write is a date the panel may not write either.

// API serves the Today panel under /api/assistant/.
type API struct {
	Store   *store.Store
	Daily   func() (runner.Character, bool) // the agent whose records these are
	Now     func() time.Time
	Setting func(ctx context.Context) runner.Settings
}

func (a *API) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/assistant/tasks", a.handleListTasks)
	mux.HandleFunc("PATCH /api/assistant/tasks/{id}", a.handlePatchTask)
	mux.HandleFunc("DELETE /api/assistant/tasks/{id}", a.handleDeleteTask)
	mux.HandleFunc("GET /api/assistant/activities", a.handleListActivities)
	mux.HandleFunc("PATCH /api/assistant/activities/{id}", a.handlePatchActivity)
	mux.HandleFunc("DELETE /api/assistant/activities/{id}", a.handleDeleteActivity)
	mux.HandleFunc("GET /api/assistant/reminders", a.handleListReminders)
	mux.HandleFunc("PATCH /api/assistant/reminders/{id}", a.handlePatchReminder)
	mux.HandleFunc("DELETE /api/assistant/reminders/{id}", a.handleDeleteReminder)
	mux.HandleFunc("POST /api/assistant/undo", a.handleUndo)
}

func (a *API) settings(ctx context.Context) runner.Settings {
	if a.Setting == nil {
		return runner.DefaultSettings()
	}
	return a.Setting(ctx)
}

func (a *API) now() time.Time {
	if a.Now == nil {
		return runner.Now()
	}
	return a.Now()
}

func (a *API) daily() (runner.Character, bool) {
	if a.Daily == nil {
		return runner.Character{}, false
	}
	return a.Daily()
}

func (a *API) handleListTasks(w http.ResponseWriter, r *http.Request) {
	settings := a.settings(r.Context())
	now := a.now()
	day := runner.LogicalDay(now, settings.Loc, settings.DayStartsAt)

	q := r.URL.Query()
	f := store.TaskFilter{Order: q.Get("order"), Limit: httpx.QueryInt(r, "limit", 0)}
	if f.Limit < 0 || f.Limit > 500 {
		http.Error(w, "bad limit", http.StatusBadRequest)
		return
	}
	if v := q.Get("status"); v != "" {
		for _, st := range strings.Split(v, ",") {
			st = strings.TrimSpace(st)
			if st != "open" && st != "done" && st != "dropped" {
				http.Error(w, "bad status", http.StatusBadRequest)
				return
			}
			f.Status = append(f.Status, st)
		}
	}
	for name, dst := range map[string]**time.Time{
		"plannedOn":   &f.PlannedOn,
		"plannedFrom": &f.PlannedFrom,
		"plannedTo":   &f.PlannedTo,
		"openBefore":  &f.PlannedBefore,
	} {
		if v := q.Get(name); v != "" {
			d, err := tools.ParseDay(v, day)
			if err != nil {
				httpx.RecordError(w, err)
				return
			}
			*dst = &d
		}
	}
	tasks, err := a.Store.Tasks(r.Context(), f)
	if err != nil {
		httpx.ServerError(w, "list tasks", err)
		return
	}
	out := make([]map[string]any, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, taskJSON(t))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tasks": out, "day": store.DayString(day)})
}

func (a *API) handlePatchTask(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	var patch TaskPatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	settings := a.settings(r.Context())
	now := a.now()
	day := runner.LogicalDay(now, settings.Loc, settings.DayStartsAt)

	change, err := ApplyTaskPatch(r.Context(), a.Store, id, patch, now, day)
	if err != nil {
		httpx.RecordError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, taskJSON(change.After))
}

func (a *API) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	if err := a.Store.DeleteTask(r.Context(), id); err != nil {
		httpx.RecordError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleListActivities(w http.ResponseWriter, r *http.Request) {
	settings := a.settings(r.Context())
	now := a.now()
	day := runner.LogicalDay(now, settings.Loc, settings.DayStartsAt)

	f := store.ActivityFilter{Limit: httpx.QueryInt(r, "limit", 0)}
	q := r.URL.Query()
	for name, dst := range map[string]**time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			d, err := tools.ParseDay(v, day)
			if err != nil {
				httpx.RecordError(w, err)
				return
			}
			*dst = &d
		}
	}
	acts, err := a.Store.Activities(r.Context(), f)
	if err != nil {
		httpx.ServerError(w, "list activities", err)
		return
	}
	out := make([]map[string]any, 0, len(acts))
	for _, a := range acts {
		out = append(out, activityJSON(a))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"activities": out, "day": store.DayString(day)})
}

func (a *API) handlePatchActivity(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	var patch struct {
		Description *string `json:"description,omitempty"`
		Minutes     *int    `json:"minutes,omitempty"`
		ClearMin    bool    `json:"clearMinutes,omitempty"`
		Day         *string `json:"day,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	act, err := a.Store.GetActivity(r.Context(), id)
	if err != nil {
		httpx.RecordError(w, err)
		return
	}
	settings := a.settings(r.Context())
	day := runner.LogicalDay(a.now(), settings.Loc, settings.DayStartsAt)
	if patch.Description != nil {
		if strings.TrimSpace(*patch.Description) == "" || len(*patch.Description) > 2000 {
			httpx.RecordError(w, tools.ErrInvalid)
			return
		}
		act.Description = strings.TrimSpace(*patch.Description)
	}
	if patch.ClearMin {
		act.Minutes = nil
	} else if patch.Minutes != nil {
		if *patch.Minutes < 1 || *patch.Minutes > 1440 {
			http.Error(w, "minutes must be between 1 and 1440", http.StatusBadRequest)
			return
		}
		act.Minutes = patch.Minutes
	}
	if patch.Day != nil {
		d, err := tools.ParseDay(*patch.Day, day)
		if err != nil {
			httpx.RecordError(w, err)
			return
		}
		act.Day = d
	}
	updated, err := a.Store.UpdateActivity(r.Context(), act)
	if err != nil {
		httpx.ServerError(w, "update activity", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, activityJSON(updated))
}

func (a *API) handleDeleteActivity(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	if err := a.Store.DeleteActivity(r.Context(), id); err != nil {
		httpx.RecordError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleListReminders(w http.ResponseWriter, r *http.Request) {
	f := store.ReminderFilter{Limit: httpx.QueryInt(r, "limit", 0)}
	q := r.URL.Query()
	if v := q.Get("status"); v != "" {
		for _, st := range strings.Split(v, ",") {
			st = strings.TrimSpace(st)
			if st != "pending" && st != "fired" && st != "cancelled" {
				http.Error(w, "bad status", http.StatusBadRequest)
				return
			}
			f.Status = append(f.Status, st)
		}
	}
	reminders, err := a.Store.Reminders(r.Context(), f)
	if err != nil {
		httpx.ServerError(w, "list reminders", err)
		return
	}
	settings := a.settings(r.Context())
	out := make([]map[string]any, 0, len(reminders))
	for _, rem := range reminders {
		out = append(out, reminderJSON(rem, settings.Loc))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"reminders": out})
}

func (a *API) handlePatchReminder(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	var patch struct {
		Text   *string `json:"text,omitempty"`
		At     *string `json:"at,omitempty"`
		Repeat *string `json:"repeat,omitempty"`
		Cancel bool    `json:"cancel,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	rem, err := a.Store.GetReminder(r.Context(), id)
	if err != nil {
		httpx.RecordError(w, err)
		return
	}
	settings := a.settings(r.Context())
	now := a.now()
	if patch.Text != nil {
		text := strings.TrimSpace(*patch.Text)
		if text == "" || len(text) > 500 {
			httpx.RecordError(w, tools.ErrInvalid)
			return
		}
		rem.Text = text
	}
	if patch.At != nil {
		at, err := ParseReminderAt(*patch.At, now, settings.Loc)
		if err != nil {
			httpx.RecordError(w, err)
			return
		}
		if !at.After(now) {
			http.Error(w, "that time is in the past", http.StatusBadRequest)
			return
		}
		rem.RemindAt = at
	}
	if patch.Repeat != nil {
		switch strings.ToLower(strings.TrimSpace(*patch.Repeat)) {
		case "", "daily", "weekdays":
			rem.Repeat = strings.ToLower(strings.TrimSpace(*patch.Repeat))
		default:
			http.Error(w, "repeat must be daily or weekdays", http.StatusBadRequest)
			return
		}
	}
	if patch.Cancel {
		rem.Status = "cancelled"
	}
	updated, err := a.Store.UpdateReminder(r.Context(), rem)
	if err != nil {
		httpx.ServerError(w, "update reminder", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, reminderJSON(updated, settings.Loc))
}

func (a *API) handleDeleteReminder(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt(w, r)
	if !ok {
		return
	}
	if err := a.Store.DeleteReminder(r.Context(), id); err != nil {
		httpx.RecordError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleUndo is the Today panel's undo: the same ApplyUndo the chat's undo tool
// uses, restricted to the record whose button was pressed.
func (a *API) handleUndo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ToolCallID     int64  `json:"toolCallId"`
		Kind           string `json:"kind"`
		ID             int64  `json:"id"`
		ConversationID string `json:"conversationId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.ToolCallID <= 0 {
		http.Error(w, "toolCallId is required", http.StatusBadRequest)
		return
	}
	switch req.Kind {
	case "", "task", "activity", "reminder", "checkin":
	default:
		http.Error(w, "bad kind", http.StatusBadRequest)
		return
	}
	// The Today panel is the daily agent's; the record tools exist only for it.
	daily, ok := a.daily()
	if !ok {
		http.Error(w, "no daily agent is installed", http.StatusNotFound)
		return
	}
	summary, err := tools.ApplyUndo(r.Context(), a.Store, daily.ID, req.ToolCallID, req.Kind, req.ID)
	if err != nil {
		httpx.RecordError(w, err)
		return
	}
	// An undo from the Today panel also shows in the chat, so every tab sees it.
	if req.ConversationID != "" { // must name an existing thread: the lookup is the check
		if _, err := a.Store.GetConversation(r.Context(), req.ConversationID); err == nil {
			if _, err := a.Store.AddMessage(r.Context(), store.Message{
				ConversationID: req.ConversationID, Role: "assistant", Content: "↩ " + summary,
			}); err != nil {
				httpx.ServerError(w, "record undo message", err)
				return
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"undone": summary})
}

func taskJSON(t store.Task) map[string]any {
	out := map[string]any{
		"id": t.ID, "title": t.Title, "notes": t.Notes, "status": t.Status,
		"timesMoved": t.TimesMoved, "createdAt": t.CreatedAt, "updatedAt": t.UpdatedAt,
	}
	if t.PlannedOn != nil {
		out["plannedOn"] = store.DayString(*t.PlannedOn)
	}
	if t.DueOn != nil {
		out["dueOn"] = store.DayString(*t.DueOn)
	}
	if t.ProjectID != nil {
		out["projectId"] = *t.ProjectID
	}
	if t.CompletedAt != nil {
		out["completedAt"] = *t.CompletedAt
	}
	if t.ToolCallID != nil {
		out["toolCallId"] = *t.ToolCallID
	}
	return out
}

func activityJSON(a store.Activity) map[string]any {
	out := map[string]any{
		"id": a.ID, "day": store.DayString(a.Day), "description": a.Description, "createdAt": a.CreatedAt,
	}
	if a.Minutes != nil {
		out["minutes"] = *a.Minutes
	}
	if a.ProjectID != nil {
		out["projectId"] = *a.ProjectID
	}
	if a.ToolCallID != nil {
		out["toolCallId"] = *a.ToolCallID
	}
	return out
}

func reminderJSON(r store.Reminder, loc *time.Location) map[string]any {
	out := map[string]any{
		"id": r.ID, "text": r.Text, "remindAt": r.RemindAt, "status": r.Status, "createdAt": r.CreatedAt,
		"localTime": tools.FormatClock(r.RemindAt, loc),
	}
	if r.Repeat != "" {
		out["repeat"] = r.Repeat
	}
	if r.FiredAt != nil {
		out["firedAt"] = *r.FiredAt
	}
	if r.ToolCallID != nil {
		out["toolCallId"] = *r.ToolCallID
	}
	return out
}
