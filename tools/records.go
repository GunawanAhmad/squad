package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"squad/store"
)

// ErrInvalid marks input the caller should have rejected (HTTP 400).
var ErrInvalid = errors.New("invalid input")

// ErrConflict marks an edit that would clobber newer data (HTTP 409). Undo
// returns it when the record changed since the write it is undoing.
var ErrConflict = errors.New("conflict")

// ParseDay turns a model- or user-supplied day into a date (midnight UTC).
// Relative words are relative to base, which the caller derives from the
// logical day (04:00 boundary in settings.tz).
func ParseDay(raw string, base time.Time) (time.Time, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	base = store.Day(base)
	switch s {
	case "today", "hari ini":
		return base, nil
	case "tomorrow", "besok":
		return base.AddDate(0, 0, 1), nil
	case "yesterday", "kemarin":
		return base.AddDate(0, 0, -1), nil
	case "lusa":
		return base.AddDate(0, 0, 2), nil
	}
	if wd, ok := weekdayNames[s]; ok {
		for d := base.AddDate(0, 0, 1); ; d = d.AddDate(0, 0, 1) {
			if d.Weekday() == wd {
				return d, nil
			}
		}
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %q is not a date (use YYYY-MM-DD, today, tomorrow, or a weekday)", ErrInvalid, raw)
	}
	return store.Day(t), nil
}

var weekdayNames = map[string]time.Weekday{
	"monday": time.Monday, "tuesday": time.Tuesday, "wednesday": time.Wednesday,
	"thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday, "sunday": time.Sunday,
}

// FormatDay and FormatClock are the one way days and times reach the model.
func FormatDay(day time.Time) string { return store.DayString(day) }

func FormatClock(t time.Time, loc *time.Location) string { return t.In(loc).Format("15:04") }

// UndoOp is the inverse of one write, stored in tool_calls.undo. Expect holds
// the state the write left behind: if the row changed since, undo refuses
// instead of clobbering the newer edit.
type UndoOp struct {
	Op             string          `json:"op"` // delete_task | restore_task | delete_activity | cancel_reminder | restore_reminder | unskip_checkin | forget_fact | restore_fact
	TaskID         int64           `json:"task_id,omitempty"`
	FactID         int64           `json:"fact_id,omitempty"`
	ActivityID     int64           `json:"activity_id,omitempty"`
	ReminderID     int64           `json:"reminder_id,omitempty"`
	CheckinDay     string          `json:"checkin_day,omitempty"`
	CheckinKind    string          `json:"checkin_kind,omitempty"`
	ExpectUpdated  string          `json:"expect_updated,omitempty"` // tasks: RFC3339 updated_at
	ExpectStatus   string          `json:"expect_status,omitempty"`  // reminders: status at write time
	PreviousTask   json.RawMessage `json:"previous_task,omitempty"`
	PreviousRemind json.RawMessage `json:"previous_reminder,omitempty"`
	PreviousFact   json.RawMessage `json:"previous_fact,omitempty"`
}

// EncodeUndo is how a write records its inverse in tool_calls.undo.
func EncodeUndo(op UndoOp) []byte {
	raw, err := json.Marshal(op)
	if err != nil {
		return nil
	}
	return raw
}

