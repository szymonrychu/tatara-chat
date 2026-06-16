package obs

import (
	"context"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// ShutdownFunc is a function that shuts down a tracer provider and flushes any pending spans.
type ShutdownFunc func(context.Context) error

// TracerProvider returns a noop provider. HTTP request spans are not yet wired
// (no otelhttp middleware); setting up a real OTLP exporter without instrumenting
// the HTTP handler produces a running batcher with zero spans, misleading operators
// who set OTLP_ENDPOINT. Deferred to a follow-up that also adds
// go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp and wraps the
// chi router. See MEMORY.md 2026-06-16.
func TracerProvider(_ context.Context, _, _ string) (trace.TracerProvider, ShutdownFunc, error) {
	return noop.NewTracerProvider(), func(context.Context) error { return nil }, nil
}
