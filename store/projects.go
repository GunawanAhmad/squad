package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Project is an office project: a room plus an optional folder where its
// coders work. Name is the room's name (one source of truth); an empty Path
// means no folder.
type Project struct {
	ID          int64
	RoomID      string
	Name        string
	Path        string
	IsGit       bool
	DefaultMode string // direct | isolated
	AutoApprove bool   // auto mode: tasks run commands without asking
	CreatedAt   time.Time
}

const projectCols = `p.id, p.room_id, r.name, COALESCE(p.path, ''), p.is_git, p.default_mode, p.auto_approve, p.created_at`

const projectFrom = `projects p JOIN rooms r ON r.id = p.room_id`

func scanProject(row pgx.Row) (Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.RoomID, &p.Name, &p.Path, &p.IsGit, &p.DefaultMode, &p.AutoApprove, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	return p, err
}

// CreateProject stores a project and its room, with one membership row and one
// conversation per member, in one transaction. The same live folder twice is
// ErrDuplicate.
func (s *Store) CreateProject(ctx context.Context, p Project, members []string) (Project, error) {
	if p.DefaultMode == "" {
		p.DefaultMode = "direct"
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Project{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	room, err := createRoom(ctx, tx, p.Name, RoomProject, members)
	if err != nil {
		return Project{}, err
	}
	var path *string
	if p.Path != "" {
		path = &p.Path
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO projects (room_id, path, is_git, default_mode) VALUES ($1, $2, $3, $4)
		RETURNING id, created_at`, room.ID, path, p.IsGit, p.DefaultMode).Scan(&p.ID, &p.CreatedAt)
	if uniqueViolation(err) {
		return Project{}, ErrDuplicate
	}
	if err != nil {
		return Project{}, err
	}
	p.RoomID, p.Name = room.ID, room.Name
	if err := createBoard(ctx, tx, p.ID); err != nil {
		return Project{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Project{}, err
	}
	return p, nil
}

// GetProject is one live project.
func (s *Store) GetProject(ctx context.Context, id int64) (Project, error) {
	return scanProject(s.pool.QueryRow(ctx, `SELECT `+projectCols+` FROM `+projectFrom+` WHERE p.id = $1 AND p.deleted_at IS NULL`, id))
}

// ProjectByRoom is the live project that owns a room.
func (s *Store) ProjectByRoom(ctx context.Context, roomID string) (Project, error) {
	return scanProject(s.pool.QueryRow(ctx, `SELECT `+projectCols+` FROM `+projectFrom+` WHERE p.room_id = $1 AND p.deleted_at IS NULL`, roomID))
}

// Projects lists the live projects, newest first.
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectCols+` FROM `+projectFrom+` WHERE p.deleted_at IS NULL ORDER BY p.created_at DESC, p.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RenameProject renames the project's room: the name lives there.
func (s *Store) RenameProject(ctx context.Context, id int64, name string) (Project, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Project{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE rooms SET name = $2
		WHERE id = (SELECT room_id FROM projects WHERE id = $1 AND deleted_at IS NULL)
		  AND deleted_at IS NULL`, id, name)
	if err != nil {
		return Project{}, err
	}
	if tag.RowsAffected() == 0 {
		return Project{}, ErrNotFound
	}
	p, err := scanProject(tx.QueryRow(ctx, `SELECT `+projectCols+` FROM `+projectFrom+` WHERE p.id = $1 AND p.deleted_at IS NULL`, id))
	if err != nil {
		return Project{}, err
	}
	return p, tx.Commit(ctx)
}

// SetProjectAuto turns the project's auto mode on or off.
func (s *Store) SetProjectAuto(ctx context.Context, id int64, on bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE projects SET auto_approve = $2 WHERE id = $1 AND deleted_at IS NULL`, id, on)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// DeleteProject soft-deletes the project and its room. Tasks are the caller's
// business (the API closes them first); every member keeps its copies.
func (s *Store) DeleteProject(ctx context.Context, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var roomID string
	err = tx.QueryRow(ctx, `UPDATE projects SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL RETURNING room_id`, id).Scan(&roomID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE rooms SET deleted_at = now() WHERE id = $1`, roomID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ProjectTasks lists a project's tasks, open ones first, then newest.
func (s *Store) ProjectTasks(ctx context.Context, projectID int64) ([]CodeTask, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+codeTaskCols+` FROM code_tasks WHERE project_id = $1
		ORDER BY (status = 'open') DESC, id DESC`, projectID)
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

// OpenProjectTask is the coder's open task in the project, or ErrNotFound.
func (s *Store) OpenProjectTask(ctx context.Context, projectID int64, characterID string) (CodeTask, error) {
	return scanCodeTask(s.pool.QueryRow(ctx, `
		SELECT `+codeTaskCols+` FROM code_tasks
		WHERE project_id = $1 AND character_id = $2 AND status = 'open'`, projectID, characterID))
}

// ClaimNewCodeTasks marks every open task that has not started yet as started
// and returns it. The UPDATE is the claim: two project-chat messages close
// together cannot both start the same task.
func (s *Store) ClaimNewCodeTasks(ctx context.Context, projectID int64) ([]CodeTask, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE code_tasks SET started_at = now()
		WHERE project_id = $1 AND status = 'open' AND started_at IS NULL
		RETURNING `+codeTaskCols, projectID)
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
