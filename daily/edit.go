package daily

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"squad/store"
	"squad/tools"
)

// The record edits the daily tools and the Today panel share: one set of
// checks, so the model and the panel cannot drift apart.
const (
	maxTitle       = 500
	maxDescription = 2000
	maxNotes       = 4000
)

// TaskPatch is the mutable part of a task. update_task and PATCH
// /api/assistant/tasks/{id} decode the same struct and run the same checks, so
// the model and the Today panel cannot drift apart.
type TaskPatch struct {
	Title     *string `json:"title,omitempty"`
	Notes     *string `json:"notes,omitempty"`
	Status    *string `json:"status,omitempty"`    // open | done | dropped
	PlannedOn *string `json:"plannedOn,omitempty"` // YYYY-MM-DD | today | tomorrow | "" clears
	DueOn     *string `json:"dueOn,omitempty"`
	Project   *string `json:"project,omitempty"`
}

// TaskChange is what ApplyTaskPatch did: the row after, the row before (for
// the undo record) and whether planned_on moved later.
type TaskChange struct {
	After      store.Task
	Before     store.Task
	MovedLater bool
}

func validateTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", fmt.Errorf("%w: title is required", tools.ErrInvalid)
	}
	if len(title) > maxTitle {
		return "", fmt.Errorf("%w: title is longer than %d characters", tools.ErrInvalid, maxTitle)
	}
	return title, nil
}

// ParseReminderAt turns "15:00", "tomorrow 09:00", "in 20m" or an RFC3339
// timestamp into an instant in the user's zone.
func ParseReminderAt(raw string, now time.Time, loc *time.Location) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, fmt.Errorf("%w: at is required", tools.ErrInvalid)
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	lower := strings.ToLower(s)
	if rest, ok := strings.CutPrefix(lower, "in "); ok {
		d, err := time.ParseDuration(strings.TrimSpace(rest))
		if err != nil || d <= 0 {
			return time.Time{}, fmt.Errorf("%w: %q is not a duration", tools.ErrInvalid, raw)
		}
		return now.Add(d), nil
	}

	local := now.In(loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	switch {
	case strings.HasPrefix(lower, "today "):
		lower = strings.TrimPrefix(lower, "today ")
	case strings.HasPrefix(lower, "tomorrow "):
		day = day.AddDate(0, 0, 1)
		lower = strings.TrimPrefix(lower, "tomorrow ")
	case strings.HasPrefix(lower, "yesterday "):
		return time.Time{}, fmt.Errorf("%w: that time is in the past", tools.ErrInvalid)
	}

	// "2026-12-01 15:00" carries its own day; "15:00", "3pm", "15" do not.
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(layout, lower, loc); err == nil {
			return t, nil
		}
	}
	minute := 0
	clock := lower
	if i := strings.IndexAny(clock, ":."); i >= 0 {
		m, err := strconv.Atoi(strings.TrimSpace(clock[i+1:]))
		if err != nil {
			return time.Time{}, fmt.Errorf("%w: %q is not a time", tools.ErrInvalid, raw)
		}
		minute = m
		clock = clock[:i]
	}
	pm := strings.HasSuffix(clock, "pm")
	clock = strings.TrimSuffix(strings.TrimSuffix(clock, "am"), "pm")
	hour, err := strconv.Atoi(strings.TrimSpace(clock))
	if err != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return time.Time{}, fmt.Errorf("%w: %q is not a time (use HH:MM)", tools.ErrInvalid, raw)
	}
	if pm && hour < 12 {
		hour += 12
	}
	if strings.HasSuffix(lower, "am") && hour == 12 {
		hour = 0
	}
	return time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc), nil
}

func validateRepeat(repeat string) (string, error) {
	repeat = strings.ToLower(strings.TrimSpace(repeat))
	switch repeat {
	case "", "daily", "weekdays":
		return repeat, nil
	}
	return "", fmt.Errorf("%w: repeat must be daily or weekdays", tools.ErrInvalid)
}

// CreateTask validates and inserts one plan.
func CreateTask(ctx context.Context, db *store.Store, title, notes, plannedOn, project string, day time.Time, toolCallID, sourceMessageID *int64) (store.Task, error) {
	title, err := validateTitle(title)
	if err != nil {
		return store.Task{}, err
	}
	if len(notes) > maxNotes {
		return store.Task{}, fmt.Errorf("%w: notes are too long", tools.ErrInvalid)
	}
	planned := day
	if strings.TrimSpace(plannedOn) != "" {
		if planned, err = tools.ParseDay(plannedOn, day); err != nil {
			return store.Task{}, err
		}
	}
	t := store.Task{Title: title, Notes: notes, PlannedOn: &planned, ToolCallID: toolCallID, SourceMessageID: sourceMessageID}
	if strings.TrimSpace(project) != "" {
		p, err := db.EnsureProject(ctx, project)
		if err != nil {
			return store.Task{}, err
		}
		t.ProjectID = &p.ID
	}
	return db.CreateTask(ctx, t)
}

