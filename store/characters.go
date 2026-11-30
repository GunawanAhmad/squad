package store

import (
	"context"
	"encoding/json"
	"errors"
)

// ErrCharacterExists is returned when a character id is already stored.
var ErrCharacterExists = errors.New("character id already exists")

// Characters returns the specs of live characters made in the app, oldest first.
func (s *Store) Characters(ctx context.Context) ([]json.RawMessage, error) {
	rows, err := s.pool.Query(ctx, `SELECT spec FROM characters WHERE deleted_at IS NULL ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var specs []json.RawMessage
	for rows.Next() {
		var spec json.RawMessage
		if err := rows.Scan(&spec); err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	return specs, rows.Err()
}

// RetiredCharacterIDs are the ids of deleted characters. They stay taken: a new
// character with an old id would inherit the old one's memory.
func (s *Store) RetiredCharacterIDs(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM characters WHERE deleted_at IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AddCharacter stores one character's spec under its id.
func (s *Store) AddCharacter(ctx context.Context, id string, spec json.RawMessage) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO characters (id, spec) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, id, spec)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCharacterExists
	}
	return nil
}

// UpdateCharacter replaces a live character's spec, ErrNotFound if there is none.
func (s *Store) UpdateCharacter(ctx context.Context, id string, spec json.RawMessage) error {
	tag, err := s.pool.Exec(ctx, `UPDATE characters SET spec = $2 WHERE id = $1 AND deleted_at IS NULL`, id, spec)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

// DeleteCharacter hides a character. Its chats and facts stay stored, out of reach.
func (s *Store) DeleteCharacter(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE characters SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL`, id)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

// InstalledAgents returns the ids of the marketplace agents that are installed.
func (s *Store) InstalledAgents(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM installed_agents ORDER BY installed_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SetAgentInstalled records a marketplace install or uninstall. Both are
// idempotent, and neither touches the agent's chats or memory.
func (s *Store) SetAgentInstalled(ctx context.Context, id string, installed bool) error {
	q := `DELETE FROM installed_agents WHERE id = $1`
	if installed {
		q = `INSERT INTO installed_agents (id) VALUES ($1) ON CONFLICT (id) DO NOTHING`
	}
	_, err := s.pool.Exec(ctx, q, id)
	return err
}
