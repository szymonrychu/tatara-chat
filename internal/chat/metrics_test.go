package chat_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/chat"
)

func counterVal(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	require.NoError(t, c.Write(&m))
	return m.GetCounter().GetValue()
}

// errStore implements the handler's store surface and fails every call, so the
// handler's 500 paths (and the chat_errors_total counter) are exercised.
type errStore struct{ err error }

func (s errStore) CreateRoom(context.Context, string, string) (chat.Room, error) {
	return chat.Room{}, s.err
}
func (s errStore) ListRooms(context.Context, string) ([]chat.Room, error) { return nil, s.err }
func (s errStore) GetRoom(context.Context, string) (chat.Room, error)     { return chat.Room{}, s.err }
func (s errStore) ArchiveRoom(context.Context, string) error              { return s.err }
func (s errStore) AddParticipant(context.Context, string, string, string) (chat.Participant, error) {
	return chat.Participant{}, s.err
}
func (s errStore) RemoveParticipant(context.Context, string, string) error { return s.err }
func (s errStore) ListParticipants(context.Context, string) ([]chat.Participant, error) {
	return nil, s.err
}
func (s errStore) AddMessage(context.Context, string, string, *string, string, string) (chat.Message, error) {
	return chat.Message{}, s.err
}
func (s errStore) Poll(context.Context, string, string) ([]chat.Message, string, bool, error) {
	return nil, "", false, s.err
}
func (s errStore) Log(context.Context, string, int64, int64) ([]chat.Message, int64, error) {
	return nil, 0, s.err
}

func newErrRouter(t *testing.T) (http.Handler, *chat.Metrics) {
	t.Helper()
	m := chat.NewMetrics(prometheus.NewRegistry())
	h := chat.NewHandler(errStore{err: context.DeadlineExceeded}, m, nil,
		chat.DefaultWriteLimits(), chat.DefaultLongPollLimits())
	r := chi.NewRouter()
	r.Route("/", h.Routes)
	return r, m
}

func TestMetrics_ErrorsCounterOnStoreFailure(t *testing.T) {
	r, m := newErrRouter(t)

	req := httptest.NewRequest(http.MethodPost, "/rooms", strings.NewReader(`{"name":"s"}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Equal(t, 1.0, counterVal(t, m.Errors.WithLabelValues(chat.OpCreateRoom)))
}

func TestMetrics_SendMessageErrorCounter(t *testing.T) {
	r, m := newErrRouter(t)

	room := uuid.NewString()
	part := uuid.NewString()
	body := `{"participant_id":"` + part + `","body":"hi"}`
	req := httptest.NewRequest(http.MethodPost, "/rooms/"+room+"/messages", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Equal(t, 1.0, counterVal(t, m.Errors.WithLabelValues(chat.OpSendMessage)))
}

func TestMetrics_HappyPathDomainCounters(t *testing.T) {
	f := newFake()
	r, m := newTestRouterM(f)

	// Create a room.
	cw := httptest.NewRecorder()
	r.ServeHTTP(cw, httptest.NewRequest(http.MethodPost, "/rooms",
		strings.NewReader(`{"name":"stream"}`)))
	require.Equal(t, http.StatusCreated, cw.Code)
	require.Equal(t, 1.0, counterVal(t, m.Rooms.WithLabelValues("created")))
	require.Equal(t, 0.0, counterVal(t, m.Errors.WithLabelValues(chat.OpCreateRoom)))
}

func TestMetrics_ErrorFamilyPreInitialized(t *testing.T) {
	m := chat.NewMetrics(prometheus.NewRegistry())
	// Pre-initialized op label is exposed at zero before any failure.
	require.Equal(t, 0.0, counterVal(t, m.Errors.WithLabelValues(chat.OpSweepArchive)))
}