// ApplyTaskPatch validates a patch against the stored task and writes it.
func ApplyTaskPatch(ctx context.Context, db *store.Store, id int64, p TaskPatch, now, day time.Time) (TaskChange, error) {
	before, err := db.GetTask(ctx, id)
	if err != nil {
		return TaskChange{}, err
	}
	after := before

	if p.Title != nil {
		if after.Title, err = validateTitle(*p.Title); err != nil {
			return TaskChange{}, err
		}
	}
	if p.Notes != nil {
		if len(*p.Notes) > maxNotes {
			return TaskChange{}, fmt.Errorf("%w: notes are too long", tools.ErrInvalid)
		}
		after.Notes = *p.Notes
	}
	if p.Project != nil {
		if strings.TrimSpace(*p.Project) == "" {
			after.ProjectID = nil
		} else {
			proj, err := db.EnsureProject(ctx, *p.Project)
			if err != nil {
				return TaskChange{}, err
			}
			after.ProjectID = &proj.ID
		}
	}
	if p.PlannedOn != nil {
		if strings.TrimSpace(*p.PlannedOn) == "" {
			after.PlannedOn = nil
		} else {
			planned, err := tools.ParseDay(*p.PlannedOn, day)
			if err != nil {
				return TaskChange{}, err
			}
			if before.PlannedOn == nil || planned.After(store.Day(*before.PlannedOn)) {
				after.TimesMoved++ // it slipped; "what keeps slipping" is a real question
			}
			after.PlannedOn = &planned
		}
	}
	if p.DueOn != nil {
		if strings.TrimSpace(*p.DueOn) == "" {
			after.DueOn = nil
		} else {
			due, err := tools.ParseDay(*p.DueOn, day)
			if err != nil {
				return TaskChange{}, err
			}
			after.DueOn = &due
		}
	}
	if p.Status != nil {
		status := strings.ToLower(strings.TrimSpace(*p.Status))
		switch status {
		case "open", "done", "dropped":
		default:
			return TaskChange{}, fmt.Errorf("%w: status must be open, done or dropped", tools.ErrInvalid)
		}
		after.Status = status
		if status == "done" && before.Status != "done" {
			after.CompletedAt = &now
		}
		if status != "done" {
			after.CompletedAt = nil
		}
	}
	if sameTask(before, after) {
		return TaskChange{After: after, Before: before}, nil
	}
	updated, err := db.UpdateTask(ctx, after)
	if err != nil {
		return TaskChange{}, err
	}
	return TaskChange{
		After:      updated,
		Before:     before,
		MovedLater: before.PlannedOn != nil && after.PlannedOn != nil && store.Day(*after.PlannedOn).After(store.Day(*before.PlannedOn)),
	}, nil
}

func sameTask(a, b store.Task) bool {
	return a.Title == b.Title && a.Notes == b.Notes && a.Status == b.Status &&
		samePtr(a.ProjectID, b.ProjectID) && sameDay(a.PlannedOn, b.PlannedOn) && sameDay(a.DueOn, b.DueOn)
}

func samePtr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameDay(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return store.Day(*a).Equal(store.Day(*b))
}

// ResolveTask finds a task by "#12", "12" or title. When several tasks match
// it returns them instead of guessing, so the model can ask which one.
func ResolveTask(ctx context.Context, db *store.Store, ref string) (store.Task, []store.Task, error) {
	ref = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref), "#"))
	if ref == "" {
		return store.Task{}, nil, fmt.Errorf("%w: which task?", tools.ErrInvalid)
	}
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		t, err := db.GetTask(ctx, id)
		return t, nil, err
	}

	all, err := db.Tasks(ctx, store.TaskFilter{Order: "newest"})
	if err != nil {
		return store.Task{}, nil, err
	}
	lower := strings.ToLower(ref)
	var exact, partial, doneExact []store.Task
	for _, t := range all {
		title := strings.ToLower(t.Title)
		switch {
		case title == lower && t.Status == "open":
			exact = append(exact, t)
		case title == lower:
			doneExact = append(doneExact, t)
		case strings.Contains(title, lower) && t.Status == "open":
			partial = append(partial, t)
		}
	}
	for _, set := range [][]store.Task{exact, doneExact, partial} {
		if len(set) == 1 {
			return set[0], nil, nil
		}
		if len(set) > 1 {
			return store.Task{}, set, nil
		}
	}
	return store.Task{}, nil, fmt.Errorf("%w: no task matches %q", store.ErrNotFound, ref)
}