// ApplyUndo reverses one stored write. A tool call may have recorded several
// inverse operations (plan_tasks records one per task); targetKind/ID restrict
// undo to a single record, which is what the Today panel asks for, and an empty
// target undoes the whole call, which is what the chat's undo tool does.
// It never silently overwrites: when a record moved on since the write, it
// refuses with ErrConflict and says what changed.
func ApplyUndo(ctx context.Context, db *store.Store, characterID string, toolCallID int64, targetKind string, targetID int64) (string, error) {
	tc, err := db.GetToolCall(ctx, toolCallID)
	if err != nil {
		return "", err
	}
	if tc.Status == "undone" {
		return "", fmt.Errorf("%w: tool call #%d was already undone", ErrConflict, toolCallID)
	}
	if tc.Status != "ok" {
		return "", fmt.Errorf("%w: tool call #%d did not succeed, nothing to undo", ErrConflict, toolCallID)
	}
	var ops []UndoOp
	if len(tc.Undo) == 0 || string(tc.Undo) == "null" {
		return "", fmt.Errorf("%w: tool call #%d changed nothing", ErrConflict, toolCallID)
	}
	if err := json.Unmarshal(tc.Undo, &ops); err != nil {
		return "", fmt.Errorf("tool call %d: bad undo record: %w", toolCallID, err)
	}

	selected := ops
	if targetKind != "" {
		selected = nil
		for _, op := range ops {
			kind, id := op.target()
			if kind == targetKind && (targetID == 0 || id == targetID) {
				selected = append(selected, op)
			}
		}
		if len(selected) == 0 {
			return "", fmt.Errorf("%w: tool call #%d did not write that %s", ErrConflict, toolCallID, targetKind)
		}
	}

	var summaries []string
	remaining := append([]UndoOp(nil), ops...)
	for _, op := range selected {
		summary, err := applyUndoOp(ctx, db, characterID, op)
		if err != nil {
			// Keep the ops that already succeeded out of the stored record so
			// a retry does not try to apply them a second time and conflict.
			if len(summaries) > 0 {
				if raw, mErr := json.Marshal(remaining); mErr == nil {
					_ = db.FinishToolCall(context.WithoutCancel(ctx), toolCallID, tc.Result, raw, "ok")
				}
			}
			return "", err
		}
		summaries = append(summaries, summary)
		remaining = removeOp(remaining, op)
	}
	if len(remaining) == 0 {
		if err := db.SetToolCallStatus(ctx, toolCallID, "undone"); err != nil {
			return "", err
		}
	} else {
		raw, _ := json.Marshal(remaining)
		if err := db.FinishToolCall(ctx, toolCallID, tc.Result, raw, "ok"); err != nil {
			return "", err
		}
	}
	return strings.Join(summaries, "; "), nil
}

func (op UndoOp) target() (string, int64) {
	switch op.Op {
	case "delete_task", "restore_task":
		return "task", op.TaskID
	case "delete_activity":
		return "activity", op.ActivityID
	case "cancel_reminder", "restore_reminder":
		return "reminder", op.ReminderID
	case "unskip_checkin":
		return "checkin", 0
	case "forget_fact", "restore_fact":
		return "fact", op.FactID
	}
	return "", 0
}

func removeOp(ops []UndoOp, op UndoOp) []UndoOp {
	for i, o := range ops {
		if o.Op == op.Op && o.TaskID == op.TaskID && o.ActivityID == op.ActivityID &&
			o.ReminderID == op.ReminderID && o.FactID == op.FactID &&
			o.CheckinDay == op.CheckinDay && o.CheckinKind == op.CheckinKind {
			return append(append([]UndoOp(nil), ops[:i]...), ops[i+1:]...)
		}
	}
	return ops
}

