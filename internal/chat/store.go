package chat

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Limits bounds the result sets the read paths return so a room's backlog or
// the room list never loads into a single unbounded response. The message-count
// fields bound Poll and Log; the room-count fields bound ListRooms.
type Limits struct {
	MaxPollBatch     int64 // cap on messages fetched per Poll before filtering
	LogLimitDefault  int64 // Log page size when the caller sends no limit
	LogLimitMax      int64 // hard cap on a Log page size
	ListRoomsDefault int64 // ListRooms page size when the caller sends no limit
	ListRoomsMax     int64 // hard cap on a ListRooms page size
}

// DefaultLimits returns the limits used when none are configured.
func DefaultLimits() Limits {
	return Limits{
		MaxPollBatch:     500,
		LogLimitDefault:  500,
		LogLimitMax:      1000,
		ListRoomsDefault: 100,
		ListRoomsMax:     1000,
	}
}

// Store persists rooms, participants, and messages on a *sql.DB (pgx stdlib).
type Store struct {
	db      *sql.DB
	limits  Limits
	metrics *Metrics
}

// NewStore creates a chat Store. metrics may be nil (store ops then run
// uninstrumented).
func NewStore(db *sql.DB, limits Limits, metrics *Metrics) *Store {
	return &Store{db: db, limits: limits, metrics: metrics}
}

// observe records the duration of a store operation and, on a real failure,
// increments the error counter. ErrNotFound and ErrRoomArchived are expected
// outcomes (they map to 404/409), not failures, so they are excluded. Call as
// a deferred statement with a named error return:
//
//	func (s *Store) Foo(...) (_ T, err error) { defer s.observe("foo", time.Now(), &err); ... }
func (s *Store) observe(op string, start time.Time, err *error) {
	if s.metrics == nil {
		return
	}
	s.metrics.StoreDuration.WithLabelValues(op).Observe(time.Since(start).Seconds())
	if e := *err; e != nil && !errors.Is(e, ErrNotFound) && !errors.Is(e, ErrRoomArchived) {
		s.metrics.StoreErrors.WithLabelValues(op).Inc()
	}
}

// CreateRoom inserts a new active room.
func (s *Store) CreateRoom(ctx context.Context, name, createdBy string) (_ Room, err error) {
	defer s.observe("create_room", time.Now(), &err)
	var rm Room
	err = s.db.QueryRowContext(ctx, `
		INSERT INTO chat_rooms (name, created_by)
		VALUES ($1, $2)
		RETURNING id, name, created_by, status, created_at, last_activity_at`,
		name, createdBy).Scan(&rm.ID, &rm.Name, &rm.CreatedBy, &rm.Status, &rm.CreatedAt, &rm.LastActivityAt)
	if err != nil {
		return Room{}, fmt.Errorf("create room: %w", err)
	}
	return rm, nil
}

