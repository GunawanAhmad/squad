package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// BoardColumn is one column of a project's workflow. Positions decide the
// first (intake), last (Done) and work columns; Gate columns wait for the user.
type BoardColumn struct {
	ID           int64
	ProjectID    int64
	Name         string
	Position     int
	DefaultOwner string // "" = keep the card's assignee
	Gate         bool
	CreatedAt    time.Time
}

// Card is one task on a board. Its current column and assignee are here for
// fast reads; card_events is the history.
type Card struct {
	ID          int64
	ProjectID   int64
	ColumnID    int64
	Title       string
	Description string
	Assignee    string
	State       string // idle | queued | working | stalled
	StateReason string
	StallCode   string
	QueuedAt    *time.Time
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

// CardEvent is one append-only board record. A move has From/To column; an
// assignment has From/To assignee; a result or send-back has Note.
type CardEvent struct {
	ID           int64
	CardID       int64
	Kind         string
	Actor        string // me | character id | system
	CharacterID  string // the worker for a run event
	FromColumnID *int64
	ToColumnID   *int64
	FromAssignee string
	ToAssignee   string
	TaskID       *int64
	RunID        *int64
	Note         string
	Payload      json.RawMessage
	CreatedAt    time.Time
}

// CardResult is what the board shows as the card's written result: a result
// event or a send-back note, in event order.
type CardResult struct {
	EventID   int64
	Kind      string
	Text      string
	Author    string
	TaskID    *int64
	CreatedAt time.Time
}

// CardRun is one non-coding worker's step: a background turn in its own
// conversation, ended by finish_card, send_back, a user stop, or a failure.
type CardRun struct {
	ID             int64
	CardID         int64
	CharacterID    string
	ConversationID string
	Status         string // running | done | failed | stopped
	Summary        string
	CreatedAt      time.Time
	EndedAt        *time.Time
}

var (
	// ErrColumnNotEmpty is deleting a column that still has cards.
	ErrColumnNotEmpty = errors.New("store: the column still has cards")
	// ErrTooFewColumns is deleting the last two columns of a board.
	ErrTooFewColumns = errors.New("store: a board needs at least two columns")
	// ErrFirstColumn is a send-back from the intake column.
	ErrFirstColumn = errors.New("store: the card is in the first column")
	// ErrEdgeColumnNotEmpty is a reorder that would make a non-empty first or
	// last column a work column (or the reverse), starting or stopping cards
	// the user did not mean to touch.
	ErrEdgeColumnNotEmpty = errors.New("A column with cards cannot change the first or last position. Move its cards first.")
)

const boardColumnCols = `id, project_id, name, position, COALESCE(default_owner, ''), gate, created_at`

func scanBoardColumn(row pgx.Row) (BoardColumn, error) {
	var c BoardColumn
	err := row.Scan(&c.ID, &c.ProjectID, &c.Name, &c.Position, &c.DefaultOwner, &c.Gate, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BoardColumn{}, ErrNotFound
	}
	return c, err
}

const cardCols = `id, project_id, column_id, title, description, assignee, state, state_reason,
	stall_code, queued_at, created_by, created_at, updated_at, deleted_at`

const cardColsC = `c.id, c.project_id, c.column_id, c.title, c.description, c.assignee, c.state,
	c.state_reason, c.stall_code, c.queued_at, c.created_by, c.created_at, c.updated_at, c.deleted_at`

func scanCard(row pgx.Row) (Card, error) {
	var c Card
	err := row.Scan(&c.ID, &c.ProjectID, &c.ColumnID, &c.Title, &c.Description, &c.Assignee,
		&c.State, &c.StateReason, &c.StallCode, &c.QueuedAt, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt, &c.DeletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Card{}, ErrNotFound
	}
	return c, err
}

// defaultColumns are the workflow every new board starts with.
var defaultColumns = []struct {
	Name string
	Gate bool
}{
	{"To do", false},
	{"Doing", false},
	{"Sign off", true},
	{"Done", false},
}

// createBoard inserts the default columns for a new project in the caller's
// transaction (CreateProject), so a project never exists without a board.
func createBoard(ctx context.Context, tx pgx.Tx, projectID int64) error {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM board_columns WHERE project_id = $1 AND deleted_at IS NULL`, projectID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	for i, c := range defaultColumns {
		if _, err := tx.Exec(ctx, `
			INSERT INTO board_columns (project_id, name, position, gate) VALUES ($1, $2, $3, $4)`,
			projectID, c.Name, i, c.Gate); err != nil {
			return err
		}
	}
	return nil
}

// BoardColumns returns a project's columns left to right.
func (s *Store) BoardColumns(ctx context.Context, projectID int64) ([]BoardColumn, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+boardColumnCols+` FROM board_columns WHERE project_id = $1 AND deleted_at IS NULL ORDER BY position, id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BoardColumn
	for rows.Next() {
		c, err := scanBoardColumn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetBoardColumn is one column.
func (s *Store) GetBoardColumn(ctx context.Context, id int64) (BoardColumn, error) {
	return scanBoardColumn(s.pool.QueryRow(ctx, `SELECT `+boardColumnCols+` FROM board_columns WHERE id = $1 AND deleted_at IS NULL`, id))
}

func lockBoardColumns(ctx context.Context, tx pgx.Tx, projectID int64) ([]BoardColumn, error) {
	rows, err := tx.Query(ctx, `SELECT `+boardColumnCols+` FROM board_columns WHERE project_id = $1 AND deleted_at IS NULL ORDER BY position, id FOR UPDATE`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BoardColumn
	for rows.Next() {
		c, err := scanBoardColumn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// offsetPositions moves every position out of the way, so a reorder or an
// insert cannot collide with the (project_id, position) unique key.
func offsetPositions(ctx context.Context, tx pgx.Tx, projectID int64) error {
	_, err := tx.Exec(ctx, `UPDATE board_columns SET position = position + 1000000 WHERE project_id = $1 AND deleted_at IS NULL`, projectID)
	return err
}

func setPositions(ctx context.Context, tx pgx.Tx, ids []int64) error {
	for i, id := range ids {
		if _, err := tx.Exec(ctx, `UPDATE board_columns SET position = $2 WHERE id = $1`, id, i); err != nil {
			return err
		}
	}
	return nil
}

// CreateBoardColumn inserts a column immediately before Done (the last
// column). A board always has at least two columns, so Done stays last.
func (s *Store) CreateBoardColumn(ctx context.Context, projectID int64, name string) (BoardColumn, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BoardColumn{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	cols, err := lockBoardColumns(ctx, tx, projectID)
	if err != nil {
		return BoardColumn{}, err
	}
	if len(cols) == 0 {
		return BoardColumn{}, ErrNotFound
	}
	at := len(cols) - 1
	if err := offsetPositions(ctx, tx, projectID); err != nil {
		return BoardColumn{}, err
	}
	for i, c := range cols {
		pos := i
		if i >= at {
			pos = i + 1
		}
		if _, err := tx.Exec(ctx, `UPDATE board_columns SET position = $2 WHERE id = $1`, c.ID, pos); err != nil {
			return BoardColumn{}, err
		}
	}
	col, err := scanBoardColumn(tx.QueryRow(ctx, `
		INSERT INTO board_columns (project_id, name, position) VALUES ($1, $2, $3)
		RETURNING `+boardColumnCols, projectID, name, at))
	if err != nil {
		return BoardColumn{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BoardColumn{}, err
	}
	return col, nil
}

// UpdateBoardColumn changes the fields that are not nil. It refuses a gate on
// the first or last column, where a gate would mean nothing.
func (s *Store) UpdateBoardColumn(ctx context.Context, id int64, name, defaultOwner *string, gate *bool) (BoardColumn, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BoardColumn{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	col, err := scanBoardColumn(tx.QueryRow(ctx, `SELECT `+boardColumnCols+` FROM board_columns WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, id))
	if err != nil {
		return BoardColumn{}, err
	}
	var last int
	if err := tx.QueryRow(ctx, `SELECT max(position) FROM board_columns WHERE project_id = $1 AND deleted_at IS NULL`, col.ProjectID).Scan(&last); err != nil {
		return BoardColumn{}, err
	}
	if gate != nil && *gate && (col.Position == 0 || col.Position == last) {
		return BoardColumn{}, fmt.Errorf("store: the first and last columns cannot be gates")
	}
	if name != nil {
		if _, err := tx.Exec(ctx, `UPDATE board_columns SET name = $2 WHERE id = $1`, id, *name); err != nil {
			return BoardColumn{}, err
		}
	}
	if defaultOwner != nil {
		var owner *string
		if *defaultOwner != "" {
			owner = defaultOwner
		}
		if _, err := tx.Exec(ctx, `UPDATE board_columns SET default_owner = $2 WHERE id = $1`, id, owner); err != nil {
			return BoardColumn{}, err
		}
	}
	if gate != nil {
		if _, err := tx.Exec(ctx, `UPDATE board_columns SET gate = $2 WHERE id = $1`, id, *gate); err != nil {
			return BoardColumn{}, err
		}
	}
	col, err = scanBoardColumn(tx.QueryRow(ctx, `SELECT `+boardColumnCols+` FROM board_columns WHERE id = $1 AND deleted_at IS NULL`, id))
	if err != nil {
		return BoardColumn{}, err
	}
	return col, tx.Commit(ctx)
}

// DeleteBoardColumn removes an empty column and compacts the positions. Done
// can be deleted when empty; the new last column becomes Done.
func (s *Store) DeleteBoardColumn(ctx context.Context, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	col, err := scanBoardColumn(tx.QueryRow(ctx, `SELECT `+boardColumnCols+` FROM board_columns WHERE id = $1 AND deleted_at IS NULL`, id))
	if err != nil {
		return err
	}
	cols, err := lockBoardColumns(ctx, tx, col.ProjectID)
	if err != nil {
		return err
	}
	if len(cols) <= 2 {
		return ErrTooFewColumns
	}
	var cards int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM cards WHERE column_id = $1 AND deleted_at IS NULL`, id).Scan(&cards); err != nil {
		return err
	}
	if cards > 0 {
		return ErrColumnNotEmpty
	}
	if _, err := tx.Exec(ctx, `UPDATE board_columns SET deleted_at = now(), position = -id, gate = false WHERE id = $1`, id); err != nil {
		return err
	}
	if err := offsetPositions(ctx, tx, col.ProjectID); err != nil {
		return err
	}
	ids := make([]int64, 0, len(cols)-1)
	for _, c := range cols {
		if c.ID != id {
			ids = append(ids, c.ID)
		}
	}
	if err := setPositions(ctx, tx, ids); err != nil {
		return err
	}
	if err := normalizeEdgeGates(ctx, tx, col.ProjectID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReorderBoardColumns puts the project's columns in the order of ids. The set
// must name every column exactly once.
func (s *Store) ReorderBoardColumns(ctx context.Context, projectID int64, ids []int64) ([]BoardColumn, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	cols, err := lockBoardColumns(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	if len(ids) != len(cols) {
		return nil, fmt.Errorf("store: reorder needs all %d columns", len(cols))
	}
	seen := map[int64]bool{}
	for _, c := range cols {
		seen[c.ID] = true
	}
	for _, id := range ids {
		if !seen[id] {
			return nil, fmt.Errorf("store: column %d is not in this project", id)
		}
		delete(seen, id)
	}
	if len(seen) != 0 {
		return nil, fmt.Errorf("store: reorder leaves %d columns out", len(seen))
	}
	// The first and last columns never start work. Moving a non-empty one
	// inward would turn it into a work column and start every card in it.
	for _, edge := range []struct {
		old int64
		new int64
	}{
		{cols[0].ID, ids[0]},
		{cols[len(cols)-1].ID, ids[len(ids)-1]},
	} {
		if edge.old == edge.new {
			continue
		}
		// Refuse if either the outgoing or incoming edge has cards: the first
		// would start finished intake, the second would stop a column's work
		// and make the move one-way.
		for _, columnID := range []int64{edge.old, edge.new} {
			var cards int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM cards WHERE column_id = $1 AND deleted_at IS NULL`, columnID).Scan(&cards); err != nil {
				return nil, err
			}
			if cards > 0 {
				return nil, ErrEdgeColumnNotEmpty
			}
		}
	}
	if err := offsetPositions(ctx, tx, projectID); err != nil {
		return nil, err
	}
	if err := setPositions(ctx, tx, ids); err != nil {
		return nil, err
	}
	if err := normalizeEdgeGates(ctx, tx, projectID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.BoardColumns(ctx, projectID)
}

// normalizeEdgeGates keeps the first and last columns from being gates. A gate
// moved to an edge by a reorder (or exposed by deleting an edge column) loses
// the flag: the edge already never starts work, and needs-you must not count it.
func normalizeEdgeGates(ctx context.Context, tx pgx.Tx, projectID int64) error {
	_, err := tx.Exec(ctx, `
		UPDATE board_columns SET gate = false
		WHERE project_id = $1 AND gate AND deleted_at IS NULL
		  AND (position = 0 OR position = (SELECT max(position) FROM board_columns WHERE project_id = $1 AND deleted_at IS NULL))`, projectID)
	return err
}

// ClearColumnOwners drops a departed character as a column's default owner.
func (s *Store) ClearColumnOwners(ctx context.Context, projectID int64, characterID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE board_columns SET default_owner = NULL WHERE project_id = $1 AND default_owner = $2 AND deleted_at IS NULL`, projectID, characterID)
	return err
}

// CreateCard inserts a card and its created event. If the column has a default
// owner, the card enters assigned to that character and gets an assigned event.
func (s *Store) CreateCard(ctx context.Context, c Card) (Card, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	col, err := scanBoardColumn(tx.QueryRow(ctx, `SELECT `+boardColumnCols+` FROM board_columns WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, c.ColumnID))
	if err != nil {
		return Card{}, err
	}
	if col.ProjectID != c.ProjectID {
		return Card{}, fmt.Errorf("store: column %d is not in project %d", c.ColumnID, c.ProjectID)
	}
	from := c.Assignee
	if col.DefaultOwner != "" {
		c.Assignee = col.DefaultOwner
	}
	got, err := scanCard(tx.QueryRow(ctx, `
		INSERT INTO cards (project_id, column_id, title, description, assignee, created_by)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+cardCols, c.ProjectID, c.ColumnID, c.Title, c.Description, c.Assignee, c.CreatedBy))
	if err != nil {
		return Card{}, err
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{
		CardID: got.ID, Kind: "created", Actor: c.CreatedBy, ToColumnID: &got.ColumnID,
		ToAssignee: got.Assignee, Payload: json.RawMessage(`{"title":"` + jsonEscape(got.Title) + `"}`),
	}); err != nil {
		return Card{}, err
	}
	if got.Assignee != from {
		if _, err := addCardEvent(ctx, tx, CardEvent{
			CardID: got.ID, Kind: "assigned", Actor: "system", FromAssignee: from, ToAssignee: got.Assignee,
			Note: "default owner of " + col.Name,
		}); err != nil {
			return Card{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Card{}, err
	}
	return got, nil
}

// jsonEscape keeps a title inside a small JSON payload without importing a
// second marshalling path.
func jsonEscape(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw[1 : len(raw)-1])
}

// GetCard is one live card. A soft-deleted card is ErrNotFound.
func (s *Store) GetCard(ctx context.Context, id int64) (Card, error) {
	return scanCard(s.pool.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1 AND deleted_at IS NULL`, id))
}

// ProjectCards lists a project's live cards, left to right then oldest first.
func (s *Store) ProjectCards(ctx context.Context, projectID int64) ([]Card, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+cardColsC+` FROM cards c
		JOIN board_columns col ON col.id = c.column_id
		WHERE c.project_id = $1 AND c.deleted_at IS NULL AND col.deleted_at IS NULL
		ORDER BY col.position, c.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Card
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateCardText edits the card's title and description. It writes no event:
// the decision records moves, assignments, send-backs, stalls and runs, not
// prose edits.
func (s *Store) UpdateCardText(ctx context.Context, id int64, title, description string) (Card, error) {
	return scanCard(s.pool.QueryRow(ctx, `
		UPDATE cards SET title = $2, description = $3, updated_at = now()
		WHERE id = $1 AND deleted_at IS NULL
		RETURNING `+cardCols, id, title, description))
}

// MoveCard puts a card in another column and records the move. The caller
// stops an active run first; the move itself clears the card's run state.
func (s *Store) MoveCard(ctx context.Context, cardID, toColumnID int64, actor, note string) (Card, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	card, err := scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, cardID))
	if err != nil {
		return Card{}, err
	}
	col, err := scanBoardColumn(tx.QueryRow(ctx, `SELECT `+boardColumnCols+` FROM board_columns WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, toColumnID))
	if err != nil {
		return Card{}, err
	}
	if col.ProjectID != card.ProjectID {
		return Card{}, fmt.Errorf("store: column %d is not in project %d", toColumnID, card.ProjectID)
	}
	if card.ColumnID == toColumnID {
		return card, tx.Commit(ctx)
	}
	from := card.ColumnID
	if _, err := tx.Exec(ctx, `
		UPDATE cards SET column_id = $2, state = 'idle', state_reason = '', stall_code = '',
			queued_at = NULL, updated_at = now()
		WHERE id = $1`, card.ID, toColumnID); err != nil {
		return Card{}, err
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{
		CardID: card.ID, Kind: "moved", Actor: actor, FromColumnID: &from, ToColumnID: &toColumnID, Note: note,
	}); err != nil {
		return Card{}, err
	}
	if err := applyDefaultOwner(ctx, tx, &card, col, "default owner of "+col.Name); err != nil {
		return Card{}, err
	}
	card, err = scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1`, cardID))
	if err != nil {
		return Card{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Card{}, err
	}
	return card, nil
}

// SendBackCard moves a card one column left with the note and clears its run.
func (s *Store) SendBackCard(ctx context.Context, cardID int64, actor, note string) (Card, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	card, err := scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, cardID))
	if err != nil {
		return Card{}, err
	}
	cols, err := lockBoardColumns(ctx, tx, card.ProjectID)
	if err != nil {
		return Card{}, err
	}
	var col, prev BoardColumn
	for i := range cols {
		if cols[i].ID == card.ColumnID {
			col = cols[i]
			if i > 0 {
				prev = cols[i-1]
			}
			break
		}
	}
	if col.ID == 0 {
		return Card{}, ErrNotFound
	}
	if col.Position == 0 || prev.ID == 0 {
		return Card{}, ErrFirstColumn
	}
	from := card.ColumnID
	if _, err := tx.Exec(ctx, `
		UPDATE cards SET column_id = $2, state = 'idle', state_reason = '', stall_code = '',
			queued_at = NULL, updated_at = now()
		WHERE id = $1`, card.ID, prev.ID); err != nil {
		return Card{}, err
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{
		CardID: card.ID, Kind: "send_back", Actor: actor, FromColumnID: &from, ToColumnID: &prev.ID, Note: note,
	}); err != nil {
		return Card{}, err
	}
	if err := applyDefaultOwner(ctx, tx, &card, prev, "default owner of "+prev.Name); err != nil {
		return Card{}, err
	}
	card, err = scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1`, cardID))
	if err != nil {
		return Card{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Card{}, err
	}
	return card, nil
}

// AssignCard overrides the assignee and records the change.
func (s *Store) AssignCard(ctx context.Context, cardID int64, assignee, actor, note string) (Card, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	card, err := scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, cardID))
	if err != nil {
		return Card{}, false, err
	}
	if card.Assignee == assignee {
		return card, false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `UPDATE cards SET assignee = $2, updated_at = now() WHERE id = $1`, cardID, assignee); err != nil {
		return Card{}, false, err
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{
		CardID: cardID, Kind: "assigned", Actor: actor, FromAssignee: card.Assignee, ToAssignee: assignee, Note: note,
	}); err != nil {
		return Card{}, false, err
	}
	card, err = scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1`, cardID))
	if err != nil {
		return Card{}, false, err
	}
	return card, true, tx.Commit(ctx)
}

func applyDefaultOwner(ctx context.Context, tx pgx.Tx, card *Card, col BoardColumn, note string) error {
	if col.DefaultOwner == "" || card.Assignee == col.DefaultOwner {
		return nil
	}
	from := card.Assignee
	if _, err := tx.Exec(ctx, `UPDATE cards SET assignee = $2, updated_at = now() WHERE id = $1`, card.ID, col.DefaultOwner); err != nil {
		return err
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{
		CardID: card.ID, Kind: "assigned", Actor: "system", FromAssignee: from, ToAssignee: col.DefaultOwner, Note: note,
	}); err != nil {
		return err
	}
	card.Assignee = col.DefaultOwner
	return nil
}

// ClaimCard moves a card to working from one of from, and clears its reason.
// It writes no event; the caller records run_started once the run exists.
func (s *Store) ClaimCard(ctx context.Context, cardID int64, from []string) (Card, bool, error) {
	if len(from) == 0 {
		from = []string{"idle", "queued"}
	}
	card, err := scanCard(s.pool.QueryRow(ctx, `
		UPDATE cards SET state = 'working', state_reason = '', stall_code = '', queued_at = NULL, updated_at = now()
		WHERE id = $1 AND deleted_at IS NULL AND state = ANY($2)
		RETURNING `+cardCols, cardID, from))
	if errors.Is(err, ErrNotFound) {
		return Card{}, false, nil
	}
	return card, err == nil, err
}

// QueueCard parks a card behind a busy folder or coder. An already queued card
// keeps its place and gets no second event.
func (s *Store) QueueCard(ctx context.Context, cardID int64, reason, actor string) (Card, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	card, err := scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, cardID))
	if err != nil {
		return Card{}, false, err
	}
	if card.State == "queued" {
		return card, false, tx.Commit(ctx)
	}
	if card.State != "idle" && card.State != "working" && card.State != "stalled" {
		return card, false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE cards SET state = 'queued', state_reason = $2, stall_code = '', queued_at = now(), updated_at = now()
		WHERE id = $1`, cardID, reason); err != nil {
		return Card{}, false, err
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{CardID: cardID, Kind: "run_queued", Actor: actor, Note: reason}); err != nil {
		return Card{}, false, err
	}
	card, err = scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1`, cardID))
	if err != nil {
		return Card{}, false, err
	}
	return card, true, tx.Commit(ctx)
}

// StallCard parks a card with a reason the user must resolve. It writes the
// stall only on the transition, so a repeated reconcile is silent.
func (s *Store) StallCard(ctx context.Context, cardID int64, reason, stallCode, actor string) (Card, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	card, err := scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, cardID))
	if err != nil {
		return Card{}, false, err
	}
	if card.State == "stalled" {
		return card, false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE cards SET state = 'stalled', state_reason = $2, stall_code = $3, queued_at = NULL, updated_at = now()
		WHERE id = $1`, cardID, reason, stallCode); err != nil {
		return Card{}, false, err
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{CardID: cardID, Kind: "stalled", Actor: actor, Note: reason}); err != nil {
		return Card{}, false, err
	}
	card, err = scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1`, cardID))
	if err != nil {
		return Card{}, false, err
	}
	return card, true, tx.Commit(ctx)
}

// RetryStalledCard clears a stalled card only if it is still stalled. The
// condition is the atomic guard: a second Retry must not reset the run the
// first one just started.
func (s *Store) RetryStalledCard(ctx context.Context, cardID int64) (Card, bool, error) {
	card, err := scanCard(s.pool.QueryRow(ctx, `
		UPDATE cards SET state = 'idle', state_reason = '', stall_code = '',
			queued_at = NULL, updated_at = now()
		WHERE id = $1 AND deleted_at IS NULL AND state = 'stalled'
		RETURNING `+cardCols, cardID))
	if errors.Is(err, ErrNotFound) {
		return Card{}, false, nil
	}
	return card, err == nil, err
}

// CancelCardRun clears a working, queued or stalled card without a result, for
// a user move, reassignment or delete. The caller records the stop event,
// because it knows whether the run was a coding task or a card run.
func (s *Store) CancelCardRun(ctx context.Context, cardID int64, actor, note string) (Card, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	card, err := scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, cardID))
	if err != nil {
		return Card{}, false, err
	}
	if card.State != "working" && card.State != "queued" && card.State != "stalled" {
		return card, false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE cards SET state = 'idle', state_reason = '', stall_code = '', queued_at = NULL, updated_at = now()
		WHERE id = $1`, cardID); err != nil {
		return Card{}, false, err
	}
	card, err = scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1`, cardID))
	if err != nil {
		return Card{}, false, err
	}
	return card, true, tx.Commit(ctx)
}

// FinishCard writes the result, records the end of the run and moves the card
// to the next column. A second finish for the same task is a no-op.
func (s *Store) FinishCard(ctx context.Context, cardID int64, actor, characterID, text string, taskID *int64) (Card, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	card, err := scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, cardID))
	if err != nil {
		return Card{}, err
	}
	if taskID != nil {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM card_events WHERE task_id = $1 AND kind = 'run_finished')`, *taskID).Scan(&exists); err != nil {
			return Card{}, err
		}
		if exists {
			return card, tx.Commit(ctx)
		}
	}
	cols, err := lockBoardColumns(ctx, tx, card.ProjectID)
	if err != nil {
		return Card{}, err
	}
	var col BoardColumn
	for i := range cols {
		if cols[i].ID == card.ColumnID {
			col = cols[i]
			break
		}
	}
	if col.ID == 0 {
		return Card{}, ErrNotFound
	}
	var next *BoardColumn
	for i := range cols {
		if cols[i].Position == col.Position+1 {
			next = &cols[i]
			break
		}
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{
		CardID: card.ID, Kind: "result", Actor: actor, CharacterID: characterID, TaskID: taskID,
		FromColumnID: &col.ID, ToColumnID: &col.ID, Note: text,
	}); err != nil {
		return Card{}, err
	}
	if taskID != nil {
		if _, err := addCardEvent(ctx, tx, CardEvent{
			CardID: card.ID, Kind: "run_finished", Actor: actor, CharacterID: characterID, TaskID: taskID,
			FromColumnID: &col.ID, ToColumnID: &col.ID,
		}); err != nil {
			return Card{}, err
		}
	}
	if next != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE cards SET column_id = $2, state = 'idle', state_reason = '', stall_code = '',
				queued_at = NULL, updated_at = now()
			WHERE id = $1`, card.ID, next.ID); err != nil {
			return Card{}, err
		}
		if _, err := addCardEvent(ctx, tx, CardEvent{
			CardID: card.ID, Kind: "moved", Actor: actor, FromColumnID: &col.ID, ToColumnID: &next.ID,
		}); err != nil {
			return Card{}, err
		}
		if err := applyDefaultOwner(ctx, tx, &card, *next, "default owner of "+next.Name); err != nil {
			return Card{}, err
		}
	} else {
		if _, err := tx.Exec(ctx, `
			UPDATE cards SET state = 'idle', state_reason = '', stall_code = '', queued_at = NULL, updated_at = now()
			WHERE id = $1`, card.ID); err != nil {
			return Card{}, err
		}
	}
	card, err = scanCard(tx.QueryRow(ctx, `SELECT `+cardCols+` FROM cards WHERE id = $1`, cardID))
	if err != nil {
		return Card{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Card{}, err
	}
	return card, nil
}

