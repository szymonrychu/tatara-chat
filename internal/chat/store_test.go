//go:build integration

package chat_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/chat"
)

func TestRoomLifecycle(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	rm, err := s.CreateRoom(ctx, "stream-x", "orchestrator")
	require.NoError(t, err)
	require.NotEmpty(t, rm.ID)
	require.Equal(t, "active", rm.Status)

	got, err := s.GetRoom(ctx, rm.ID)
	require.NoError(t, err)
	require.Equal(t, rm.ID, got.ID)

	rooms, next, err := s.ListRooms(ctx, "active", "", 0)
	require.NoError(t, err)
	require.Len(t, rooms, 1)
	require.Empty(t, next)

	require.NoError(t, s.ArchiveRoom(ctx, rm.ID))
	got, err = s.GetRoom(ctx, rm.ID)
	require.NoError(t, err)
	require.Equal(t, "archived", got.Status)

	_, err = s.GetRoom(ctx, "00000000-0000-0000-0000-000000000000")
	require.ErrorIs(t, err, chat.ErrNotFound)
}

func TestParticipantLifecycle(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	rm, err := s.CreateRoom(ctx, "stream-y", "orchestrator")
	require.NoError(t, err)

	p, err := s.AddParticipant(ctx, rm.ID, "impl-1", "implementer")
	require.NoError(t, err)
	require.NotEmpty(t, p.ID)
	require.Equal(t, rm.ID, p.RoomID)
	require.Equal(t, "implementer", p.Role)

	got, err := s.GetParticipant(ctx, rm.ID, p.ID)
	require.NoError(t, err)
	require.Equal(t, "impl-1", got.Name)

	parts, err := s.ListParticipants(ctx, rm.ID)
	require.NoError(t, err)
	require.Len(t, parts, 1)

	require.NoError(t, s.RemoveParticipant(ctx, rm.ID, p.ID))
	_, err = s.GetParticipant(ctx, rm.ID, p.ID)
	require.ErrorIs(t, err, chat.ErrNotFound) // left participants are not active

	_, err = s.AddParticipant(ctx, "00000000-0000-0000-0000-000000000000", "x", "implementer")
	require.ErrorIs(t, err, chat.ErrNotFound)
}

// TestStoreAddParticipantArchivedRoomRejected verifies the conditional INSERT
// path against a real DB: joining an archived room returns ErrRoomArchived
// (-> 409), distinct from ErrNotFound for a missing room.
func TestStoreAddParticipantArchivedRoomRejected(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	rm, err := s.CreateRoom(ctx, "stream-archived", "orchestrator")
	require.NoError(t, err)
	require.NoError(t, s.ArchiveRoom(ctx, rm.ID))

	_, err = s.AddParticipant(ctx, rm.ID, "late", "implementer")
	require.ErrorIs(t, err, chat.ErrRoomArchived)
}

func TestMessagesPollLog(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	rm, _ := s.CreateRoom(ctx, "stream-z", "orchestrator")
	a, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	b, _ := s.AddParticipant(ctx, rm.ID, "b", "reviewer")

	_, err := s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "global hi")
	require.NoError(t, err)
	_, err = s.AddMessage(ctx, rm.ID, a.ID, &b.ID, "message", "dm to b")
	require.NoError(t, err)

	msgs, status, _, err := s.Poll(ctx, rm.ID, b.ID)
	require.NoError(t, err)
	require.Equal(t, "active", status)
	require.Len(t, msgs, 2)

	msgs, _, _, err = s.Poll(ctx, rm.ID, b.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 0)

	msgs, _, _, err = s.Poll(ctx, rm.ID, a.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 2)

	all, next, err := s.Log(ctx, rm.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.Zero(t, next)

	_, err = s.AddMessage(ctx, rm.ID, "00000000-0000-0000-0000-000000000000", nil, "message", "x")
	require.ErrorIs(t, err, chat.ErrNotFound)

	require.NoError(t, s.ArchiveRoom(ctx, rm.ID))
	_, err = s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "late")
	require.ErrorIs(t, err, chat.ErrRoomArchived)
}

