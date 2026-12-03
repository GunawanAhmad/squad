package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Room is a group conversation: a social room's members plus the user, or a
// project's members. It owns one conversation per member (and `me` for the
// transcript), so every per-character query keeps its isolation.
type Room struct {
	ID        string
	Name      string
	Kind      string // social | project
	Members   []string
	Session   int // bumped by NewRoomSession
	CreatedAt time.Time
}

// Room kinds. A social room needs two characters; a project room one.
const (
	RoomSocial  = "social"
	RoomProject = "project"
)

// ErrTooFewMembers is returned by RemoveRoomMember when removing the character
// would take the room under its minimum.
var ErrTooFewMembers = errors.New("store: too few members")

// ConversationID is the conversation a participant sees the room's current
// session through. Session 0 keeps the original id, so rooms made before
// sessions keep their history. The id stays within conversationIDRe.
func (r Room) ConversationID(participant string) string {
	if r.Session == 0 {
		return "room:" + r.ID + ":" + participant
	}
	return fmt.Sprintf("room:%s:%d:%s", r.ID, r.Session, participant)
}

// CreateRoom stores a room and one conversation per member plus the user's
// transcript, all in one transaction. The caller validates the members.
func (s *Store) CreateRoom(ctx context.Context, name, kind string, members []string) (Room, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	r, err := createRoom(ctx, tx, name, kind, members)
	if err != nil {
		return Room{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Room{}, err
	}
	return r, nil
}

// createRoom inserts the room, its membership rows and one conversation per
// member plus the user's transcript, in the caller's transaction.
func createRoom(ctx context.Context, tx pgx.Tx, name, kind string, members []string) (Room, error) {
	r := Room{Name: name, Kind: kind, Members: append([]string(nil), members...)}
	for i := 0; i < 8; i++ {
		id, err := newRoomID()
		if err != nil {
			return Room{}, err
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO rooms (id, name, kind) VALUES ($1, $2, $3)
			ON CONFLICT (id) DO NOTHING
			RETURNING id, created_at`, id, name, kind).Scan(&r.ID, &r.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // id collision: draw again
		}
		if err != nil {
			return Room{}, err
		}
		break
	}
	if r.ID == "" {
		return Room{}, errors.New("room: could not allocate an id")
	}

	for _, m := range r.Members {
		if _, err := tx.Exec(ctx, `
			INSERT INTO room_members (room_id, character_id, joined_at) VALUES ($1, $2, $3)`,
			r.ID, m, r.CreatedAt); err != nil {
			return Room{}, fmt.Errorf("room member %s: %w", m, err)
		}
	}
	if err := createRoomConversations(ctx, tx, r); err != nil {
		return Room{}, err
	}
	return r, nil
}

// AddRoomMember invites a character: from now on it hears the room through a
// copy for the current session, empty unless it had one already. An already
// current member is a no-op.
func (s *Store) AddRoomMember(ctx context.Context, roomID, characterID string) (Room, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockRoom(ctx, tx, roomID); err != nil {
		return Room{}, err
	}
	r, err := scanRoom(tx.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms WHERE id = $1 AND deleted_at IS NULL`, roomID))
	if err != nil {
		return Room{}, err
	}
	if slices.Contains(r.Members, characterID) {
		return r, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO room_members (room_id, character_id) VALUES ($1, $2)`, roomID, characterID); err != nil {
		return Room{}, err
	}
	// Re-inviting in the same session finds the old copy and keeps it.
	if _, err := tx.Exec(ctx, `
		INSERT INTO conversations (id, character_id, room_id) VALUES ($1, $2, $3)
		ON CONFLICT (id) DO NOTHING`, r.ConversationID(characterID), characterID, roomID); err != nil {
		return Room{}, fmt.Errorf("room conversation for %s: %w", characterID, err)
	}
	r, err = scanRoom(tx.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms WHERE id = $1 AND deleted_at IS NULL`, roomID))
	if err != nil {
		return Room{}, err
	}
	return r, tx.Commit(ctx)
}

