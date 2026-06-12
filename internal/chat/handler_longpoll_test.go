package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
)

// pollStub implements chatStore for long-poll tests. Only Poll is meaningful;
// it returns whatever pollFn yields, defaulting to an empty active result.
type pollStub struct {
	pollFn func() ([]Message, string, bool, error)
}

func (s *pollStub) CreateRoom(context.Context, string, string) (Room, error) { return Room{}, nil }

func (s *pollStub) ListRooms(context.Context, string) ([]Room, error) { return nil, nil }

func (s *pollStub) GetRoom(context.Context, string) (Room, error) { return Room{}, nil }

func (s *pollStub) ArchiveRoom(context.Context, string) error { return nil }

func (s *pollStub) AddParticipant(context.Context, string, string, string) (Participant, error) {
	return Participant{}, nil
}

func (s *pollStub) RemoveParticipant(context.Context, string, string) error { return nil }

func (s *pollStub) ListParticipants(context.Context, string) ([]Participant, error) {
	return nil, nil
}

func (s *pollStub) AddMessage(context.Context, string, string, *string, string, string) (Message, error) {
	return Message{}, nil
}

func (s *pollStub) Poll(context.Context, string, string) ([]Message, string, bool, error) {
	if s.pollFn != nil {
		return s.pollFn()
	}
	return nil, "active", false, nil
}

func (s *pollStub) Log(context.Context, string, int64, int64) ([]Message, int64, error) {
	return nil, 0, nil
}

func longPollRouter(s *pollStub, max time.Duration) http.Handler {
	h := NewHandler(s, NewMetrics(prometheus.NewRegistry()), max)
	h.pollInterval = 2 * time.Millisecond
	r := chi.NewRouter()
	r.Route("/", h.Routes)
	return r
}

func pollReq(roomID string, wait string) *http.Request {
	u := "/rooms/" + roomID + "/messages?participant=" + uuid.NewString()
	if wait != "" {
		u += "&wait=" + wait
	}
	return httptest.NewRequest(http.MethodGet, u, nil)
}

func TestLongPollWakesOnMessage(t *testing.T) {
	var calls int32
	stub := &pollStub{pollFn: func() ([]Message, string, bool, error) {
		// First few re-checks are empty; then a message appears.
		if atomic.AddInt32(&calls, 1) < 3 {
			return nil, "active", false, nil
		}
		return []Message{{ID: 1, Body: "hi"}}, "active", false, nil
	}}
	r := longPollRouter(stub, time.Second)

	start := time.Now()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, pollReq(uuid.NewString(), "1s"))

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("long-poll should have woken promptly, took %s", elapsed)
	}
	if body := w.Body.String(); !strings.Contains(body, `"count":1`) {
		t.Fatalf("want one message, got %s", body)
	}
}

func TestLongPollTimesOutEmpty(t *testing.T) {
	stub := &pollStub{} // always empty
	r := longPollRouter(stub, time.Second)

	start := time.Now()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, pollReq(uuid.NewString(), "40ms"))

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if elapsed := time.Since(start); elapsed < 40*time.Millisecond {
		t.Fatalf("should have waited for the timeout, returned after %s", elapsed)
	}
	if body := w.Body.String(); !strings.Contains(body, `"count":0`) {
		t.Fatalf("want empty result, got %s", body)
	}
}

func TestPollWaitClampedToMax(t *testing.T) {
	stub := &pollStub{} // always empty
	r := longPollRouter(stub, 30*time.Millisecond)

	start := time.Now()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, pollReq(uuid.NewString(), "10s")) // asks for 10s, capped at 30ms

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("wait should have been clamped to max, took %s", elapsed)
	}
}

func TestLongPollStopsOnArchivedRoom(t *testing.T) {
	stub := &pollStub{pollFn: func() ([]Message, string, bool, error) {
		return nil, "archived", false, nil
	}}
	r := longPollRouter(stub, time.Second)

	start := time.Now()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, pollReq(uuid.NewString(), "1s"))

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("archived room should not long-poll, took %s", elapsed)
	}
}

func TestPollRejectsBadWait(t *testing.T) {
	stub := &pollStub{}
	r := longPollRouter(stub, time.Second)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, pollReq(uuid.NewString(), "soon"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d", w.Code)
	}
}

func TestLongPollDisabledReturnsImmediately(t *testing.T) {
	stub := &pollStub{} // always empty
	r := longPollRouter(stub, 0)

	start := time.Now()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, pollReq(uuid.NewString(), "10s")) // wait clamped to 0

	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("long-poll disabled should return immediately, took %s", elapsed)
	}
}
