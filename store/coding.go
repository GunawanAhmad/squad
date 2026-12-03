package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrDuplicate is an insert that would repeat a unique value (a project path).
var ErrDuplicate = errors.New("store: already exists")

// ErrBusy is a write refused because something open depends on it: a second
// open task for a coder in a project, or a second Direct task on a folder.
var ErrBusy = errors.New("store: busy")

// CodeTask is one coding task: a coder working in a project, from start_task
// to finish_task or the user closing it. Its thread conversation is task:<id>.
type CodeTask struct {
	ID             int64
	CharacterID    string
	ConversationID string
	ProjectID      int64
	CardID         int64  // the board card this task works, 0 for a chat task
	Mode           string // direct | isolated
	Status         string // open | done | closed | failed
	Goal           string
	Agent, Model   string
	SessionID      string // the agent's ACP session, for resume
	Cwd            string
	Summary        string
	CreatedAt      time.Time
	StartedAt      *time.Time // claimed to start; nil while waiting
	EndedAt        *time.Time
}

// CodeTurn is one turn of a task, with its shadow snapshots.
type CodeTurn struct {
	ID           int64
	TaskID       int64
	RunID        *int64
	BeforeCommit string
	AfterCommit  string
	UndoneAt     *time.Time
}

// CodeEvent is one stored piece of a task's feed.
type CodeEvent struct {
	ID         int64
	TaskID     int64
	TurnID     *int64
	Kind       string
	ToolCallID string
	Payload    json.RawMessage
	CreatedAt  time.Time
}

// CodeApproval is one permission request the policy left to the user.
type CodeApproval struct {
	ID         int64
	TaskID     int64
	ToolCallID string
	Request    json.RawMessage
	Status     string // pending | allowed | rejected | cancelled | stale
	DecidedBy  string // policy | user
	CreatedAt  time.Time
	DecidedAt  *time.Time
}

func uniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

const codeTaskCols = `id, character_id, conversation_id, project_id, card_id, mode, status, goal, agent, model,
	session_id, cwd, summary, created_at, started_at, ended_at`

func scanCodeTask(row pgx.Row) (CodeTask, error) {
	var t CodeTask
	var cardID *int64
	err := row.Scan(&t.ID, &t.CharacterID, &t.ConversationID, &t.ProjectID, &cardID, &t.Mode, &t.Status, &t.Goal,
		&t.Agent, &t.Model, &t.SessionID, &t.Cwd, &t.Summary, &t.CreatedAt, &t.StartedAt, &t.EndedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CodeTask{}, ErrNotFound
	}
	if cardID != nil {
		t.CardID = *cardID
	}
	return t, err
}

// CreateCodeTask opens a task in its own thread conversation (task:<id>, owned
// by the coder). A second open task for the same coder in the project, or a
// second open Direct task on the project, is ErrBusy.
func (s *Store) CreateCodeTask(ctx context.Context, t CodeTask) (CodeTask, error) {
	return s.createCodeTask(ctx, t, false)
}

// CreateStartedCodeTask is CreateCodeTask and its claim in one transaction: a
// board card's task is already started, so a project-chat claim can never pick
// it up as a new task.
func (s *Store) CreateStartedCodeTask(ctx context.Context, t CodeTask) (CodeTask, error) {
	return s.createCodeTask(ctx, t, true)
}

