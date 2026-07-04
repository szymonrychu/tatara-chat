//go:build integration

package chat_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/chat"
)

// TestHandoffLifecycle covers the store CRUD path plus upsert-latest-wins: a
// second upsert on the same handoff_key updates the existing row (same id),
// does not insert a duplicate, and Get/Delete are not-found/idempotent.
func TestHandoffLifecycle(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	hf, err := s.UpsertHandoff(ctx, "issue-100", "proj-x", "repo-x", "implement", "agent-1", "state: done step 1")
	require.NoError(t, err)
	require.NotEmpty(t, hf.ID)
	require.Equal(t, "issue-100", hf.HandoffKey)
	require.Equal(t, "proj-x", hf.Project)
	require.Equal(t, "repo-x", hf.Repo)
	require.Equal(t, "implement", hf.Kind)
	require.Equal(t, "agent-1", hf.CreatedBy)
	require.Equal(t, "state: done step 1", hf.Body)

	got, err := s.GetHandoff(ctx, "issue-100")
	require.NoError(t, err)
	require.Equal(t, hf.ID, got.ID)

	_, err = s.GetHandoff(ctx, "does-not-exist")
	require.ErrorIs(t, err, chat.ErrNotFound)

	updated, err := s.UpsertHandoff(ctx, "issue-100", "proj-x", "repo-x", "implement", "agent-2", "state: done step 2")
	require.NoError(t, err)
	require.Equal(t, hf.ID, updated.ID) // same row, not a duplicate
	require.Equal(t, "state: done step 2", updated.Body)
	require.Equal(t, "agent-2", updated.CreatedBy)
	require.False(t, updated.UpdatedAt.Before(hf.UpdatedAt))

	list, err := s.ListHandoffs(ctx, "proj-x", "")
	require.NoError(t, err)
	require.Len(t, list, 1)

	require.NoError(t, s.DeleteHandoff(ctx, "issue-100"))
	_, err = s.GetHandoff(ctx, "issue-100")
	require.ErrorIs(t, err, chat.ErrNotFound)

	// idempotent delete: no error on a second delete of an absent key.
	require.NoError(t, s.DeleteHandoff(ctx, "issue-100"))
}

// TestListHandoffsOrderingAndRepoFilter verifies list is ordered updated_at
// DESC and the repo filter is applied when non-empty.
func TestListHandoffsOrderingAndRepoFilter(t *testing.T) {
	ctx := context.Background()
	db := openPG(t)
	defer db.Close()
	s := chat.NewStore(db, chat.DefaultLimits(), nil)

	_, err := s.UpsertHandoff(ctx, "a1", "proj-y", "repo-a", "", "agent", "first")
	require.NoError(t, err)
	time.Sleep(10 * time.Millisecond)
	_, err = s.UpsertHandoff(ctx, "a2", "proj-y", "repo-b", "", "agent", "second")
	require.NoError(t, err)
	time.Sleep(10 * time.Millisecond)
	_, err = s.UpsertHandoff(ctx, "a3", "proj-y", "repo-a", "", "agent", "third")
	require.NoError(t, err)

	all, err := s.ListHandoffs(ctx, "proj-y", "")
	require.NoError(t, err)
	require.Len(t, all, 3)
	require.Equal(t, "a3", all[0].HandoffKey)
	require.Equal(t, "a2", all[1].HandoffKey)
	require.Equal(t, "a1", all[2].HandoffKey)

	filtered, err := s.ListHandoffs(ctx, "proj-y", "repo-a")
	require.NoError(t, err)
	require.Len(t, filtered, 2)
	require.Equal(t, "a3", filtered[0].HandoffKey)
	require.Equal(t, "a1", filtered[1].HandoffKey)

	// a different project sees none of these.
	other, err := s.ListHandoffs(ctx, "proj-z", "")
	require.NoError(t, err)
	require.Empty(t, other)
}
