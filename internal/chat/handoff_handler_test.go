package chat_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/chat"
)

// fakeStore handoff methods: an in-memory map keyed by handoff_key, mirroring
// the store's upsert-latest-wins semantics (one row per key).

func (f *fakeStore) UpsertHandoff(_ context.Context, key, project, repo, kind, createdBy, body string) (chat.Handoff, error) {
	now := time.Now()
	h, ok := f.handoffs[key]
	if !ok {
		h = chat.Handoff{ID: uuid.NewString(), HandoffKey: key, CreatedAt: now}
	}
	h.Project = project
	h.Repo = repo
	h.Kind = kind
	h.CreatedBy = createdBy
	h.Body = body
	h.UpdatedAt = now
	f.handoffs[key] = h
	return h, nil
}

func (f *fakeStore) GetHandoff(_ context.Context, key string) (chat.Handoff, error) {
	h, ok := f.handoffs[key]
	if !ok {
		return chat.Handoff{}, chat.ErrNotFound
	}
	return h, nil
}

func (f *fakeStore) ListHandoffs(_ context.Context, project, repo string) ([]chat.Handoff, error) {
	var out []chat.Handoff
	for _, h := range f.handoffs {
		if h.Project != project {
			continue
		}
		if repo != "" && h.Repo != repo {
			continue
		}
		out = append(out, h)
	}
	return out, nil
}

func (f *fakeStore) DeleteHandoff(_ context.Context, key string) error {
	delete(f.handoffs, key)
	return nil
}

func TestUpsertHandoff(t *testing.T) {
	r := newTestRouter(newFake())
	body := `{"handoff_key":"issue-42","project":"tatara-chat","repo":"tatara-chat","kind":"implement","body":"did X, next Y"}`
	req := httptest.NewRequest(http.MethodPost, "/handoffs", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
	require.Contains(t, w.Body.String(), `"handoff_key":"issue-42"`)
}

func TestUpsertHandoffMissingKey(t *testing.T) {
	r := newTestRouter(newFake())
	body := `{"project":"p","body":"x"}`
	req := httptest.NewRequest(http.MethodPost, "/handoffs", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUpsertHandoffMissingProject(t *testing.T) {
	r := newTestRouter(newFake())
	body := `{"handoff_key":"k","body":"x"}`
	req := httptest.NewRequest(http.MethodPost, "/handoffs", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUpsertHandoffMissingBody(t *testing.T) {
	r := newTestRouter(newFake())
	body := `{"handoff_key":"k","project":"p"}`
	req := httptest.NewRequest(http.MethodPost, "/handoffs", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

// TestUpsertHandoffLatestWins verifies a second upsert on the same key
// updates the existing row rather than creating a duplicate.
func TestUpsertHandoffLatestWins(t *testing.T) {
	f := newFake()
	r := newTestRouter(f)
	body1 := `{"handoff_key":"issue-1","project":"p","body":"first"}`
	req := httptest.NewRequest(http.MethodPost, "/handoffs", strings.NewReader(body1))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	body2 := `{"handoff_key":"issue-1","project":"p","body":"second"}`
	req2 := httptest.NewRequest(http.MethodPost, "/handoffs", strings.NewReader(body2))
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	require.Equal(t, http.StatusCreated, w2.Code)
	require.Contains(t, w2.Body.String(), `"body":"second"`)
	require.Len(t, f.handoffs, 1)
}

func TestGetHandoffNotFound(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodGet, "/handoffs/missing-key", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestGetHandoff(t *testing.T) {
	f := newFake()
	_, _ = f.UpsertHandoff(context.Background(), "issue-2", "p", "r", "implement", "orchestrator", "body text")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/handoffs/issue-2", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"body text"`)
}

func TestListHandoffsRequiresProject(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodGet, "/handoffs", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestListHandoffs(t *testing.T) {
	f := newFake()
	_, _ = f.UpsertHandoff(context.Background(), "issue-3", "proj-a", "", "", "orchestrator", "b1")
	_, _ = f.UpsertHandoff(context.Background(), "issue-4", "proj-b", "", "", "orchestrator", "b2")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/handoffs?project=proj-a", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"count":1`)
}

func TestDeleteHandoffIdempotent(t *testing.T) {
	f := newFake()
	_, _ = f.UpsertHandoff(context.Background(), "issue-5", "p", "", "", "orchestrator", "b")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodDelete, "/handoffs/issue-5", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNoContent, w.Code)

	// second delete on the same (now-absent) key is still 204 (idempotent)
	req2 := httptest.NewRequest(http.MethodDelete, "/handoffs/issue-5", nil)
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	require.Equal(t, http.StatusNoContent, w2.Code)
}

func TestUpsertHandoffLogsBusinessAction(t *testing.T) {
	r, buf := newTestRouterWithLogs(newFake())
	body := `{"handoff_key":"issue-6","project":"p","body":"b"}`
	req := httptest.NewRequest(http.MethodPost, "/handoffs", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
	recs := decodeLogRecords(t, buf)
	require.Len(t, recs, 1)
	require.Equal(t, "handoff_upserted", recs[0]["action"])
	require.Equal(t, "issue-6", recs[0]["resource_id"])
}

func TestDeleteHandoffLogsBusinessAction(t *testing.T) {
	f := newFake()
	_, _ = f.UpsertHandoff(context.Background(), "issue-7", "p", "", "", "orchestrator", "b")
	r, buf := newTestRouterWithLogs(f)
	req := httptest.NewRequest(http.MethodDelete, "/handoffs/issue-7", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNoContent, w.Code)
	recs := decodeLogRecords(t, buf)
	require.Len(t, recs, 1)
	require.Equal(t, "handoff_deleted", recs[0]["action"])
	require.Equal(t, "issue-7", recs[0]["resource_id"])
}