// TaskLine is the one-line description the model and the UI both use.
func TaskLine(t store.Task, loc *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%d %s", t.ID, t.Title)
	if t.PlannedOn != nil {
		fmt.Fprintf(&b, " (%s", store.DayString(*t.PlannedOn))
		if t.TimesMoved > 0 {
			fmt.Fprintf(&b, ", moved %dx", t.TimesMoved)
		}
		b.WriteString(")")
	}
	if t.Status != "open" {
		fmt.Fprintf(&b, " [%s]", t.Status)
	}
	return b.String()
}

// AddActivity validates and inserts one "what I did" row. Minutes stay nil
// when the user did not say: the assistant never guesses durations.
func AddActivity(ctx context.Context, db *store.Store, description string, minutes *int, onDay, project string, day time.Time, toolCallID, sourceMessageID *int64) (store.Activity, error) {
	description = strings.TrimSpace(description)
	if description == "" {
		return store.Activity{}, fmt.Errorf("%w: description is required", tools.ErrInvalid)
	}
	if len(description) > maxDescription {
		return store.Activity{}, fmt.Errorf("%w: description is too long", tools.ErrInvalid)
	}
	if minutes != nil && (*minutes < 1 || *minutes > 1440) {
		return store.Activity{}, fmt.Errorf("%w: minutes must be between 1 and 1440", tools.ErrInvalid)
	}
	d := day
	if strings.TrimSpace(onDay) != "" {
		var err error
		if d, err = tools.ParseDay(onDay, day); err != nil {
			return store.Activity{}, err
		}
	}
	a := store.Activity{Day: d, Description: description, Minutes: minutes, ToolCallID: toolCallID, SourceMessageID: sourceMessageID}
	if strings.TrimSpace(project) != "" {
		p, err := db.EnsureProject(ctx, project)
		if err != nil {
			return store.Activity{}, err
		}
		a.ProjectID = &p.ID
	}
	return db.AddActivity(ctx, a)
}

// AddReminder validates and inserts a reminder in the user's zone.
func AddReminder(ctx context.Context, db *store.Store, text, at, repeat string, now time.Time, loc *time.Location, toolCallID, sourceMessageID *int64) (store.Reminder, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return store.Reminder{}, fmt.Errorf("%w: text is required", tools.ErrInvalid)
	}
	if len(text) > maxTitle {
		return store.Reminder{}, fmt.Errorf("%w: text is too long", tools.ErrInvalid)
	}
	repeat, err := validateRepeat(repeat)
	if err != nil {
		return store.Reminder{}, err
	}
	when, err := ParseReminderAt(at, now, orUTC(loc))
	if err != nil {
		return store.Reminder{}, err
	}
	if !when.After(now) {
		return store.Reminder{}, fmt.Errorf("%w: %s is in the past", tools.ErrInvalid, when.In(orUTC(loc)).Format("15:04"))
	}
	return db.AddReminder(ctx, store.Reminder{
		Text: text, RemindAt: when, Repeat: repeat, ToolCallID: toolCallID, SourceMessageID: sourceMessageID,
	})
}

// NextOccurrence is when a repeating reminder fires again: the first matching
// wall-clock time strictly after now, so days away fire once, not once per day.
func NextOccurrence(r store.Reminder, now time.Time, loc *time.Location) time.Time {
	loc = orUTC(loc)
	at := r.RemindAt.In(loc)
	if r.Repeat == "" {
		return at
	}
	next := at
	for {
		switch r.Repeat {
		case "weekdays":
			next = next.AddDate(0, 0, 1)
			if wd := next.Weekday(); wd == time.Saturday || wd == time.Sunday {
				continue
			}
		default:
			next = next.AddDate(0, 0, 1)
		}
		if next.After(now) {
			return next
		}
	}
}

// ReminderLine is the one-line description shared by the tool output and the UI.
func ReminderLine(r store.Reminder, loc *time.Location) string {
	line := fmt.Sprintf("#%d %s at %s", r.ID, r.Text, r.RemindAt.In(orUTC(loc)).Format("2006-01-02 15:04"))
	if r.Repeat != "" {
		line += " (" + r.Repeat + ")"
	}
	return line
}

// ActivityLine formats one logged activity.
func ActivityLine(a store.Activity) string {
	line := a.Description
	if a.Minutes != nil {
		line += fmt.Sprintf(" (%d min)", *a.Minutes)
	}
	return line
}

func orUTC(loc *time.Location) *time.Location {
	if loc == nil {
		return time.UTC
	}
	return loc
}
