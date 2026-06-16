package auth

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
)

type ctxKey struct{}
type reqIDCtxKey struct{}

// ClaimsFromContext retrieves validated claims from the request context.
func ClaimsFromContext(ctx context.Context) (*Claims, bool) {
	c, ok := ctx.Value(ctxKey{}).(*Claims)
	return c, ok
}

// WithClaims stores verified claims in the context. Used in tests and by the
// auth middleware itself; exported so callers can construct context values
// without importing the unexported ctxKey type.
func WithClaims(ctx context.Context, c *Claims) context.Context {
	return context.WithValue(ctx, ctxKey{}, c)
}

// WithRequestID stores the request ID in the context so auth middleware can
// include it in rejection logs without importing httpapi (which would cycle).
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, reqIDCtxKey{}, id)
}

// requestIDFromContext reads the request ID stored by WithRequestID.
func requestIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(reqIDCtxKey{}).(string)
	return v
}

const wwwAuthenticate = `Bearer realm="tatara-chat"`

// writeError writes a JSON error envelope matching the httpapi contract.
// auth cannot import httpapi (it would create a cycle), so we duplicate
// the three-line write locally.
func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error string `json:"error"`
	}{Error: msg})
}

// Middleware returns a chi-compatible middleware that verifies the Bearer token
// and injects parsed Claims into the request context.
// reg may be nil (no metrics registered).
func Middleware(v *Verifier, log *slog.Logger, reg prometheus.Registerer) func(http.Handler) http.Handler {
	if log == nil {
		log = slog.Default()
	}
	var authTotal *prometheus.CounterVec
	if reg != nil {
		authTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tatara_chat_auth_total",
			Help: "Auth attempts by result (accepted|missing_token|invalid_scheme|invalid_token).",
		}, []string{"result"})
		reg.MustRegister(authTotal)
	}
	record := func(result string) {
		if authTotal != nil {
			authTotal.WithLabelValues(result).Inc()
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, reason := bearerToken(r)
			if raw == "" {
				log.WarnContext(r.Context(), "auth: rejected",
					"action", "auth_reject",
					"request_id", requestIDFromContext(r.Context()),
					"reason", reason,
				)
				record(reason)
				w.Header().Set("WWW-Authenticate", wwwAuthenticate)
				writeError(w, http.StatusUnauthorized, "missing bearer token")
				return
			}
			claims, err := v.Verify(r.Context(), raw)
			if err != nil {
				log.WarnContext(r.Context(), "auth: rejected",
					"action", "auth_reject",
					"request_id", requestIDFromContext(r.Context()),
					"reason", "invalid_token",
				)
				record("invalid_token")
				w.Header().Set("WWW-Authenticate", wwwAuthenticate)
				writeError(w, http.StatusUnauthorized, "invalid token")
				return
			}
			record("accepted")
			ctx := context.WithValue(r.Context(), ctxKey{}, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// bearerToken extracts the token from the Authorization header.
// Returns the token (empty on failure) and a rejection reason string.
func bearerToken(r *http.Request) (string, string) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", "missing_token"
	}
	const prefix = "Bearer "
	if len(h) < len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", "invalid_scheme"
	}
	tok := strings.TrimSpace(h[len(prefix):])
	if tok == "" {
		return "", "missing_token"
	}
	return tok, ""
}
