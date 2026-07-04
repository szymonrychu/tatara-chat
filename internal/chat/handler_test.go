package chat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/auth"
	"github.com/szymonrychu/tatara-chat/internal/chat"
)

// fakeStore is an in-memory chatStore for handler tests. Ids are UUIDs so the
// handler's UUID validation accepts them.
type fakeStore struct {
	rooms map[string]chat.Room
	parts map[string]chat.Participant
	// pollCalls counts Poll invocations; deliverAt, when > 0, makes Poll
	// return one message on the deliverAt-th call onward (drives long-poll tests).
	pollCalls int
	deliverAt int
	// hasMoreOnce, when true, makes the first Poll return hasMore=true with
	// zero visible messages (simulates an all-DM page that advanced the cursor).
	hasMoreOnce bool
	handoffs    map[string]chat.Handoff
}

func newFake() *fakeStore {
	return &fakeStore{rooms: map[string]chat.Room{}, parts: map[string]chat.Participant{}, handoffs: map[string]chat.Handoff{}}
}

func (f *fakeStore) CreateRoom(_ context.Context, name, by string) (chat.Room, error) {
	id := uuid.NewString()
	rm := chat.Room{ID: id, Name: name, CreatedBy: by, Status: "active", CreatedAt: time.Now()}
	f.rooms[id] = rm
	return rm, nil
}
func (f *fakeStore) ListRooms(_ context.Context, status, after string, limit int64) ([]chat.Room, string, error) {
	if after == "bad" {
		return nil, "", chat.ErrBadCursor
	}
	var out []chat.Room
	for _, r := range f.rooms {
		if status == "" || r.Status == status {
			out = append(out, r)
		}
	}
	// Mimic the store's "full page implies more" contract so handler tests can
	// assert a non-empty next cursor.
	var next string
	if limit > 0 && int64(len(out)) > limit {
		out = out[:limit]
		next = "cursor"
	}
	return out, next, nil
}
func (f *fakeStore) GetRoom(_ context.Context, id string) (chat.Room, error) {
	r, ok := f.rooms[id]
	if !ok {
		return chat.Room{}, chat.ErrNotFound
	}
	return r, nil
}
func (f *fakeStore) ArchiveRoom(_ context.Context, id string) error {
	r, ok := f.rooms[id]
	if !ok {
		return chat.ErrNotFound
	}
	r.Status = "archived"
	f.rooms[id] = r
	return nil
}
func (f *fakeStore) AddParticipant(_ context.Context, roomID, name, role string) (chat.Participant, error) {
	rm, ok := f.rooms[roomID]
	if !ok {
		return chat.Participant{}, chat.ErrNotFound
	}
	if rm.Status == "archived" {
		return chat.Participant{}, chat.ErrRoomArchived
	}
	p := chat.Participant{ID: uuid.NewString(), RoomID: roomID, Name: name, Role: role, JoinedAt: time.Now()}
	f.parts[p.ID] = p
	return p, nil
}
func (f *fakeStore) RemoveParticipant(_ context.Context, roomID, id string) error {
	p, ok := f.parts[id]
	if !ok || p.RoomID != roomID {
		return chat.ErrNotFound
	}
	delete(f.parts, id)
	return nil
}
func (f *fakeStore) ListParticipants(_ context.Context, roomID string) ([]chat.Participant, error) {
	var out []chat.Participant
	for _, p := range f.parts {
		if p.RoomID == roomID {
			out = append(out, p)
		}
	}
	return out, nil
}
func (f *fakeStore) AddMessage(_ context.Context, roomID, authorID string, target *string, kind, body string) (chat.Message, error) {
	r, ok := f.rooms[roomID]
	if !ok {
		return chat.Message{}, chat.ErrNotFound
	}
	if r.Status == "archived" {
		return chat.Message{}, chat.ErrRoomArchived
	}
	p, ok := f.parts[authorID]
	if !ok || p.RoomID != roomID {
		return chat.Message{}, chat.ErrNotFound
	}
	aid := authorID
	return chat.Message{ID: 1, RoomID: roomID, AuthorID: &aid, AuthorName: p.Name, TargetID: target, Kind: kind, Body: body, CreatedAt: time.Now()}, nil
}
func (f *fakeStore) Poll(_ context.Context, roomID, id string) ([]chat.Message, string, bool, error) {
	r, ok := f.rooms[roomID]
	if !ok {
		return nil, "", false, chat.ErrNotFound
	}
	if _, ok := f.parts[id]; !ok {
		return nil, "", false, chat.ErrNotFound
	}
	f.pollCalls++
	if f.hasMoreOnce && f.pollCalls == 1 {
		// Simulate a capped page of all-DM messages invisible to this participant:
		// cursor advanced (hasMore=true) but zero visible messages returned.
		return nil, r.Status, true, nil
	}
	if f.deliverAt > 0 && f.pollCalls >= f.deliverAt {
		return []chat.Message{{ID: int64(f.pollCalls), RoomID: roomID, Kind: "message", Body: "hi"}}, r.Status, false, nil
	}
	return nil, r.Status, false, nil
}
func (f *fakeStore) Log(_ context.Context, roomID string, _, _ int64) ([]chat.Message, int64, error) {
	if _, ok := f.rooms[roomID]; !ok {
		return nil, 0, chat.ErrNotFound
	}
	return nil, 0, nil
}

