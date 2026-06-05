//go:build integration

package chat_test

import (
	"context"
	"testing"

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
