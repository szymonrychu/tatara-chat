package obs_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/szymonrychu/tatara-chat/internal/obs"
)

// TestTracerProvider_AlwaysNoop verifies that TracerProvider always returns a
// noop provider regardless of the endpoint argument. The OTLP exporter was
// removed because no HTTP spans are produced (otelhttp not yet wired), so
// allocating a real batcher flush goroutine is misleading to operators who set
// OTLP_ENDPOINT expecting traces. See MEMORY.md 2026-06-16.
func TestTracerProvider_AlwaysNoop(t *testing.T) {
	for _, endpoint := range []string{"", "localhost:4318", "some-collector:4318"} {
		tp, shutdown, err := obs.TracerProvider(context.Background(), endpoint, "tatara-chat")
		require.NoError(t, err)
		require.NotNil(t, tp)
		t.Cleanup(func() { _ = shutdown(context.Background()) })

		_, ok := tp.(noop.TracerProvider)
		require.True(t, ok, "expected noop tracer provider (endpoint=%q)", endpoint)
	}
}