// RemoveRoomMember marks a current member as left: nothing is deleted, so it
// keeps what it heard. Refused when the room would go under its minimum.
func (s *Store) RemoveRoomMember(ctx context.Context, roomID, characterID string) (Room, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockRoom(ctx, tx, roomID); err != nil {
		return Room{}, err
	}
	r, err := scanRoom(tx.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms WHERE id = $1 AND deleted_at IS NULL`, roomID))
	if err != nil {
		return Room{}, err
	}
	if !slices.Contains(r.Members, characterID) {
		return Room{}, ErrNotFound
	}
	minimum := 2
	if r.Kind == RoomProject {
		minimum = 1
	}
	if len(r.Members)-1 < minimum {
		return Room{}, ErrTooFewMembers
	}
	if _, err := tx.Exec(ctx, `
		UPDATE room_members SET left_at = now()
		WHERE room_id = $1 AND character_id = $2 AND left_at IS NULL`, roomID, characterID); err != nil {
		return Room{}, err
	}
	r, err = scanRoom(tx.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms WHERE id = $1 AND deleted_at IS NULL`, roomID))
	if err != nil {
		return Room{}, err
	}
	return r, tx.Commit(ctx)
}

// lockRoom takes the room row for the rest of the transaction, so two member
// changes cannot both see the same member list.
func lockRoom(ctx context.Context, tx pgx.Tx, id string) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM rooms WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// NewRoomSession starts the room over: the session number goes up and every
// current member gets an empty copy. Old sessions stay stored, so each
// character still remembers them the way it remembers an old 1:1 chat.
func (s *Store) NewRoomSession(ctx context.Context, id string) (Room, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Room{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	r, err := scanRoom(tx.QueryRow(ctx, `UPDATE rooms SET session = session + 1 WHERE id = $1 AND deleted_at IS NULL RETURNING `+roomCols, id))
	if err != nil {
		return Room{}, err
	}
	if err := createRoomConversations(ctx, tx, r); err != nil {
		return Room{}, err
	}
	return r, tx.Commit(ctx)
}

// createRoomConversations makes one conversation per current member plus the
// user's transcript for the room's current session.
func createRoomConversations(ctx context.Context, tx pgx.Tx, r Room) error {
	for _, p := range append(append([]string(nil), r.Members...), UserSpeaker) {
		if _, err := tx.Exec(ctx, `
			INSERT INTO conversations (id, character_id, room_id) VALUES ($1, $2, $3)`,
			r.ConversationID(p), p, r.ID); err != nil {
			return fmt.Errorf("room conversation for %s: %w", p, err)
		}
	}
	return nil
}

func newRoomID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("crypto/rand: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// roomCols reads a room with its current members, in join order (a new room's
// first member answers first).
const roomCols = `id, name, kind, session, created_at,
	(SELECT COALESCE(array_agg(rm.character_id ORDER BY rm.joined_at, rm.id), '{}')
	 FROM room_members rm WHERE rm.room_id = rooms.id AND rm.left_at IS NULL) AS members`

func scanRoom(row pgx.Row) (Room, error) {
	var r Room
	err := row.Scan(&r.ID, &r.Name, &r.Kind, &r.Session, &r.CreatedAt, &r.Members)
	if errors.Is(err, pgx.ErrNoRows) {
		return Room{}, ErrNotFound
	}
	return r, err
}

// GetRoom returns one room, ErrNotFound when it does not exist.
func (s *Store) GetRoom(ctx context.Context, id string) (Room, error) {
	return scanRoom(s.pool.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms WHERE id = $1 AND deleted_at IS NULL`, id))
}

// RenameRoom changes a live room's name; the caller validates it.
func (s *Store) RenameRoom(ctx context.Context, id, name string) (Room, error) {
	return scanRoom(s.pool.QueryRow(ctx, `UPDATE rooms SET name = $2 WHERE id = $1 AND deleted_at IS NULL RETURNING `+roomCols, id, name))
}

// DeleteRoom hides a room. Every member keeps its copies, so the characters
// still remember what was said there.
func (s *Store) DeleteRoom(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE rooms SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL`, id)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

// ListRooms returns every live room of one kind, newest first. "" lists every
// kind.
func (s *Store) ListRooms(ctx context.Context, kind string) ([]Room, error) {
	q := `SELECT ` + roomCols + ` FROM rooms WHERE deleted_at IS NULL`
	var args []any
	if kind != "" {
		args = append(args, kind)
		q += ` AND kind = $1`
	}
	q += ` ORDER BY created_at DESC, id DESC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		r, err := scanRoom(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