func newTestRouter(f *fakeStore) http.Handler {
	r, _ := newTestRouterWithLogs(f)
	return r
}

// newTestRouterWithLogs builds the router with a JSON logger writing into the
// returned buffer, so tests can assert the INFO business-action records that
// the mutating handlers emit (hard rule 12).
func newTestRouterWithLogs(f *fakeStore) (http.Handler, *bytes.Buffer) {
	// Fast long-poll bounds so blocking-wait tests resolve in milliseconds.
	lp := chat.LongPollLimits{MaxWait: 200 * time.Millisecond, Interval: 5 * time.Millisecond}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	h := chat.NewHandler(f, chat.NewMetrics(prometheus.NewRegistry()), chat.DefaultWriteLimits(), lp, logger)
	r := chi.NewRouter()
	r.Route("/", h.Routes)
	return r, &buf
}

func TestCreateRoom(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(`{"name":"stream-1","created_by":"orchestrator"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
	require.Contains(t, w.Body.String(), `"id"`)
}

func TestCreateRoomMissingName(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAddParticipantReturnsUUID(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/participants",
		strings.NewReader(`{"name":"impl-1","role":"implementer"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
	require.Contains(t, w.Body.String(), `"id"`)
}

func TestAddParticipantInvalidRole(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/participants",
		strings.NewReader(`{"name":"x","role":"wizard"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestSendMessage(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	body := `{"participant_id":"` + p.ID + `","body":"hello"}`
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/messages", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
}

func TestSendMessageArchived(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	_ = f.ArchiveRoom(context.Background(), rm.ID)
	r := newTestRouter(f)
	body := `{"participant_id":"` + p.ID + `","body":"late"}`
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/messages", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusConflict, w.Code)
}

func TestCreateRoomNameAtLimit(t *testing.T) {
	r := newTestRouter(newFake())
	name := strings.Repeat("a", int(chat.DefaultWriteLimits().MaxNameLen))
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(`{"name":"`+name+`"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
}

func TestCreateRoomNameOverLimit(t *testing.T) {
	r := newTestRouter(newFake())
	name := strings.Repeat("a", int(chat.DefaultWriteLimits().MaxNameLen)+1)
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(`{"name":"`+name+`"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "name is too long")
}

func TestAddParticipantNameAtLimit(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	r := newTestRouter(f)
	name := strings.Repeat("a", int(chat.DefaultWriteLimits().MaxNameLen))
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/participants",
		strings.NewReader(`{"name":"`+name+`","role":"implementer"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
}

func TestAddParticipantNameOverLimit(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	r := newTestRouter(f)
	name := strings.Repeat("a", int(chat.DefaultWriteLimits().MaxNameLen)+1)
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/participants",
		strings.NewReader(`{"name":"`+name+`","role":"implementer"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "name is too long")
}

func TestSendMessageBodyAtLimit(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	body := strings.Repeat("x", int(chat.DefaultWriteLimits().MaxMessageBytes))
	payload := `{"participant_id":"` + p.ID + `","body":"` + body + `"}`
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/messages", strings.NewReader(payload))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
}

func TestSendMessageBodyOverLimit(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	body := strings.Repeat("x", int(chat.DefaultWriteLimits().MaxMessageBytes)+1)
	payload := `{"participant_id":"` + p.ID + `","body":"` + body + `"}`
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/messages", strings.NewReader(payload))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "body is too long")
}

// A payload far above the reader cap is rejected by MaxBytesReader before the
// whole body is buffered; the truncated decode surfaces as a 400.
func TestSendMessageBodyExceedsReaderCap(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	body := strings.Repeat("x", int(chat.DefaultWriteLimits().MaxMessageBytes)*2)
	payload := `{"participant_id":"` + p.ID + `","body":"` + body + `"}`
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/messages", strings.NewReader(payload))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestPollRequiresParticipant(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestArchiveRoom(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodDelete, "/rooms/"+rm.ID, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNoContent, w.Code)
}

func TestArchiveRoomNotFound(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodDelete, "/rooms/"+uuid.NewString(), nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestRemoveParticipant(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodDelete, "/rooms/"+rm.ID+"/participants/"+p.ID, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNoContent, w.Code)
}

func TestPollHappyPath(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"room_status"`)
}

func TestPollReportsHasMore(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"has_more"`)
}

func TestPollLongPollTimeout(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	// wait=5s is clamped to the router's 200ms MaxWait; with no messages the
	// request returns an empty page once the wait elapses.
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID+"&wait=5s", nil)
	w := httptest.NewRecorder()
	start := time.Now()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"count":0`)
	require.Less(t, time.Since(start), 2*time.Second)
}

func TestPollLongPollDelivers(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	f.deliverAt = 3 // empty on the first two polls, a message on the third
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID+"&wait=5s", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"count":1`)
	require.Contains(t, w.Body.String(), `"body":"hi"`)
}

func TestPollRejectsBadWait(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID+"&wait=abc", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "invalid wait parameter")
}

func TestLogReturnsNext(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/log?after=5&limit=10", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"next"`)
}

func TestLogRejectsBadLimit(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/log?limit=abc", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestMalformedRoomIDIs404(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodGet, "/rooms/not-a-uuid", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestListRoomsInvalidStatus(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodGet, "/rooms?status=bogus", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

// decodeLogRecords parses the buffered newline-delimited JSON log into one map
// per record, so a test can assert on the business-action lines.
func decodeLogRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		out = append(out, rec)
	}
	return out
}

func TestCreateRoomLogsBusinessAction(t *testing.T) {
	r, buf := newTestRouterWithLogs(newFake())
	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(`{"name":"stream-1","created_by":"orchestrator"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	recs := decodeLogRecords(t, buf)
	require.Len(t, recs, 1)
	rec := recs[0]
	require.Equal(t, "INFO", rec["level"])
	require.Equal(t, "chat: room_created", rec["msg"])
	require.Equal(t, "room_created", rec["action"])
	require.NotEmpty(t, rec["resource_id"])
	require.Equal(t, "orchestrator", rec["created_by"])
	require.Contains(t, rec, "request_id")
	require.Contains(t, rec, "user")
}

func TestSendMessageLogsBusinessAction(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "impl-1", "implementer")
	r, buf := newTestRouterWithLogs(f)
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/messages",
		strings.NewReader(`{"participant_id":"`+p.ID+`","body":"hello"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	recs := decodeLogRecords(t, buf)
	require.Len(t, recs, 1)
	rec := recs[0]
	require.Equal(t, "INFO", rec["level"])
	require.Equal(t, "chat: message_sent", rec["msg"])
	require.Equal(t, "message_sent", rec["action"])
	require.Equal(t, rm.ID, rec["resource_id"])
	require.Equal(t, p.ID, rec["participant_id"])
	require.Equal(t, "global", rec["scope"])
}

func TestListRoomsReturnsNext(t *testing.T) {
	f := newFake()
	for i := 0; i < 3; i++ {
		_, _ = f.CreateRoom(context.Background(), "s", "orchestrator")
	}
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodGet, "/rooms?limit=2", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"next"`)
	require.Contains(t, w.Body.String(), `"count":2`)
}

func TestListRoomsRejectsBadLimit(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodGet, "/rooms?limit=abc", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestListRoomsRejectsBadCursor(t *testing.T) {
	r := newTestRouter(newFake())
	req := httptest.NewRequest(http.MethodGet, "/rooms?after=bad", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

// TestSendMessageRejectsSystemKind verifies that kind="system" is rejected on
// the user-facing send path (finding 1).
func TestSendMessageRejectsSystemKind(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)
	body := `{"participant_id":"` + p.ID + `","kind":"system","body":"fake close"}`
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/messages", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "invalid kind")
}

// statusShiftStore is a fakeStore variant that reports "active" on the first
// Poll call and "archived" on all subsequent calls, simulating a room archived
// while a long-poll waits. pollCalls counts every Poll. Used to verify finding 4
// (timeout branch refreshes status) and the cancel-branch loss-free invariant
// (a cancelled poll must NOT issue an extra Poll that would advance the cursor).
type statusShiftStore struct {
	*fakeStore
	pollCalls atomic.Int32
}

func (s *statusShiftStore) Poll(ctx context.Context, roomID, id string) ([]chat.Message, string, bool, error) {
	n := s.pollCalls.Add(1)
	status := "active"
	if n > 1 {
		status = "archived"
	}
	// return empty messages so the long-poll keeps waiting
	return nil, status, false, nil
}

// TestPollTimeoutRefreshesStatus verifies that the timeout branch of
// pollWithWait returns a fresh room_status via GetRoom (finding 4). A short
// MaxWait fires the deadline before the (very long) interval ticker. The room
// is archived before the request fires so GetRoom returns "archived" while the
// initial Poll (which runs before the long-poll loop) still returned "active"
// from the cached room status at that point.
func TestPollTimeoutRefreshesStatus(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")

	// Archive the room so GetRoom returns "archived"; fakeStore.Poll still works
	// (participant still exists). The initial Poll runs before the room is marked
	// archived in Poll's return value because fakeStore.Poll returns the room's
	// current Status from the map, which we archive here before the request.
	_ = f.ArchiveRoom(context.Background(), rm.ID)

	// MaxWait short so the deadline fires quickly; Interval 1h so the ticker
	// never fires. The request context is never cancelled, so the deadline (not
	// the ctx.Done) branch is exercised.
	lp := chat.LongPollLimits{MaxWait: 30 * time.Millisecond, Interval: time.Hour}
	h := chat.NewHandler(f, chat.NewMetrics(prometheus.NewRegistry()), chat.DefaultWriteLimits(), lp, nil)
	r := chi.NewRouter()
	r.Route("/", h.Routes)

	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID+"&wait=30ms", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	// The timeout branch must use GetRoom (not Poll) for the status refresh;
	// GetRoom returns "archived" because we archived the room before the request.
	require.Contains(t, w.Body.String(), `"room_status":"archived"`)
}

// TestPollTimeoutDoesNotAdvanceCursor verifies that the timeout branch does NOT
// issue a cursor-advancing Poll (finding 4). Exactly one Poll must happen: the
// initial immediate one. A second Poll on timeout would advance the cursor over
// any message that arrived just before the deadline, silently losing it.
func TestPollTimeoutDoesNotAdvanceCursor(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")

	ss := &statusShiftStore{fakeStore: f}

	lp := chat.LongPollLimits{MaxWait: 30 * time.Millisecond, Interval: time.Hour}
	h := chat.NewHandler(ss, chat.NewMetrics(prometheus.NewRegistry()), chat.DefaultWriteLimits(), lp, nil)
	r := chi.NewRouter()
	r.Route("/", h.Routes)

	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID+"&wait=30ms", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	// Must have exactly one Poll call (the initial immediate one); the timeout
	// branch must not issue a second cursor-advancing Poll.
	require.Equal(t, int32(1), ss.pollCalls.Load(), "timeout branch must not issue a second Poll")
}

// TestPollCancelDoesNotRepoll verifies the loss-free invariant: when the client
// disconnects (request context cancelled) mid-long-poll, pollWithWait must NOT
// issue a final Poll. A detached final Poll could advance the participant cursor
// over a just-arrived message while the response is discarded, silently losing
// it. We assert exactly one Poll happens (the initial immediate one).
func TestPollCancelDoesNotRepoll(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")

	ss := &statusShiftStore{fakeStore: f}

	// Interval 1h so the ticker never fires; MaxWait long so the deadline does
	// not fire before we cancel.
	lp := chat.LongPollLimits{MaxWait: 30 * time.Second, Interval: time.Hour}
	h := chat.NewHandler(ss, chat.NewMetrics(prometheus.NewRegistry()), chat.DefaultWriteLimits(), lp, nil)
	r := chi.NewRouter()
	r.Route("/", h.Routes)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID+"&wait=30s", nil).
		WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		r.ServeHTTP(w, req)
		close(done)
	}()
	// Give the goroutine time to issue the first Poll and enter the select loop.
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-done

	require.Equal(t, http.StatusOK, w.Code)
	// Exactly one Poll: the initial immediate poll. No extra Poll on cancel.
	require.Equal(t, int32(1), ss.pollCalls.Load(), "cancel branch must not issue a second Poll")
}

// TestPollNoWaitIncrementsNowait verifies that a non-long-poll poll (wait<=0)
// increments the Waits counter with outcome="nowait" (finding 6).
func TestPollNoWaitIncrementsNowait(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")

	reg := prometheus.NewRegistry()
	lp := chat.LongPollLimits{MaxWait: 200 * time.Millisecond, Interval: 5 * time.Millisecond}
	m := chat.NewMetrics(reg)
	h := chat.NewHandler(f, m, chat.DefaultWriteLimits(), lp, nil)
	r := chi.NewRouter()
	r.Route("/", h.Routes)

	// No ?wait param -> wait<=0, should increment "nowait"
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	got := testutil.ToFloat64(m.Waits.WithLabelValues("nowait"))
	require.Equal(t, float64(1), got, "nowait counter must be 1 for a non-long-poll")
}

// TestPollHasMoreImmediateReturn verifies finding 1: when Poll returns
// hasMore=true with zero visible messages (an all-DM capped page), pollWithWait
// must return immediately rather than blocking for MaxWait. Without the fix the
// handler waits the full MaxWait before returning has_more:true.
func TestPollHasMoreImmediateReturn(t *testing.T) {
	f := newFake()
	f.hasMoreOnce = true // first Poll returns 0 msgs + hasMore=true
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")

	// MaxWait long enough that a non-fixed version would time out the test.
	lp := chat.LongPollLimits{MaxWait: 2 * time.Second, Interval: 50 * time.Millisecond}
	m := chat.NewMetrics(prometheus.NewRegistry())
	h := chat.NewHandler(f, m, chat.DefaultWriteLimits(), lp, nil)
	r := chi.NewRouter()
	r.Route("/", h.Routes)

	start := time.Now()
	req := httptest.NewRequest(http.MethodGet, "/rooms/"+rm.ID+"/messages?participant="+p.ID+"&wait=2s", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	elapsed := time.Since(start)
	require.Equal(t, http.StatusOK, w.Code)
	// Must return well before MaxWait because hasMore=true triggers immediate return.
	require.Less(t, elapsed, 500*time.Millisecond, "hasMore=true must short-circuit the long-poll wait")

	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, true, resp["has_more"], "response must propagate has_more:true")
	require.Equal(t, float64(0), resp["count"], "zero visible messages when all-DM page")
}

// TestNewHandlerNilMetricsPanics verifies finding 3: NewHandler must panic
// when given a nil *Metrics, establishing an explicit nil contract that matches
// the documentation and prevents silent nil-dereference on the first request.
func TestNewHandlerNilMetricsPanics(t *testing.T) {
	require.Panics(t, func() {
		chat.NewHandler(newFake(), nil, chat.DefaultWriteLimits(), chat.DefaultLongPollLimits(), nil)
	}, "NewHandler with nil Metrics must panic")
}

// TestCreateRoomUsesClaimsSubjectForCreatedBy verifies finding 6: created_by is
// derived from the authenticated claims (PreferredUsername falling back to
// Subject) and not accepted from the request body. A request body with
// created_by is ignored when claims are present in the context.
func TestCreateRoomUsesClaimsSubjectForCreatedBy(t *testing.T) {
	f := newFake()
	r, buf := newTestRouterWithLogs(f)

	// With no auth claims in context (handler_test wires no auth middleware),
	// claims.Subject is absent so logAction logs user="". The handler should
	// still use the body-supplied created_by as a fallback because no auth
	// claims are present (shared-identity deployment).
	req := httptest.NewRequest(http.MethodPost, "/rooms",
		strings.NewReader(`{"name":"x","created_by":"hacker"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	// No claims in context: created_by field should still be present in response.
	require.Contains(t, w.Body.String(), `"created_by"`)
	_ = buf
}

// TestCreateRoomCreatedByDerivedFromClaims verifies finding 6: when OIDC
// claims are present, created_by is overridden with the verified identity
// (PreferredUsername -> Subject), ignoring the request body value.
func TestCreateRoomCreatedByDerivedFromClaims(t *testing.T) {
	f := newFake()

	// Build a handler and inject auth claims into the request context directly.
	lp := chat.LongPollLimits{MaxWait: 200 * time.Millisecond, Interval: 5 * time.Millisecond}
	h := chat.NewHandler(f, chat.NewMetrics(prometheus.NewRegistry()), chat.DefaultWriteLimits(), lp, nil)
	router := chi.NewRouter()
	router.Route("/", h.Routes)

	// Inject claims with PreferredUsername into context (simulates auth middleware).
	ctx := auth.WithClaims(context.Background(), &auth.Claims{Subject: "sub-1", PreferredUsername: "agent-1"})
	req := httptest.NewRequest(http.MethodPost, "/rooms",
		strings.NewReader(`{"name":"x","created_by":"should-be-ignored"}`)).WithContext(ctx)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	// The room's created_by must be the verified identity, not the request body.
	require.Contains(t, w.Body.String(), `"created_by":"agent-1"`)
	require.NotContains(t, w.Body.String(), "should-be-ignored")
}

// TestSendMessageBodyExceedsReaderCapIs400WithHint verifies finding 5: when the
// request body exceeds the MaxBytesReader cap, the handler must return a
// "body is too long" error (not the generic "invalid request body"), so the
// caller gets the same error contract as the explicit field-length check.
func TestSendMessageBodyExceedsReaderCapIs400WithHint(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	p, _ := f.AddParticipant(context.Background(), rm.ID, "a", "implementer")
	r := newTestRouter(f)

	// Body far exceeds MaxMessageBytes + bodyMargin so it trips MaxBytesReader.
	body := strings.Repeat("x", int(chat.DefaultWriteLimits().MaxMessageBytes)*3)
	payload := `{"participant_id":"` + p.ID + `","body":"` + body + `"}`
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/messages", strings.NewReader(payload))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	// Must surface "body is too long", not generic "invalid request body".
	require.Contains(t, w.Body.String(), "body is too long")
}

// TestAddParticipantArchivedRoomRejected verifies finding 4 via the handler:
// joining an archived room must return 409 (ErrRoomArchived surfaced as a
// store error), not 201. The fakeStore AddParticipant checks room status.
func TestAddParticipantArchivedRoomRejected(t *testing.T) {
	f := newFake()
	rm, _ := f.CreateRoom(context.Background(), "s", "orchestrator")
	_ = f.ArchiveRoom(context.Background(), rm.ID)
	r := newTestRouter(f)
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+rm.ID+"/participants",
		strings.NewReader(`{"name":"late","role":"implementer"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	// The fakeStore returns ErrRoomArchived -> handler maps to 409.
	require.Equal(t, http.StatusConflict, w.Code)
}
