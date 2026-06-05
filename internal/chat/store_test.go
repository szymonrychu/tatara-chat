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
	s := chat.NewStore(db)

	rm, err := s.CreateRoom(ctx, "stream-x", "orchestrator")
	require.NoError(t, err)
	require.NotEmpty(t, rm.ID)
	require.Equal(t, "active", rm.Status)

	got, err := s.GetRoom(ctx, rm.ID)
	require.NoError(t, err)
	require.Equal(t, rm.ID, got.ID)

	rooms, err := s.ListRooms(ctx, "active")
	require.NoError(t, err)
	require.Len(t, rooms, 1)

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
	s := chat.NewStore(db)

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

func TestMessagesPollLog(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db)

	rm, _ := s.CreateRoom(ctx, "stream-z", "orchestrator")
	a, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	b, _ := s.AddParticipant(ctx, rm.ID, "b", "reviewer")

	_, err := s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "global hi")
	require.NoError(t, err)
	_, err = s.AddMessage(ctx, rm.ID, a.ID, &b.ID, "message", "dm to b")
	require.NoError(t, err)

	msgs, status, err := s.Poll(ctx, rm.ID, b.ID)
	require.NoError(t, err)
	require.Equal(t, "active", status)
	require.Len(t, msgs, 2)

	msgs, _, err = s.Poll(ctx, rm.ID, b.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 0)

	msgs, _, err = s.Poll(ctx, rm.ID, a.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 2)

	all, err := s.Log(ctx, rm.ID)
	require.NoError(t, err)
	require.Len(t, all, 2)

	_, err = s.AddMessage(ctx, rm.ID, "00000000-0000-0000-0000-000000000000", nil, "message", "x")
	require.ErrorIs(t, err, chat.ErrNotFound)

	require.NoError(t, s.ArchiveRoom(ctx, rm.ID))
	_, err = s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "late")
	require.ErrorIs(t, err, chat.ErrRoomArchived)
}

func TestArchiveExpired(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db)

	old, _ := s.CreateRoom(ctx, "old", "orchestrator")
	fresh, _ := s.CreateRoom(ctx, "fresh", "orchestrator")
	_, err := db.Exec(`UPDATE chat_rooms SET created_at = NOW() - INTERVAL '48 hours' WHERE id = $1`, old.ID)
	require.NoError(t, err)

	n, err := s.ArchiveExpired(ctx, 24*time.Hour)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	go1, _ := s.GetRoom(ctx, old.ID)
	require.Equal(t, "archived", go1.Status)
	go2, _ := s.GetRoom(ctx, fresh.ID)
	require.Equal(t, "active", go2.Status)

	msgs, _ := s.Log(ctx, old.ID)
	require.Len(t, msgs, 1)
	require.Equal(t, "system", msgs[0].Kind)
	require.Nil(t, msgs[0].AuthorID)
}

func TestConcurrentPollNoDup(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db)
	rm, _ := s.CreateRoom(ctx, "race", "orchestrator")
	a, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	for i := 0; i < 20; i++ {
		_, _ = s.AddMessage(ctx, rm.ID, a.ID, nil, "message", "m")
	}
	type res struct{ n int }
	ch := make(chan res, 2)
	for i := 0; i < 2; i++ {
		go func() {
			msgs, _, err := s.Poll(ctx, rm.ID, a.ID)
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
	s := chat.NewStore(db)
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
	s := chat.NewStore(db)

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
	s := chat.NewStore(db)
	rm, _ := s.CreateRoom(ctx, "old", "orchestrator")
	p, _ := s.AddParticipant(ctx, rm.ID, "a", "implementer")
	_, err := db.Exec(`UPDATE chat_rooms SET created_at = NOW() - INTERVAL '48 hours' WHERE id = $1`, rm.ID)
	require.NoError(t, err)

	n, err := s.ArchiveExpired(ctx, 24*time.Hour)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	msgs, status, err := s.Poll(ctx, rm.ID, p.ID)
	require.NoError(t, err)
	require.Equal(t, "archived", status)
	require.Len(t, msgs, 1)
	require.Equal(t, "system", msgs[0].Kind)
	require.Nil(t, msgs[0].AuthorID)
}
