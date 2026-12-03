package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const cardRunCols = `id, card_id, character_id, conversation_id, status, summary, created_at, ended_at`

func scanCardRun(row pgx.Row) (CardRun, error) {
	var r CardRun
	err := row.Scan(&r.ID, &r.CardID, &r.CharacterID, &r.ConversationID, &r.Status, &r.Summary, &r.CreatedAt, &r.EndedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CardRun{}, ErrNotFound
	}
	return r, err
}

// CreateCardRun starts one non-coding worker's step in its own thread
// conversation (card_run:<id>). The card can have one running run at a time.
func (s *Store) CreateCardRun(ctx context.Context, cardID int64, characterID string) (CardRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CardRun{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	run, err := scanCardRun(tx.QueryRow(ctx, `
		INSERT INTO card_runs (card_id, character_id, conversation_id) VALUES ($1, $2, '')
		RETURNING `+cardRunCols, cardID, characterID))
	if uniqueViolation(err) {
		return CardRun{}, ErrBusy
	}
	if err != nil {
		return CardRun{}, err
	}
	run.ConversationID = fmt.Sprintf("card_run:%d", run.ID)
	if _, err := tx.Exec(ctx, `UPDATE card_runs SET conversation_id = $2 WHERE id = $1`, run.ID, run.ConversationID); err != nil {
		return CardRun{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO conversations (id, character_id) VALUES ($1, $2)`, run.ConversationID, characterID); err != nil {
		return CardRun{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CardRun{}, err
	}
	return run, nil
}

// RunningCardRuns lists every run still marked running, oldest first. It is
// how a restart finds the runs whose goroutine died with the old process.
func (s *Store) RunningCardRuns(ctx context.Context) ([]CardRun, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+cardRunCols+` FROM card_runs WHERE status = 'running' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CardRun
	for rows.Next() {
		r, err := scanCardRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetCardRun is one run.
func (s *Store) GetCardRun(ctx context.Context, id int64) (CardRun, error) {
	return scanCardRun(s.pool.QueryRow(ctx, `SELECT `+cardRunCols+` FROM card_runs WHERE id = $1`, id))
}

// OpenCardRun is the card's running run, or ErrNotFound.
func (s *Store) OpenCardRun(ctx context.Context, cardID int64) (CardRun, error) {
	return scanCardRun(s.pool.QueryRow(ctx, `SELECT `+cardRunCols+` FROM card_runs WHERE card_id = $1 AND status = 'running'`, cardID))
}

// CardRuns lists a card's runs, oldest first.
func (s *Store) CardRuns(ctx context.Context, cardID int64) ([]CardRun, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+cardRunCols+` FROM card_runs WHERE card_id = $1 ORDER BY id`, cardID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CardRun
	for rows.Next() {
		r, err := scanCardRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// EndCardRun closes a running run. A second end is ErrNotFound.
func (s *Store) EndCardRun(ctx context.Context, id int64, status, summary string) (CardRun, error) {
	return scanCardRun(s.pool.QueryRow(ctx, `
		UPDATE card_runs SET status = $2, summary = $3, ended_at = now()
		WHERE id = $1 AND status = 'running'
		RETURNING `+cardRunCols, id, status, summary))
}

// CardRunByConversation is the run behind card_run:<id>.
func (s *Store) CardRunByConversation(ctx context.Context, conversationID string) (CardRun, error) {
	return scanCardRun(s.pool.QueryRow(ctx, `SELECT `+cardRunCols+` FROM card_runs WHERE conversation_id = $1`, conversationID))
}

// LatestCardEventForRun is the last event of a kind for one run.
func (s *Store) LatestCardEventForRun(ctx context.Context, runID int64, kind string) (CardEvent, error) {
	var e CardEvent
	err := s.pool.QueryRow(ctx, `
		SELECT id, card_id, kind, actor, character_id, from_column_id, to_column_id,
			from_assignee, to_assignee, task_id, run_id, note, payload, created_at
		FROM card_events WHERE run_id = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`, runID, kind).
		Scan(&e.ID, &e.CardID, &e.Kind, &e.Actor, &e.CharacterID, &e.FromColumnID, &e.ToColumnID,
			&e.FromAssignee, &e.ToAssignee, &e.TaskID, &e.RunID, &e.Note, &e.Payload, &e.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CardEvent{}, ErrNotFound
	}
	return e, err
}
