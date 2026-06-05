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
