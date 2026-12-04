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

// StarterSpec is a shipped starter character, ready to store.
type StarterSpec struct {
	ID   string
	Spec json.RawMessage
}

// ImportStarters is the one-time move off the old agent installs: while the table
// installed_agents exists, it stores every starter whose id is not already in
// characters (deleted ones count), then drops the table, all in one
// transaction. Only this schema's table counts. Once the table is gone it does nothing.
func (s *Store) ImportStarters(ctx context.Context, starters []StarterSpec) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass(current_schema() || '.installed_agents') IS NOT NULL`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	for _, st := range starters {
		if _, err := tx.Exec(ctx, `INSERT INTO characters (id, spec) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, st.ID, st.Spec); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DROP TABLE installed_agents`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
