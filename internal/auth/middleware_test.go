package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/szymonrychu/tatara-chat/internal/auth"
	"github.com/szymonrychu/tatara-chat/internal/auth/testjwks"
)

func TestMiddleware_ValidTokenInjectsClaims(t *testing.T) {
	srv := testjwks.NewServer(t)
	ctx := context.Background()

	v, err := auth.NewVerifier(ctx, auth.Config{
		Issuer:   srv.Issuer(),
		Audience: "tatara-chat",
	})
	require.NoError(t, err)

	r := chi.NewRouter()
	r.Use(auth.Middleware(v, nil, nil))
	r.Get("/me", func(w http.ResponseWriter, req *http.Request) {
		c, ok := auth.ClaimsFromContext(req.Context())
		require.True(t, ok)
		_, _ = w.Write([]byte(c.Subject))
	})

	tok := srv.SignTypedToken(t, testjwks.Claims{
		Issuer:   srv.Issuer(),
		Audience: []string{"tatara-chat"},
		Subject:  "user-1",
	})

	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "user-1", rec.Body.String())
}

func TestMiddleware_MissingTokenReturns401(t *testing.T) {
	srv := testjwks.NewServer(t)
	v, err := auth.NewVerifier(context.Background(), auth.Config{
		Issuer: srv.Issuer(), Audience: "tatara-chat",
	})
	require.NoError(t, err)

	r := chi.NewRouter()
	r.Use(auth.Middleware(v, nil, nil))
	r.Get("/me", func(w http.ResponseWriter, _ *http.Request) {})

	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, `Bearer realm="tatara-chat"`, rec.Header().Get("WWW-Authenticate"))
}

func TestMiddleware_InvalidTokenReturns401(t *testing.T) {
	srv := testjwks.NewServer(t)
	v, err := auth.NewVerifier(context.Background(), auth.Config{
		Issuer: srv.Issuer(), Audience: "tatara-chat",
	})
	require.NoError(t, err)

	r := chi.NewRouter()
	r.Use(auth.Middleware(v, nil, nil))
	r.Get("/me", func(w http.ResponseWriter, _ *http.Request) {})

	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, `Bearer realm="tatara-chat"`, rec.Header().Get("WWW-Authenticate"))
}

// TestMiddleware_401ResponseIsJSONEnvelope verifies that both the missing-token
// and invalid-token 401 paths return application/json with the {error} envelope,
// matching the unified JSON error contract (not text/plain from http.Error).
func TestMiddleware_401ResponseIsJSONEnvelope(t *testing.T) {
	srv := testjwks.NewServer(t)
	v, err := auth.NewVerifier(context.Background(), auth.Config{
		Issuer: srv.Issuer(), Audience: "tatara-chat",
	})
	require.NoError(t, err)

	cases := []struct {
		name string
		req  func() *http.Request
	}{
		{
			name: "missing token",
			req: func() *http.Request {
				return httptest.NewRequest(http.MethodGet, "/", nil)
			},
		},
		{
			name: "invalid token",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.Header.Set("Authorization", "Bearer not-a-jwt")
				return r
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router := chi.NewRouter()
			router.Use(auth.Middleware(v, nil, nil))
			router.Get("/", func(w http.ResponseWriter, _ *http.Request) {})

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, tc.req())

			require.Equal(t, http.StatusUnauthorized, rec.Code)
			require.Contains(t, rec.Header().Get("Content-Type"), "application/json",
				"401 response must be application/json, not text/plain")
			var body map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body),
				"401 body must be valid JSON")
			require.NotEmpty(t, body["error"], "401 JSON body must have an 'error' field")
		})
	}
}

// TestMiddleware_AuthCounterIncrements verifies that tatara_chat_auth_total is
// incremented for each auth outcome (hard rule 13).
func TestMiddleware_AuthCounterIncrements(t *testing.T) {
	srv := testjwks.NewServer(t)
	ctx := context.Background()

	v, err := auth.NewVerifier(ctx, auth.Config{
		Issuer:   srv.Issuer(),
		Audience: "tatara-chat",
	})
	require.NoError(t, err)

	reg := prometheus.NewRegistry()

	r := chi.NewRouter()
	r.Use(auth.Middleware(v, nil, reg))
	r.Get("/", func(w http.ResponseWriter, _ *http.Request) {})

	// missing_token
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	// invalid_scheme
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Basic abc")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	// invalid_token
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	// accepted
	tok := srv.SignTypedToken(t, testjwks.Claims{
		Issuer:   srv.Issuer(),
		Audience: []string{"tatara-chat"},
		Subject:  "user-1",
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	mfs, err := reg.Gather()
	require.NoError(t, err)

	counts := map[string]float64{}
	for _, mf := range mfs {
		if mf.GetName() == "tatara_chat_auth_total" {
			for _, m := range mf.GetMetric() {
				for _, lp := range m.GetLabel() {
					if lp.GetName() == "result" {
						counts[lp.GetValue()] += m.GetCounter().GetValue()
					}
				}
			}
		}
	}
	require.Equal(t, float64(1), counts["missing_token"], "missing_token counter")
	require.Equal(t, float64(1), counts["invalid_scheme"], "invalid_scheme counter")
	require.Equal(t, float64(1), counts["invalid_token"], "invalid_token counter")
	require.Equal(t, float64(1), counts["accepted"], "accepted counter")
}

// TestMiddleware_RejectionLogCarriesStructuredFields verifies that an auth
// rejection WARN log carries action, request_id, and reason fields (hard rule 12).
func TestMiddleware_RejectionLogCarriesStructuredFields(t *testing.T) {
	srv := testjwks.NewServer(t)
	v, err := auth.NewVerifier(context.Background(), auth.Config{
		Issuer: srv.Issuer(), Audience: "tatara-chat",
	})
	require.NoError(t, err)

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// Inject a request_id via WithRequestID before the middleware sees the request.
	rid := "test-request-id-42"
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auth.WithRequestID(req.Context(), rid)
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Use(auth.Middleware(v, logger, nil))
	r.Get("/", func(w http.ResponseWriter, _ *http.Request) {})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusUnauthorized, rec.Code)

	var entry map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
	require.Equal(t, "auth_reject", entry["action"], "action field must be present")
	require.Equal(t, rid, entry["request_id"], "request_id field must be present")
	require.NotEmpty(t, entry["reason"], "reason field must be present")
}
