package httpapi_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/httpapi"
)

func TestHealthzAndAuthGate(t *testing.T) {
	denyAll := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})
	}
	r := httpapi.NewRouter(httpapi.Config{
		Verify:   denyAll,
		Registry: prometheus.NewRegistry(),
		Chat: func(rt chi.Router) {
			rt.Get("/rooms", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		},
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	require.Equal(t, http.StatusOK, w.Code)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/rooms", nil))
	require.Equal(t, http.StatusUnauthorized, w.Code)
}

// TestMetricsUseTemplatedRoute guards against unbounded Prometheus cardinality:
// metrics must be labeled with the chi route pattern (e.g. "/rooms/{id}/messages"),
// never the concrete path carrying a room UUID.
func TestMetricsUseTemplatedRoute(t *testing.T) {
	r := httpapi.NewRouter(httpapi.Config{
		Registry: prometheus.NewRegistry(),
		Chat: func(rt chi.Router) {
			rt.Get("/rooms/{id}/messages", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		},
	})

	const uuid = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/rooms/"+uuid+"/messages", nil))
	require.Equal(t, http.StatusOK, w.Code)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code)
	body, err := io.ReadAll(w.Body)
	require.NoError(t, err)
	metrics := string(body)

	require.Contains(t, metrics, `route="/rooms/{id}/messages"`)
	require.NotContains(t, metrics, uuid)
}