func TestPollDrainsOverPages(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.Limits{MaxPollBatch: 3, LogLimitDefault: 500, LogLimitMax: 1000}, nil)

	rm, _ := s.CreateRoom(ctx, "drain", "orchestrator")
	a, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	b, _ := s.AddParticipant(ctx, rm.ID, "b", "reviewer")
	for i := 0; i < 7; i++ {
		_, err := s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "m")
		require.NoError(t, err)
	}

	// b drains all 7 over multiple capped polls: 3 + 3 + 1 with no loss or
	// duplication, has_more true until the final partial page.
	var seen []int64
	for i := 0; ; i++ {
		require.Less(t, i, 10, "drain did not terminate")
		msgs, _, hasMore, err := s.Poll(ctx, rm.ID, b.ID)
		require.NoError(t, err)
		for _, m := range msgs {
			seen = append(seen, m.ID)
		}
		if !hasMore {
			require.Less(t, len(msgs), 3)
			break
		}
		require.Len(t, msgs, 3)
	}
	require.Len(t, seen, 7)
	for i := 1; i < len(seen); i++ {
		require.Greater(t, seen[i], seen[i-1], "ids must be strictly increasing (no dup, in order)")
	}

	// Cursor invariant: a follow-up poll returns nothing and does not report more.
	msgs, _, hasMore, err := s.Poll(ctx, rm.ID, b.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 0)
	require.False(t, hasMore)
}

func TestLogPagination(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.Limits{MaxPollBatch: 500, LogLimitDefault: 2, LogLimitMax: 3}, nil)

	rm, _ := s.CreateRoom(ctx, "page", "orchestrator")
	a, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	for i := 0; i < 5; i++ {
		_, err := s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "m")
		require.NoError(t, err)
	}

	// Default page size (2) walks the whole log via next.
	var ids []int64
	var after int64
	for {
		msgs, next, err := s.Log(ctx, rm.ID, after, 0)
		require.NoError(t, err)
		for _, m := range msgs {
			ids = append(ids, m.ID)
		}
		if next == 0 {
			require.Less(t, len(msgs), 2)
			break
		}
		require.Len(t, msgs, 2)
		require.Equal(t, msgs[len(msgs)-1].ID, next)
		after = next
	}
	require.Len(t, ids, 5)

	// limit above the max is clamped to LogLimitMax (3).
	msgs, next, err := s.Log(ctx, rm.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 3)
	require.Equal(t, msgs[2].ID, next)
}

func TestListRoomsPagination(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.Limits{ListRoomsDefault: 2, ListRoomsMax: 3}, nil)

	for i := 0; i < 5; i++ {
		_, err := s.CreateRoom(ctx, "page", "orchestrator")
		require.NoError(t, err)
	}

	// Default page size (2) walks every room via next, newest first, no dupes.
	var ids []string
	seen := map[string]bool{}
	var after string
	for {
		rooms, next, err := s.ListRooms(ctx, "", after, 0)
		require.NoError(t, err)
		for _, rm := range rooms {
			require.False(t, seen[rm.ID], "room %s returned twice", rm.ID)
			seen[rm.ID] = true
			ids = append(ids, rm.ID)
		}
		if next == "" {
			require.Less(t, len(rooms), 2)
			break
		}
		require.Len(t, rooms, 2)
		after = next
	}
	require.Len(t, ids, 5)

	// limit above the max is clamped to ListRoomsMax (3).
	rooms, next, err := s.ListRooms(ctx, "", "", 100)
	require.NoError(t, err)
	require.Len(t, rooms, 3)
	require.NotEmpty(t, next)

	// A malformed cursor is rejected, not a 500-shaped scan.
	_, _, err = s.ListRooms(ctx, "", "not-a-cursor", 0)
	require.ErrorIs(t, err, chat.ErrBadCursor)

	// The status filter composes with paging.
	require.NoError(t, s.ArchiveRoom(ctx, ids[0]))
	arch, _, err := s.ListRooms(ctx, "archived", "", 0)
	require.NoError(t, err)
	require.Len(t, arch, 1)
	require.Equal(t, ids[0], arch[0].ID)
}