// ListRooms returns a bounded page of rooms, newest first, optionally filtered
// by status. The order is a stable (created_at DESC, id DESC) keyset so paging
// is loss-free under concurrent inserts. after is an opaque cursor from a prior
// page's next ("" starts from the newest room); a malformed cursor yields
// ErrBadCursor. The page size is limit, clamped to Limits.ListRoomsMax and
// defaulting to Limits.ListRoomsDefault when limit <= 0. next is the cursor to
// pass as after for the following page, or "" when this page is the last one.
func (s *Store) ListRooms(ctx context.Context, status, after string, limit int64) (_ []Room, _ string, err error) {
	defer s.observe("list_rooms", time.Now(), &err)
	if limit <= 0 {
		limit = s.limits.ListRoomsDefault
	}
	if limit > s.limits.ListRoomsMax {
		limit = s.limits.ListRoomsMax
	}
	var ts time.Time
	var id string
	if after != "" {
		var err error
		ts, id, err = decodeRoomCursor(after)
		if err != nil {
			return nil, "", err
		}
	}
	// Each branch is a constant query string so the SQL is never built from
	// tainted input; only the bound args vary. The keyset clause selects rows
	// strictly older than the cursor on a (created_at, id) DESC tuple.
	const sel = `SELECT id, name, created_by, status, created_at, last_activity_at FROM chat_rooms`
	const order = ` ORDER BY created_at DESC, id DESC LIMIT `
	var q string
	var args []any
	switch {
	case status == "" && after == "":
		q = sel + order + "$1"
		args = []any{limit}
	case status != "" && after == "":
		q = sel + ` WHERE status = $1` + order + "$2"
		args = []any{status, limit}
	case status == "" && after != "":
		q = sel + ` WHERE (created_at, id) < ($1, $2)` + order + "$3"
		args = []any{ts, id, limit}
	default:
		q = sel + ` WHERE status = $1 AND (created_at, id) < ($2, $3)` + order + "$4"
		args = []any{status, ts, id, limit}
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", fmt.Errorf("list rooms: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Room
	for rows.Next() {
		var rm Room
		if err := rows.Scan(&rm.ID, &rm.Name, &rm.CreatedBy, &rm.Status, &rm.CreatedAt, &rm.LastActivityAt); err != nil {
			return nil, "", fmt.Errorf("scan room: %w", err)
		}
		out = append(out, rm)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("list rooms rows: %w", err)
	}
	var next string
	if int64(len(out)) == limit {
		next = encodeRoomCursor(out[len(out)-1])
	}
	return out, next, nil
}

// encodeRoomCursor packs a room's (created_at, id) into an opaque, URL-safe
// cursor. created_at is carried as Unix nanoseconds; Postgres timestamptz keeps
// microsecond precision, so the round-trip reproduces the stored instant.
func encodeRoomCursor(rm Room) string {
	raw := fmt.Sprintf("%d|%s", rm.CreatedAt.UnixNano(), rm.ID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeRoomCursor reverses encodeRoomCursor. Any malformed input yields
// ErrBadCursor so the handler can answer 400 rather than 500.
func decodeRoomCursor(cur string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(cur)
	if err != nil {
		return time.Time{}, "", ErrBadCursor
	}
	ts, id, ok := strings.Cut(string(b), "|")
	if !ok || id == "" {
		return time.Time{}, "", ErrBadCursor
	}
	nanos, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return time.Time{}, "", ErrBadCursor
	}
	return time.Unix(0, nanos).UTC(), id, nil
}

// GetRoom fetches a room by id. Returns ErrNotFound when missing.
func (s *Store) GetRoom(ctx context.Context, id string) (_ Room, err error) {
	defer s.observe("get_room", time.Now(), &err)
	var rm Room
	err = s.db.QueryRowContext(ctx, `
		SELECT id, name, created_by, status, created_at, last_activity_at FROM chat_rooms WHERE id = $1`,
		id).Scan(&rm.ID, &rm.Name, &rm.CreatedBy, &rm.Status, &rm.CreatedAt, &rm.LastActivityAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Room{}, ErrNotFound
	}
	if err != nil {
		return Room{}, fmt.Errorf("get room: %w", err)
	}
	return rm, nil
}

// ArchiveRoom flips an active room to archived and writes a system closure
// notice in the same transaction, mirroring ArchiveExpired so a deliberately
// closed room always ends its log with an explicit closure entry. The flip and
// the notice are atomic. Returns ErrNotFound when the room is missing or
// already archived (so a second close cannot append a duplicate notice).
func (s *Store) ArchiveRoom(ctx context.Context, id string) (err error) {
	defer s.observe("archive_room", time.Now(), &err)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("archive begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	tag, err := tx.ExecContext(ctx, `UPDATE chat_rooms SET status = 'archived' WHERE id = $1 AND status = 'active'`, id)
	if err != nil {
		return fmt.Errorf("archive room: %w", err)
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return fmt.Errorf("archive room rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chat_messages (room_id, kind, body)
		VALUES ($1, 'system', 'room closed by orchestrator')`, id); err != nil {
		return fmt.Errorf("archive notice: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("archive commit: %w", err)
	}
	if s.metrics != nil {
		s.metrics.Messages.WithLabelValues("system", "global").Inc()
	}
	return nil
}

// AddParticipant enrolls an agent in a room and returns it with a
// server-generated UUID id. Its read cursor starts at the room's current max
// message id, so it sees only messages from join onward. The INSERT is
// conditional on status='active' so a single statement both checks existence
// and rejects archived rooms, eliminating the TOCTOU of a separate GetRoom.
func (s *Store) AddParticipant(ctx context.Context, roomID, name, role string) (_ Participant, err error) {
	defer s.observe("add_participant", time.Now(), &err)
	var p Participant
	err = s.db.QueryRowContext(ctx, `
		INSERT INTO chat_participants (room_id, name, role, last_seen_id)
		SELECT $1, $2, $3, COALESCE((SELECT MAX(id) FROM chat_messages WHERE room_id = $1), 0)
		FROM chat_rooms WHERE id = $1 AND status = 'active'
		RETURNING id, room_id, name, role, joined_at, left_at, last_seen_id`,
		roomID, name, role).Scan(
		&p.ID, &p.RoomID, &p.Name, &p.Role, &p.JoinedAt, &p.LeftAt, &p.LastSeenID)
	if errors.Is(err, sql.ErrNoRows) {
		// Room missing or archived; distinguish by checking existence. A real
		// DB error on the disambiguation query must surface as a wrapped error
		// (-> 500 + error metric), not be masked as ErrNotFound (-> 404).
		var exists bool
		if e2 := s.db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM chat_rooms WHERE id = $1)`, roomID,
		).Scan(&exists); e2 != nil {
			return Participant{}, fmt.Errorf("add participant: disambiguate room: %w", e2)
		}
		if !exists {
			return Participant{}, ErrNotFound
		}
		return Participant{}, ErrRoomArchived
	}
	if err != nil {
		return Participant{}, fmt.Errorf("add participant: %w", err)
	}
	return p, nil
}

// GetParticipant fetches an active (not left) participant of a room by id.
func (s *Store) GetParticipant(ctx context.Context, roomID, participantID string) (_ Participant, err error) {
	defer s.observe("get_participant", time.Now(), &err)
	var p Participant
	err = s.db.QueryRowContext(ctx, `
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
func (s *Store) RemoveParticipant(ctx context.Context, roomID, participantID string) (err error) {
	defer s.observe("remove_participant", time.Now(), &err)
	tag, err := s.db.ExecContext(ctx, `
		UPDATE chat_participants SET left_at = NOW()
		WHERE id = $1 AND room_id = $2 AND left_at IS NULL`,
		participantID, roomID)
	if err != nil {
		return fmt.Errorf("remove participant: %w", err)
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return fmt.Errorf("remove participant rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListParticipants returns every participant of a room, join order.
func (s *Store) ListParticipants(ctx context.Context, roomID string) (_ []Participant, err error) {
	defer s.observe("list_participants", time.Now(), &err)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, room_id, name, role, joined_at, left_at, last_seen_id
		FROM chat_participants WHERE room_id = $1 ORDER BY joined_at`, roomID)
	if err != nil {
		return nil, fmt.Errorf("list participants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Participant
	for rows.Next() {
		var p Participant
		if err := rows.Scan(&p.ID, &p.RoomID, &p.Name, &p.Role, &p.JoinedAt, &p.LeftAt, &p.LastSeenID); err != nil {
			return nil, fmt.Errorf("scan participant: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list participants rows: %w", err)
	}
	return out, nil
}

// AddMessage appends a message to a room. The author must be an active
// participant of the room; the author's display name is denormalized onto the
// row. Archived rooms are rejected atomically inside the INSERT CTE so there
// is no TOCTOU window between the status check and the write (mirrors the same
// pattern used in AddParticipant).
func (s *Store) AddMessage(ctx context.Context, roomID, authorID string, target *string, kind, body string) (_ Message, err error) {
	defer s.observe("add_message", time.Now(), &err)
	var m Message
	err = s.db.QueryRowContext(ctx, `
		WITH ins AS (
			INSERT INTO chat_messages (room_id, author_id, author_name, target_id, kind, body)
			SELECT $1, p.id, p.name, $3, $4, $5
			FROM chat_participants p
			JOIN chat_rooms r ON r.id = p.room_id
			WHERE p.id = $2 AND p.room_id = $1 AND p.left_at IS NULL
			  AND r.status = 'active'
			  AND ($3::uuid IS NULL OR EXISTS (
			    SELECT 1 FROM chat_participants t
			    WHERE t.id = $3 AND t.room_id = $1 AND t.left_at IS NULL))
			RETURNING id, room_id, author_id, author_name, target_id, kind, body, created_at
		), bump AS (
			UPDATE chat_rooms SET last_activity_at = ins.created_at
			FROM ins WHERE chat_rooms.id = ins.room_id
		)
		SELECT id, room_id, author_id, author_name, target_id, kind, body, created_at FROM ins`,
		roomID, authorID, target, kind, body).Scan(
		&m.ID, &m.RoomID, &m.AuthorID, &m.AuthorName, &m.TargetID, &m.Kind, &m.Body, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		// Disambiguate: archived room vs missing/inactive participant. A real DB
		// error on the disambiguation query surfaces as a wrapped error (500),
		// not masked as ErrNotFound (404).
		var exists bool
		if e2 := s.db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM chat_rooms WHERE id = $1)`, roomID,
		).Scan(&exists); e2 != nil {
			return Message{}, fmt.Errorf("add message: disambiguate room: %w", e2)
		}
		if !exists {
			return Message{}, ErrNotFound
		}
		var archived bool
		if e2 := s.db.QueryRowContext(ctx,
			`SELECT status = 'archived' FROM chat_rooms WHERE id = $1`, roomID,
		).Scan(&archived); e2 != nil {
			return Message{}, fmt.Errorf("add message: check archived: %w", e2)
		}
		if archived {
			return Message{}, ErrRoomArchived
		}
		return Message{}, ErrNotFound // participant not active or target invalid
	}
	if err != nil {
		return Message{}, fmt.Errorf("add message: %w", err)
	}
	return m, nil
}

// Poll returns the messages visible to the participant with id greater than
// the participant's read cursor, advances the cursor to the max fetched id,
// and returns the room status plus hasMore. A FOR UPDATE row lock on the
// participant row serializes concurrent polls, preventing cursor overwrites
// and duplicate delivery. The cursor advances past global messages the
// participant filtered out so they are not re-scanned.
//
// The batch is capped at Limits.MaxPollBatch raw messages, applied as a SQL
// LIMIT before filterVisible. hasMore is true when the cap was reached, so a
// caller drains the rest by polling again immediately. A capped page may
// return fewer than the cap visible messages while still advancing the cursor.
func (s *Store) Poll(ctx context.Context, roomID, participantID string) (_ []Message, _ string, _ bool, err error) {
	defer s.observe("poll", time.Now(), &err)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", false, fmt.Errorf("poll begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Lock the participant row and read the room status in a single query so
	// the returned room_status and the subsequent message snapshot come from
	// the same consistent read (fixes toctou and eliminates the extra GetRoom
	// round-trip on the hot poll path).
	var cursor int64
	var roomStatus string
	err = tx.QueryRowContext(ctx, `
		SELECT p.last_seen_id, r.status
		FROM chat_participants p
		JOIN chat_rooms r ON r.id = p.room_id
		WHERE p.id = $1 AND p.room_id = $2 AND p.left_at IS NULL
		FOR UPDATE OF p`,
		participantID, roomID).Scan(&cursor, &roomStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, ErrNotFound
	}
	if err != nil {
		return nil, "", false, fmt.Errorf("poll cursor: %w", err)
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT id, room_id, author_id, author_name, target_id, kind, body, created_at
		FROM chat_messages WHERE room_id = $1 AND id > $2 ORDER BY id LIMIT $3`,
		roomID, cursor, s.limits.MaxPollBatch)
	if err != nil {
		return nil, "", false, fmt.Errorf("poll messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var all []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.RoomID, &m.AuthorID, &m.AuthorName, &m.TargetID, &m.Kind, &m.Body, &m.CreatedAt); err != nil {
			return nil, "", false, fmt.Errorf("scan message: %w", err)
		}
		all = append(all, m)
	}
	if err := rows.Err(); err != nil {
		return nil, "", false, fmt.Errorf("poll rows: %w", err)
	}

	newCursor := cursor
	if n := len(all); n > 0 {
		newCursor = all[n-1].ID
	}
	if newCursor != cursor {
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_participants SET last_seen_id = $3
			WHERE id = $1 AND room_id = $2 AND left_at IS NULL`,
			participantID, roomID, newCursor); err != nil {
			return nil, "", false, fmt.Errorf("advance cursor: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, "", false, fmt.Errorf("poll commit: %w", err)
	}
	hasMore := int64(len(all)) == s.limits.MaxPollBatch
	return filterVisible(all, participantID), roomStatus, hasMore, nil
}

// ArchiveExpired archives active rooms that have gone idle: those whose
// last activity is older than ttl. When maxAge > 0 it also archives any room
// older than maxAge from creation regardless of activity, an absolute safety
// cap against rooms kept alive by a stuck poller. Writes a system notice into
// each and returns the count archived. The archive and all notices are written
// in a single CTE statement (no per-room loop) to minimise lock-hold time.
func (s *Store) ArchiveExpired(ctx context.Context, ttl, maxAge time.Duration) (_ int, err error) {
	defer s.observe("archive_expired", time.Now(), &err)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("ttl begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// One statement: archive matching rooms and insert a system notice for each
	// in a single CTE so there are no per-room round-trips inside the txn.
	rows, err := tx.QueryContext(ctx, `
		WITH arch AS (
			UPDATE chat_rooms SET status = 'archived'
			WHERE status = 'active'
			  AND (last_activity_at < NOW() - make_interval(secs => $1)
			       OR ($2 > 0 AND created_at < NOW() - make_interval(secs => $2)))
			RETURNING id
		)
		INSERT INTO chat_messages (room_id, kind, body)
		SELECT id, 'system', 'room auto-archived after inactivity' FROM arch
		RETURNING room_id`, ttl.Seconds(), maxAge.Seconds())
	if err != nil {
		return 0, fmt.Errorf("ttl archive: %w", err)
	}
	var n int
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("ttl scan: %w", err)
		}
		n++
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("ttl rows: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("ttl commit: %w", err)
	}
	if s.metrics != nil && n > 0 {
		s.metrics.Messages.WithLabelValues("system", "global").Add(float64(n))
	}
	return n, nil
}

// PurgeArchived permanently deletes archived rooms whose last activity is
// older than retention, bounding the unbounded growth of accumulated archived
// rooms. Archived rooms never see new activity, so last_activity_at is a stable
// proxy for "archived this long ago". ON DELETE CASCADE removes each room's
// participants and messages. retention <= 0 disables purging. Returns the
// number of rooms deleted. The (status, last_activity_at) index serves the
// predicate.
func (s *Store) PurgeArchived(ctx context.Context, retention time.Duration) (_ int, err error) {
	defer s.observe("purge_archived", time.Now(), &err)
	if retention <= 0 {
		return 0, nil
	}
	tag, err := s.db.ExecContext(ctx, `
		DELETE FROM chat_rooms
		WHERE status = 'archived'
		  AND last_activity_at < NOW() - make_interval(secs => $1)`, retention.Seconds())
	if err != nil {
		return 0, fmt.Errorf("purge archived: %w", err)
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("purge archived rows affected: %w", err)
	}
	return int(n), nil
}

// CountActiveRooms returns the number of rooms currently in the active state.
func (s *Store) CountActiveRooms(ctx context.Context) (_ int, err error) {
	defer s.observe("count_active_rooms", time.Now(), &err)
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_rooms WHERE status = 'active'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count active rooms: %w", err)
	}
	return n, nil
}

// Log returns a bounded page of a room's messages in id order, without
// advancing any cursor. Used for review. Only messages with id greater than
// after are returned (after <= 0 starts from the beginning). The page size is
// limit, clamped to Limits.LogLimitMax, defaulting to Limits.LogLimitDefault
// when limit <= 0. next is the id to pass as after to fetch the following
// page, or 0 when this page is the last one.
func (s *Store) Log(ctx context.Context, roomID string, after, limit int64) (_ []Message, _ int64, err error) {
	defer s.observe("log", time.Now(), &err)
	if _, err := s.GetRoom(ctx, roomID); err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = s.limits.LogLimitDefault
	}
	if limit > s.limits.LogLimitMax {
		limit = s.limits.LogLimitMax
	}
	if after < 0 {
		after = 0
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, room_id, author_id, author_name, target_id, kind, body, created_at
		FROM chat_messages WHERE room_id = $1 AND id > $2 ORDER BY id LIMIT $3`,
		roomID, after, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("log messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.RoomID, &m.AuthorID, &m.AuthorName, &m.TargetID, &m.Kind, &m.Body, &m.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("log rows: %w", err)
	}
	var next int64
	if int64(len(out)) == limit {
		next = out[len(out)-1].ID
	}
	return out, next, nil
}

// UpsertHandoff inserts a new handoff or, when handoff_key already exists,
// overwrites it in place (latest wins) - project/repo/kind/body/created_by are
// replaced and updated_at is bumped to NOW(), while id and created_at are kept
// from the original row.
func (s *Store) UpsertHandoff(ctx context.Context, key, project, repo, kind, createdBy, body string) (_ Handoff, err error) {
	defer s.observe("upsert_handoff", time.Now(), &err)
	var repoArg, kindArg sql.NullString
	if repo != "" {
		repoArg = sql.NullString{String: repo, Valid: true}
	}
	if kind != "" {
		kindArg = sql.NullString{String: kind, Valid: true}
	}
	var h Handoff
	var repoOut, kindOut sql.NullString
	err = s.db.QueryRowContext(ctx, `
		INSERT INTO chat_handoffs (handoff_key, project, repo, kind, created_by, body)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (handoff_key) DO UPDATE SET
			project = EXCLUDED.project,
			repo = EXCLUDED.repo,
			kind = EXCLUDED.kind,
			created_by = EXCLUDED.created_by,
			body = EXCLUDED.body,
			updated_at = NOW()
		RETURNING id, handoff_key, project, repo, kind, created_by, body, created_at, updated_at`,
		key, project, repoArg, kindArg, createdBy, body).Scan(
		&h.ID, &h.HandoffKey, &h.Project, &repoOut, &kindOut, &h.CreatedBy, &h.Body, &h.CreatedAt, &h.UpdatedAt)
	if err != nil {
		return Handoff{}, fmt.Errorf("upsert handoff: %w", err)
	}
	h.Repo = repoOut.String
	h.Kind = kindOut.String
	return h, nil
}

// GetHandoff fetches a handoff by its handoff_key. Returns ErrNotFound when
// missing.
func (s *Store) GetHandoff(ctx context.Context, key string) (_ Handoff, err error) {
	defer s.observe("get_handoff", time.Now(), &err)
	var h Handoff
	var repoOut, kindOut sql.NullString
	err = s.db.QueryRowContext(ctx, `
		SELECT id, handoff_key, project, repo, kind, created_by, body, created_at, updated_at
		FROM chat_handoffs WHERE handoff_key = $1`,
		key).Scan(&h.ID, &h.HandoffKey, &h.Project, &repoOut, &kindOut, &h.CreatedBy, &h.Body, &h.CreatedAt, &h.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Handoff{}, ErrNotFound
	}
	if err != nil {
		return Handoff{}, fmt.Errorf("get handoff: %w", err)
	}
	h.Repo = repoOut.String
	h.Kind = kindOut.String
	return h, nil
}

// ListHandoffs returns every handoff for project, newest updated_at first.
// repo, when non-empty, filters to that repo only.
func (s *Store) ListHandoffs(ctx context.Context, project, repo string) (_ []Handoff, err error) {
	defer s.observe("list_handoffs", time.Now(), &err)
	const sel = `SELECT id, handoff_key, project, repo, kind, created_by, body, created_at, updated_at
		FROM chat_handoffs`
	const order = ` ORDER BY updated_at DESC`
	var q string
	var args []any
	if repo == "" {
		q = sel + ` WHERE project = $1` + order
		args = []any{project}
	} else {
		q = sel + ` WHERE project = $1 AND repo = $2` + order
		args = []any{project, repo}
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list handoffs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Handoff
	for rows.Next() {
		var h Handoff
		var repoOut, kindOut sql.NullString
		if err := rows.Scan(&h.ID, &h.HandoffKey, &h.Project, &repoOut, &kindOut, &h.CreatedBy, &h.Body, &h.CreatedAt, &h.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan handoff: %w", err)
		}
		h.Repo = repoOut.String
		h.Kind = kindOut.String
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list handoffs rows: %w", err)
	}
	return out, nil
}

// DeleteHandoff removes a handoff by its handoff_key. Idempotent: deleting an
// already-absent key is not an error.
func (s *Store) DeleteHandoff(ctx context.Context, key string) (err error) {
	defer s.observe("delete_handoff", time.Now(), &err)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM chat_handoffs WHERE handoff_key = $1`, key); err != nil {
		return fmt.Errorf("delete handoff: %w", err)
	}
	return nil
}