// DeleteCard soft-deletes a card; its events and tasks stay for the record.
func (s *Store) DeleteCard(ctx context.Context, cardID int64, actor string) (Card, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Card{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	card, err := scanCard(tx.QueryRow(ctx, `
		UPDATE cards SET deleted_at = now(), state = 'idle', state_reason = '', stall_code = '',
			queued_at = NULL, updated_at = now()
		WHERE id = $1 AND deleted_at IS NULL
		RETURNING `+cardCols, cardID))
	if err != nil {
		return Card{}, err
	}
	if _, err := addCardEvent(ctx, tx, CardEvent{CardID: cardID, Kind: "deleted", Actor: actor}); err != nil {
		return Card{}, err
	}
	return card, tx.Commit(ctx)
}

func addCardEvent(ctx context.Context, tx pgx.Tx, e CardEvent) (CardEvent, error) {
	if len(e.Payload) == 0 {
		e.Payload = json.RawMessage(`{}`)
	}
	err := tx.QueryRow(ctx, `
		INSERT INTO card_events (card_id, kind, actor, character_id, from_column_id, to_column_id,
			from_assignee, to_assignee, task_id, run_id, note, payload)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id, created_at`,
		e.CardID, e.Kind, e.Actor, e.CharacterID, e.FromColumnID, e.ToColumnID,
		e.FromAssignee, e.ToAssignee, e.TaskID, e.RunID, e.Note, e.Payload).Scan(&e.ID, &e.CreatedAt)
	return e, err
}

// AddCardEvent appends one event (the board engine's run_started and tests).
func (s *Store) AddCardEvent(ctx context.Context, e CardEvent) (CardEvent, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CardEvent{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	got, err := addCardEvent(ctx, tx, e)
	if err != nil {
		return CardEvent{}, err
	}
	return got, tx.Commit(ctx)
}

// CardEvents lists a card's history in order.
func (s *Store) CardEvents(ctx context.Context, cardID int64) ([]CardEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, card_id, kind, actor, character_id, from_column_id, to_column_id,
			from_assignee, to_assignee, task_id, run_id, note, payload, created_at
		FROM card_events WHERE card_id = $1 ORDER BY id`, cardID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CardEvent
	for rows.Next() {
		var e CardEvent
		if err := rows.Scan(&e.ID, &e.CardID, &e.Kind, &e.Actor, &e.CharacterID, &e.FromColumnID, &e.ToColumnID,
			&e.FromAssignee, &e.ToAssignee, &e.TaskID, &e.RunID, &e.Note, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CardResults is the written hand-off in order: results and send-back notes.
func (s *Store) CardResults(ctx context.Context, cardID int64) ([]CardResult, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, kind, actor, note, task_id, created_at FROM card_events
		WHERE card_id = $1 AND kind IN ('result', 'send_back') ORDER BY id`, cardID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CardResult
	for rows.Next() {
		var r CardResult
		if err := rows.Scan(&r.EventID, &r.Kind, &r.Author, &r.Text, &r.TaskID, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestCardResults is the newest result or send-back per live card.
func (s *Store) LatestCardResults(ctx context.Context, projectID int64) (map[int64]CardResult, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (e.card_id) e.card_id, e.id, e.kind, e.actor, e.note, e.task_id, e.created_at
		FROM card_events e
		JOIN cards c ON c.id = e.card_id
		WHERE c.project_id = $1 AND c.deleted_at IS NULL AND e.kind IN ('result', 'send_back')
		ORDER BY e.card_id, e.id DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]CardResult{}
	for rows.Next() {
		var cardID int64
		var r CardResult
		if err := rows.Scan(&cardID, &r.EventID, &r.Kind, &r.Author, &r.Text, &r.TaskID, &r.CreatedAt); err != nil {
			return nil, err
		}
		out[cardID] = r
	}
	return out, rows.Err()
}

// LatestCardRunStarted is the card's newest run_started event. A coding task's
// end must not act when a newer run (after a reassignment) has the card.
func (s *Store) LatestCardRunStarted(ctx context.Context, cardID int64) (CardEvent, error) {
	var e CardEvent
	err := s.pool.QueryRow(ctx, `
		SELECT id, card_id, kind, actor, character_id, from_column_id, to_column_id,
			from_assignee, to_assignee, task_id, run_id, note, payload, created_at
		FROM card_events WHERE card_id = $1 AND kind = 'run_started' ORDER BY id DESC LIMIT 1`, cardID).
		Scan(&e.ID, &e.CardID, &e.Kind, &e.Actor, &e.CharacterID, &e.FromColumnID, &e.ToColumnID,
			&e.FromAssignee, &e.ToAssignee, &e.TaskID, &e.RunID, &e.Note, &e.Payload, &e.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CardEvent{}, ErrNotFound
	}
	return e, err
}

// LatestCardEventForTask is the last event of a kind for one task.
func (s *Store) LatestCardEventForTask(ctx context.Context, taskID int64, kind string) (CardEvent, error) {
	var e CardEvent
	err := s.pool.QueryRow(ctx, `
		SELECT id, card_id, kind, actor, character_id, from_column_id, to_column_id,
			from_assignee, to_assignee, task_id, run_id, note, payload, created_at
		FROM card_events WHERE task_id = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`, taskID, kind).
		Scan(&e.ID, &e.CardID, &e.Kind, &e.Actor, &e.CharacterID, &e.FromColumnID, &e.ToColumnID,
			&e.FromAssignee, &e.ToAssignee, &e.TaskID, &e.RunID, &e.Note, &e.Payload, &e.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CardEvent{}, ErrNotFound
	}
	return e, err
}

// CardTasks is every coding task the card ever ran, oldest first.
func (s *Store) CardTasks(ctx context.Context, cardID int64) ([]CodeTask, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+codeTaskCols+` FROM code_tasks WHERE card_id = $1 ORDER BY id`, cardID)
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

// OpenCardTask is the card's open coding task, or ErrNotFound.
func (s *Store) OpenCardTask(ctx context.Context, cardID int64) (CodeTask, error) {
	return scanCodeTask(s.pool.QueryRow(ctx, `
		SELECT `+codeTaskCols+` FROM code_tasks WHERE card_id = $1 AND status = 'open' ORDER BY id DESC LIMIT 1`, cardID))
}

// CardsWithPendingApprovals is the set of live cards whose open coding task
// has a pending approval.
func (s *Store) CardsWithPendingApprovals(ctx context.Context, projectID int64) (map[int64]bool, error) {
	q := `
		SELECT DISTINCT c.id FROM cards c
		JOIN code_tasks t ON t.card_id = c.id AND t.status = 'open'
		JOIN code_approvals a ON a.task_id = t.id AND a.status = 'pending'
		WHERE c.deleted_at IS NULL`
	args := []any{}
	if projectID != 0 {
		q += ` AND c.project_id = $1`
		args = append(args, projectID)
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

const needsYouFrom = `
		FROM cards c
		JOIN board_columns col ON col.id = c.column_id
		WHERE c.deleted_at IS NULL AND col.deleted_at IS NULL
		  AND col.position > 0
		  AND col.position < (SELECT max(position) FROM board_columns bc WHERE bc.project_id = c.project_id AND bc.deleted_at IS NULL)
		  AND (col.gate OR c.state = 'stalled' OR EXISTS (
			SELECT 1 FROM code_tasks t
			JOIN code_approvals a ON a.task_id = t.id AND a.status = 'pending'
			WHERE t.card_id = c.id AND t.status = 'open'))`

// NeedsYou counts gate cards, stalled cards and cards waiting on an approval.
// projectID 0 counts every live project.
func (s *Store) NeedsYou(ctx context.Context, projectID int64) (int, error) {
	q := `SELECT count(*)` + needsYouFrom
	args := []any{}
	if projectID != 0 {
		q += ` AND c.project_id = $1`
		args = append(args, projectID)
	}
	var n int
	err := s.pool.QueryRow(ctx, q, args...).Scan(&n)
	return n, err
}

// ProjectNeeds is NeedsYou grouped by project (projects with no needs are
// absent from the map).
func (s *Store) ProjectNeeds(ctx context.Context) (map[int64]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT c.project_id, count(*)`+needsYouFrom+` GROUP BY c.project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