func TestArchiveExpired(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	idle, _ := s.CreateRoom(ctx, "idle", "orchestrator")
	fresh, _ := s.CreateRoom(ctx, "fresh", "orchestrator")
	// idle: no activity for 48h. fresh: just created, so last activity is now.
	_, err := db.Exec(`UPDATE chat_rooms SET last_activity_at = NOW() - INTERVAL '48 hours' WHERE id = $1`, idle.ID)
	require.NoError(t, err)

	n, err := s.ArchiveExpired(ctx, 24*time.Hour, 0)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	go1, _ := s.GetRoom(ctx, idle.ID)
	require.Equal(t, "archived", go1.Status)
	go2, _ := s.GetRoom(ctx, fresh.ID)
	require.Equal(t, "active", go2.Status)

	msgs, _, _ := s.Log(ctx, idle.ID, 0, 0)
	require.Len(t, msgs, 1)
	require.Equal(t, "system", msgs[0].Kind)
	require.Nil(t, msgs[0].AuthorID)
}

// A manually closed room ends its log with a system closure notice, exactly as
// a TTL-archived one does. The manual (ArchiveRoom) and TTL (ArchiveExpired)
// paths must stay in lockstep: both flip status and append a system message.
func TestArchiveRoomWritesNotice(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	manual, _ := s.CreateRoom(ctx, "manual", "orchestrator")
	require.NoError(t, s.ArchiveRoom(ctx, manual.ID))

	got, _ := s.GetRoom(ctx, manual.ID)
	require.Equal(t, "archived", got.Status)

	msgs, _, _ := s.Log(ctx, manual.ID, 0, 0)
	require.Len(t, msgs, 1)
	require.Equal(t, "system", msgs[0].Kind)
	require.Nil(t, msgs[0].AuthorID)

	// Parity: a TTL-archived room produces the same closure shape.
	ttl, _ := s.CreateRoom(ctx, "ttl", "orchestrator")
	_, err := db.Exec(`UPDATE chat_rooms SET last_activity_at = NOW() - INTERVAL '48 hours' WHERE id = $1`, ttl.ID)
	require.NoError(t, err)
	n, err := s.ArchiveExpired(ctx, 24*time.Hour, 0)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	tmsgs, _, _ := s.Log(ctx, ttl.ID, 0, 0)
	require.Len(t, tmsgs, 1)
	require.Equal(t, "system", tmsgs[0].Kind)
	require.Nil(t, tmsgs[0].AuthorID)

	// A second close neither errors silently nor appends a duplicate notice.
	require.ErrorIs(t, s.ArchiveRoom(ctx, manual.ID), chat.ErrNotFound)
	msgs, _, _ = s.Log(ctx, manual.ID, 0, 0)
	require.Len(t, msgs, 1)
}

// An old room kept busy by recent messages is not archived: TTL is measured
// from last activity, not creation.
func TestArchiveExpiredKeepsActiveRoom(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	rm, _ := s.CreateRoom(ctx, "busy", "orchestrator")
	a, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	// Room created long ago but a message just arrived; AddMessage bumps activity.
	_, err := db.Exec(`UPDATE chat_rooms SET created_at = NOW() - INTERVAL '72 hours' WHERE id = $1`, rm.ID)
	require.NoError(t, err)
	_, err = s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "still working")
	require.NoError(t, err)

	n, err := s.ArchiveExpired(ctx, 24*time.Hour, 0)
	require.NoError(t, err)
	require.Equal(t, 0, n)

	got, _ := s.GetRoom(ctx, rm.ID)
	require.Equal(t, "active", got.Status)
}

// The absolute max-age cap archives a still-active room past maxAge, guarding
// against zombie rooms kept alive by a stuck poller.
func TestArchiveExpiredMaxAgeCap(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	rm, _ := s.CreateRoom(ctx, "zombie", "orchestrator")
	// Old room, but activity is recent so the idle TTL alone would keep it.
	_, err := db.Exec(`UPDATE chat_rooms SET created_at = NOW() - INTERVAL '8 days' WHERE id = $1`, rm.ID)
	require.NoError(t, err)

	// Disabled cap leaves it active.
	n, err := s.ArchiveExpired(ctx, 24*time.Hour, 0)
	require.NoError(t, err)
	require.Equal(t, 0, n)

	// 7-day cap archives it.
	n, err = s.ArchiveExpired(ctx, 24*time.Hour, 7*24*time.Hour)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	got, _ := s.GetRoom(ctx, rm.ID)
	require.Equal(t, "archived", got.Status)
}

