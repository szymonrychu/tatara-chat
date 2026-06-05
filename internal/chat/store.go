package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Store persists rooms, participants, and messages on a *sql.DB (pgx stdlib).
type Store struct {
	db *sql.DB
}

// NewStore creates a chat Store.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// CreateRoom inserts a new active room.
func (s *Store) CreateRoom(ctx context.Context, name, createdBy string) (Room, error) {
	var rm Room
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO chat_rooms (name, created_by)
		VALUES ($1, $2)
		RETURNING id, name, created_by, status, created_at`,
		name, createdBy).Scan(&rm.ID, &rm.Name, &rm.CreatedBy, &rm.Status, &rm.CreatedAt)
	if err != nil {
		return Room{}, fmt.Errorf("create room: %w", err)
	}
	return rm, nil
}

// ListRooms returns rooms, optionally filtered by status, newest first.
func (s *Store) ListRooms(ctx context.Context, status string) ([]Room, error) {
	q := `SELECT id, name, created_by, status, created_at FROM chat_rooms`
	var args []any
	if status != "" {
		q += ` WHERE status = $1`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list rooms: %w", err)
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		var rm Room
		if err := rows.Scan(&rm.ID, &rm.Name, &rm.CreatedBy, &rm.Status, &rm.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan room: %w", err)
		}
		out = append(out, rm)
	}
	return out, rows.Err()
}

// GetRoom fetches a room by id. Returns ErrNotFound when missing.
func (s *Store) GetRoom(ctx context.Context, id string) (Room, error) {
	var rm Room
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, created_by, status, created_at FROM chat_rooms WHERE id = $1`,
		id).Scan(&rm.ID, &rm.Name, &rm.CreatedBy, &rm.Status, &rm.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Room{}, ErrNotFound
	}
	if err != nil {
		return Room{}, fmt.Errorf("get room: %w", err)
	}
	return rm, nil
}

// ArchiveRoom sets a room's status to archived. Returns ErrNotFound when missing.
func (s *Store) ArchiveRoom(ctx context.Context, id string) error {
	tag, err := s.db.ExecContext(ctx, `UPDATE chat_rooms SET status = 'archived' WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("archive room: %w", err)
	}
	n, _ := tag.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AddParticipant enrolls an agent in a room and returns it with a
// server-generated UUID id. Its read cursor starts at the room's current max
// message id, so it sees only messages from join onward.
func (s *Store) AddParticipant(ctx context.Context, roomID, name, role string) (Participant, error) {
	if _, err := s.GetRoom(ctx, roomID); err != nil {
		return Participant{}, err
	}
	var p Participant
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO chat_participants (room_id, name, role, last_seen_id)
		VALUES ($1, $2, $3, COALESCE((SELECT MAX(id) FROM chat_messages WHERE room_id = $1), 0))
		RETURNING id, room_id, name, role, joined_at, left_at, last_seen_id`,
		roomID, name, role).Scan(
		&p.ID, &p.RoomID, &p.Name, &p.Role, &p.JoinedAt, &p.LeftAt, &p.LastSeenID)
	if err != nil {
		return Participant{}, fmt.Errorf("add participant: %w", err)
	}
	return p, nil
}

// GetParticipant fetches an active (not left) participant of a room by id.
func (s *Store) GetParticipant(ctx context.Context, roomID, participantID string) (Participant, error) {
	var p Participant
	err := s.db.QueryRowContext(ctx, `
		SELECT id, room_id, name, role, joined_at, left_at, last_seen_id
		FROM chat_participants
		WHERE id = $1 AND room_id = $2 AND left_at IS NULL`,
		participantID, roomID).Scan(
		&p.ID, &p.RoomID, &p.Name, &p.Role, &p.JoinedAt, &p.LeftAt, &p.LastSeenID)
	if errors.Is(err, sql.ErrNoRows) {
		return Participant{}, ErrNotFound
	}
	if err != nil {
		return Participant{}, fmt.Errorf("get participant: %w", err)
	}
	return p, nil
}

// RemoveParticipant marks an active participant as left.
func (s *Store) RemoveParticipant(ctx context.Context, roomID, participantID string) error {
	tag, err := s.db.ExecContext(ctx, `
		UPDATE chat_participants SET left_at = NOW()
		WHERE id = $1 AND room_id = $2 AND left_at IS NULL`,
		participantID, roomID)
	if err != nil {
		return fmt.Errorf("remove participant: %w", err)
	}
	n, _ := tag.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListParticipants returns every participant of a room, join order.
func (s *Store) ListParticipants(ctx context.Context, roomID string) ([]Participant, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, room_id, name, role, joined_at, left_at, last_seen_id
		FROM chat_participants WHERE room_id = $1 ORDER BY joined_at`, roomID)
	if err != nil {
		return nil, fmt.Errorf("list participants: %w", err)
	}
	defer rows.Close()
	var out []Participant
	for rows.Next() {
		var p Participant
		if err := rows.Scan(&p.ID, &p.RoomID, &p.Name, &p.Role, &p.JoinedAt, &p.LeftAt, &p.LastSeenID); err != nil {
			return nil, fmt.Errorf("scan participant: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