func (s *Store) createCodeTask(ctx context.Context, t CodeTask, startNow bool) (CodeTask, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CodeTask{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var card *int64
	if t.CardID != 0 {
		card = &t.CardID
	}
	got, err := scanCodeTask(tx.QueryRow(ctx, `
		INSERT INTO code_tasks (character_id, conversation_id, project_id, mode, goal, cwd, card_id, started_at)
		VALUES ($1, '', $2, $3, $4, $5, $6, CASE WHEN $7 THEN now() ELSE NULL END)
		RETURNING `+codeTaskCols, t.CharacterID, t.ProjectID, t.Mode, t.Goal, t.Cwd, card, startNow))
	if uniqueViolation(err) {
		return CodeTask{}, ErrBusy
	}
	if err != nil {
		return CodeTask{}, err
	}
	got.ConversationID = fmt.Sprintf("task:%d", got.ID)
	if _, err := tx.Exec(ctx, `UPDATE code_tasks SET conversation_id = $2 WHERE id = $1`, got.ID, got.ConversationID); err != nil {
		return CodeTask{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO conversations (id, character_id) VALUES ($1, $2)`, got.ConversationID, got.CharacterID); err != nil {
		return CodeTask{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CodeTask{}, err
	}
	return got, nil
}

func (s *Store) GetCodeTask(ctx context.Context, id int64) (CodeTask, error) {
	return scanCodeTask(s.pool.QueryRow(ctx, `SELECT `+codeTaskCols+` FROM code_tasks WHERE id = $1`, id))
}

// OpenCodeTask is the open task behind a thread conversation, or ErrNotFound.
func (s *Store) OpenCodeTask(ctx context.Context, conversationID string) (CodeTask, error) {
	return scanCodeTask(s.pool.QueryRow(ctx, `SELECT `+codeTaskCols+` FROM code_tasks WHERE conversation_id = $1 AND status = 'open'`, conversationID))
}

// OpenDirectTask is the open Direct task on a project, or ErrNotFound.
func (s *Store) OpenDirectTask(ctx context.Context, projectID int64) (CodeTask, error) {
	return scanCodeTask(s.pool.QueryRow(ctx, `SELECT `+codeTaskCols+` FROM code_tasks WHERE project_id = $1 AND status = 'open' AND mode = 'direct'`, projectID))
}

// OpenCodeTasks lists every open task, oldest first.
func (s *Store) OpenCodeTasks(ctx context.Context) ([]CodeTask, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+codeTaskCols+` FROM code_tasks WHERE status = 'open' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CodeTask
	for rows.Next() {
		t, err := scanCodeTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LastCodeTaskEnd is when the project's most recent task ended, and whether
// any task on it is still open. A project with no tasks gives a zero time.
func (s *Store) LastCodeTaskEnd(ctx context.Context, projectID int64) (ended time.Time, open bool, err error) {
	var last *time.Time
	err = s.pool.QueryRow(ctx, `
		SELECT max(ended_at), bool_or(status = 'open') IS TRUE FROM code_tasks WHERE project_id = $1`, projectID).Scan(&last, &open)
	if last != nil {
		ended = *last
	}
	return ended, open, err
}

// SetCodeTaskSession records the agent session a task runs in.
func (s *Store) SetCodeTaskSession(ctx context.Context, id int64, sessionID, agent, model string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE code_tasks SET session_id = $2, agent = $3, model = $4 WHERE id = $1`, id, sessionID, agent, model)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// EndCodeTask closes an open task as done, closed or failed.
func (s *Store) EndCodeTask(ctx context.Context, id int64, status, summary string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE code_tasks SET status = $2, summary = $3, ended_at = now()
		WHERE id = $1 AND status = 'open'`, id, status, summary)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

const codeTurnCols = `id, task_id, run_id, before_commit, after_commit, undone_at`

func scanCodeTurn(row pgx.Row) (CodeTurn, error) {
	var t CodeTurn
	err := row.Scan(&t.ID, &t.TaskID, &t.RunID, &t.BeforeCommit, &t.AfterCommit, &t.UndoneAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CodeTurn{}, ErrNotFound
	}
	return t, err
}

func (s *Store) StartCodeTurn(ctx context.Context, taskID int64, runID *int64, before string) (CodeTurn, error) {
	return scanCodeTurn(s.pool.QueryRow(ctx, `
		INSERT INTO code_turns (task_id, run_id, before_commit) VALUES ($1, $2, $3)
		RETURNING `+codeTurnCols, taskID, runID, before))
}

func (s *Store) FinishCodeTurn(ctx context.Context, id int64, after string) error {
	_, err := s.pool.Exec(ctx, `UPDATE code_turns SET after_commit = $2 WHERE id = $1`, id, after)
	return err
}

func (s *Store) GetCodeTurn(ctx context.Context, id int64) (CodeTurn, error) {
	return scanCodeTurn(s.pool.QueryRow(ctx, `SELECT `+codeTurnCols+` FROM code_turns WHERE id = $1`, id))
}

// CodeTurns lists a task's turns, oldest first.
func (s *Store) CodeTurns(ctx context.Context, taskID int64) ([]CodeTurn, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+codeTurnCols+` FROM code_turns WHERE task_id = $1 ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CodeTurn
	for rows.Next() {
		t, err := scanCodeTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) MarkCodeTurnUndone(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE code_turns SET undone_at = now() WHERE id = $1`, id)
	return err
}

func (s *Store) AddCodeEvent(ctx context.Context, e CodeEvent) (CodeEvent, error) {
	err := s.pool.QueryRow(ctx, `
		INSERT INTO code_events (task_id, turn_id, kind, tool_call_id, payload) VALUES ($1, $2, $3, $4, $5)
		RETURNING id, created_at`, e.TaskID, e.TurnID, e.Kind, e.ToolCallID, e.Payload).Scan(&e.ID, &e.CreatedAt)
	return e, err
}

// CodeEvents lists a task's feed in order.
func (s *Store) CodeEvents(ctx context.Context, taskID int64) ([]CodeEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, task_id, turn_id, kind, tool_call_id, payload, created_at
		FROM code_events WHERE task_id = $1 ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CodeEvent
	for rows.Next() {
		var e CodeEvent
		if err := rows.Scan(&e.ID, &e.TaskID, &e.TurnID, &e.Kind, &e.ToolCallID, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

const codeApprovalCols = `id, task_id, tool_call_id, request, status, decided_by, created_at, decided_at`

func scanCodeApprovals(rows pgx.Rows) ([]CodeApproval, error) {
	defer rows.Close()
	var out []CodeApproval
	for rows.Next() {
		var a CodeApproval
		if err := rows.Scan(&a.ID, &a.TaskID, &a.ToolCallID, &a.Request, &a.Status, &a.DecidedBy, &a.CreatedAt, &a.DecidedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AddCodeApproval stores a pending approval.
func (s *Store) AddCodeApproval(ctx context.Context, a CodeApproval) (CodeApproval, error) {
	err := s.pool.QueryRow(ctx, `
		INSERT INTO code_approvals (task_id, tool_call_id, request) VALUES ($1, $2, $3)
		RETURNING `+codeApprovalCols, a.TaskID, a.ToolCallID, a.Request).
		Scan(&a.ID, &a.TaskID, &a.ToolCallID, &a.Request, &a.Status, &a.DecidedBy, &a.CreatedAt, &a.DecidedAt)
	return a, err
}

// DecideCodeApproval answers a pending approval; one already answered is
// ErrNotFound.
func (s *Store) DecideCodeApproval(ctx context.Context, id int64, status, decidedBy string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE code_approvals SET status = $2, decided_by = $3, decided_at = now()
		WHERE id = $1 AND status = 'pending'`, id, status, decidedBy)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) GetCodeApproval(ctx context.Context, id int64) (CodeApproval, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+codeApprovalCols+` FROM code_approvals WHERE id = $1`, id)
	if err != nil {
		return CodeApproval{}, err
	}
	list, err := scanCodeApprovals(rows)
	if err != nil {
		return CodeApproval{}, err
	}
	if len(list) == 0 {
		return CodeApproval{}, ErrNotFound
	}
	return list[0], nil
}

func (s *Store) PendingCodeApprovals(ctx context.Context, taskID int64) ([]CodeApproval, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+codeApprovalCols+` FROM code_approvals WHERE task_id = $1 AND status = 'pending' ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	return scanCodeApprovals(rows)
}

// StaleCodeApprovals marks the task's pending approvals stale: the agent
// process that asked is gone, and it asks again after resume.
func (s *Store) StaleCodeApprovals(ctx context.Context, taskID int64) (int, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE code_approvals SET status = 'stale', decided_at = now()
		WHERE task_id = $1 AND status = 'pending'`, taskID)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
