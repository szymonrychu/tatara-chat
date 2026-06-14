package auth

import "github.com/prometheus/client_golang/prometheus"

// Rejection reasons for chat_auth_rejections_total. missing_token and
// invalid_scheme come from a malformed Authorization header; invalid_token is a
// present-but-unverifiable bearer token (bad signature, audience, expiry).
const (
	reasonMissingToken  = "missing_token"
	reasonInvalidScheme = "invalid_scheme"
	reasonInvalidToken  = "invalid_token"
)

var rejectionReasons = []string{reasonMissingToken, reasonInvalidScheme, reasonInvalidToken}

// Metrics holds the auth middleware counters.
type Metrics struct {
	Rejections *prometheus.CounterVec // reason: missing_token|invalid_scheme|invalid_token
}

// NewMetrics registers and returns the auth metrics on reg. A nil reg makes
// registration a no-op (mirrors the domain metric structs); the reasons are
// pre-initialized to zero so the family is exposed before the first rejection.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Rejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_auth_rejections_total",
			Help: "Bearer-token auth rejections by reason.",
		}, []string{"reason"}),
	}
	if reg != nil {
		reg.MustRegister(m.Rejections)
	}
	for _, reason := range rejectionReasons {
		m.Rejections.WithLabelValues(reason)
	}
	return m
}

func (m *Metrics) incRejection(reason string) {
	if m != nil {
		m.Rejections.WithLabelValues(reason).Inc()
	}
}