// PurgeArchived hard-deletes archived rooms past the retention window and
// leaves active or recently-archived rooms intact. Cascading deletes drop the
// purged room's messages and participants.
func TestPurgeArchived(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	old, _ := s.CreateRoom(ctx, "old", "orchestrator")
	a, _ := s.AddParticipant(ctx, old.ID, "a", "implementer")
	_, err := s.AddMessage(ctx, old.ID, a.ID, nil, "message", "hi")
	require.NoError(t, err)
	require.NoError(t, s.ArchiveRoom(ctx, old.ID))

	recent, _ := s.CreateRoom(ctx, "recent", "orchestrator")
	require.NoError(t, s.ArchiveRoom(ctx, recent.ID))

	active, _ := s.CreateRoom(ctx, "active", "orchestrator")

	// Age "old" past the retention window; "recent" and "active" stay fresh.
	_, err = db.Exec(`UPDATE chat_rooms SET last_activity_at = NOW() - INTERVAL '40 days' WHERE id = $1`, old.ID)
	require.NoError(t, err)

	// Disabled retention purges nothing.
	n, err := s.PurgeArchived(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, 0, n)

	// 30-day retention purges only the aged archived room.
	n, err = s.PurgeArchived(ctx, 30*24*time.Hour)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	_, err = s.GetRoom(ctx, old.ID)
	require.ErrorIs(t, err, chat.ErrNotFound)
	gotRecent, err := s.GetRoom(ctx, recent.ID)
	require.NoError(t, err)
	require.Equal(t, "archived", gotRecent.Status)
	gotActive, err := s.GetRoom(ctx, active.ID)
	require.NoError(t, err)
	require.Equal(t, "active", gotActive.Status)

	// The purged room's messages went with it (cascade).
	var msgs int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE room_id = $1`, old.ID).Scan(&msgs))
	require.Equal(t, 0, msgs)
}

func TestConcurrentPollNoDup(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)
	rm, _ := s.CreateRoom(ctx, "race", "orchestrator")
	a, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	for i := 0; i < 20; i++ {
		_, _ = s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "m")
	}
	type res struct{ n int }
	ch := make(chan res, 2)
	for i := 0; i < 2; i++ {
		go func() {
			msgs, _, _, err := s.Poll(ctx, rm.ID, a.ID)
			require.NoError(t, err)
			ch <- res{len(msgs)}
		}()
	}
	total := (<-ch).n + (<-ch).n
	require.Equal(t, 20, total)
}

func TestAddMessageRejectsForeignTarget(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)
	r1, _ := s.CreateRoom(ctx, "r1", "orchestrator")
	r2, _ := s.CreateRoom(ctx, "r2", "orchestrator")
	a, _ := s.AddParticipant(ctx, r1.ID, "a", "implementer")
	foreign, _ := s.AddParticipant(ctx, r2.ID, "b", "implementer") // participant in another room
	_, err := s.AddMessage(ctx, r1.ID, a.ID, &foreign.ID, "message", "cross-room dm")
	require.ErrorIs(t, err, chat.ErrNotFound)

	// sanity: a same-room target is still accepted
	same, _ := s.AddParticipant(ctx, r1.ID, "c", "reviewer")
	_, err = s.AddMessage(ctx, r1.ID, a.ID, &same.ID, "message", "ok dm")
	require.NoError(t, err)
}

func TestCountActiveRooms(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	_, _ = s.CreateRoom(ctx, "a", "orchestrator")
	r2, _ := s.CreateRoom(ctx, "b", "orchestrator")
	require.NoError(t, s.ArchiveRoom(ctx, r2.ID))

	n, err := s.CountActiveRooms(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestPollDeliversSystemNotice(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)
	rm, _ := s.CreateRoom(ctx, "old", "orchestrator")
	p, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	_, err := db.Exec(`UPDATE chat_rooms SET last_activity_at = NOW() - INTERVAL '48 hours' WHERE id = $1`, rm.ID)
	require.NoError(t, err)

	n, err := s.ArchiveExpired(ctx, 24*time.Hour, 0)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	msgs, status, _, err := s.Poll(ctx, rm.ID, p.ID)
	require.NoError(t, err)
	require.Equal(t, "archived", status)
	require.Len(t, msgs, 1)
	require.Equal(t, "system", msgs[0].Kind)
	require.Nil(t, msgs[0].AuthorID)
}