func applyUndoOp(ctx context.Context, db *store.Store, characterID string, op UndoOp) (string, error) {
	switch op.Op {
	case "delete_task":
		t, err := db.GetTask(ctx, op.TaskID)
		if err != nil {
			return "", fmt.Errorf("%w: task #%d is already gone", ErrConflict, op.TaskID)
		}
		if err := expectTaskState(t, op); err != nil {
			return "", err
		}
		if err := db.DeleteTask(ctx, op.TaskID); err != nil {
			return "", err
		}
		return fmt.Sprintf("removed plan #%d %q", t.ID, t.Title), nil

	case "restore_task":
		var prev store.Task
		if err := json.Unmarshal(op.PreviousTask, &prev); err != nil {
			return "", fmt.Errorf("bad task snapshot: %w", err)
		}
		t, err := db.GetTask(ctx, prev.ID)
		if err != nil {
			return "", fmt.Errorf("%w: task #%d is already gone", ErrConflict, prev.ID)
		}
		if err := expectTaskState(t, op); err != nil {
			return "", err
		}
		if _, err := db.UpdateTask(ctx, prev); err != nil {
			return "", err
		}
		return fmt.Sprintf("restored plan #%d %q (%s)", prev.ID, prev.Title, prev.Status), nil

	case "delete_activity":
		a, err := db.GetActivity(ctx, op.ActivityID)
		if err != nil {
			return "", fmt.Errorf("%w: logged item #%d is already gone", ErrConflict, op.ActivityID)
		}
		if err := db.DeleteActivity(ctx, op.ActivityID); err != nil {
			return "", err
		}
		return fmt.Sprintf("removed log entry #%d %q", a.ID, a.Description), nil

	case "cancel_reminder":
		r, err := db.GetReminder(ctx, op.ReminderID)
		if err != nil {
			return "", fmt.Errorf("%w: reminder #%d is already gone", ErrConflict, op.ReminderID)
		}
		if r.Status != "pending" {
			return "", fmt.Errorf("%w: reminder #%d is %s, not pending", ErrConflict, r.ID, r.Status)
		}
		if err := db.DeleteReminder(ctx, r.ID); err != nil {
			return "", err
		}
		return fmt.Sprintf("removed reminder #%d %q", r.ID, r.Text), nil

	case "restore_reminder":
		var prev store.Reminder
		if err := json.Unmarshal(op.PreviousRemind, &prev); err != nil {
			return "", fmt.Errorf("bad reminder snapshot: %w", err)
		}
		current, err := db.GetReminder(ctx, prev.ID)
		if err != nil {
			return "", fmt.Errorf("%w: reminder #%d is already gone", ErrConflict, prev.ID)
		}
		if op.ExpectStatus != "" && current.Status != op.ExpectStatus {
			return "", fmt.Errorf("%w: reminder #%d is %s now, not %s; not undoing", ErrConflict, current.ID, current.Status, op.ExpectStatus)
		}
		if _, err := db.UpdateReminder(ctx, prev); err != nil {
			return "", err
		}
		return fmt.Sprintf("restored reminder #%d %q", prev.ID, prev.Text), nil

	case "forget_fact":
		f, err := db.GetFact(ctx, characterID, op.FactID)
		if err != nil {
			return "", fmt.Errorf("%w: fact #%d is already gone", ErrConflict, op.FactID)
		}
		if err := expectFactState(f, op); err != nil {
			return "", err
		}
		if err := db.ForgetFact(ctx, characterID, f.ID, time.Now()); err != nil {
			return "", err
		}
		return fmt.Sprintf("removed fact #%d %q", f.ID, f.Text), nil

	case "restore_fact":
		var prev store.Fact
		if err := json.Unmarshal(op.PreviousFact, &prev); err != nil {
			return "", fmt.Errorf("bad fact snapshot: %w", err)
		}
		if prev.CharacterID != characterID {
			return "", fmt.Errorf("%w: fact #%d belongs to another agent", ErrConflict, prev.ID)
		}
		current, err := db.GetFact(ctx, characterID, prev.ID)
		if err != nil {
			return "", fmt.Errorf("%w: fact #%d is already gone", ErrConflict, prev.ID)
		}
		if err := expectFactState(current, op); err != nil {
			return "", err
		}
		if _, err := db.UpdateFact(ctx, prev); err != nil {
			return "", err
		}
		return fmt.Sprintf("restored fact #%d %q (%s)", prev.ID, prev.Text, prev.Status), nil

	case "unskip_checkin":
		day, err := time.Parse("2006-01-02", op.CheckinDay)
		if err != nil {
			return "", fmt.Errorf("bad check-in day: %w", err)
		}
		c, err := db.Checkin(ctx, day, op.CheckinKind, characterID)
		if err != nil || c.Status != "skipped" {
			return "", fmt.Errorf("%w: that check-in is not skipped any more", ErrConflict)
		}
		if err := db.DeleteCheckin(ctx, day, op.CheckinKind, characterID); err != nil {
			return "", err
		}
		return fmt.Sprintf("re-enabled the %s check-in on %s", op.CheckinKind, op.CheckinDay), nil
	}
	return "", fmt.Errorf("%w: unknown undo operation %q", ErrConflict, op.Op)
}

func expectFactState(f store.Fact, op UndoOp) error {
	if op.ExpectUpdated == "" {
		return nil
	}
	want, err := time.Parse(time.RFC3339Nano, op.ExpectUpdated)
	if err != nil {
		return fmt.Errorf("undo: bad expected time: %w", err)
	}
	if !f.UpdatedAt.Truncate(time.Microsecond).Equal(want.Truncate(time.Microsecond)) {
		return fmt.Errorf("%w: fact #%d changed since; not undoing", ErrConflict, f.ID)
	}
	return nil
}

func expectTaskState(t store.Task, op UndoOp) error {
	if op.ExpectUpdated == "" {
		return nil
	}
	want, err := time.Parse(time.RFC3339Nano, op.ExpectUpdated)
	if err != nil {
		return fmt.Errorf("undo: bad expected time: %w", err)
	}
	if !t.UpdatedAt.Truncate(time.Microsecond).Equal(want.Truncate(time.Microsecond)) {
		return fmt.Errorf("%w: task #%d changed since (it is now %s); not undoing", ErrConflict, t.ID, t.Status)
	}
	return nil
}
