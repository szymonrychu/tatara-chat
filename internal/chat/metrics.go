package chat

import "github.com/prometheus/client_golang/prometheus"

// Metrics holds the chat domain counters/gauges.
type Metrics struct {
	Rooms         *prometheus.CounterVec // op: created|archived|ttl_archived|purged
	Participants  *prometheus.CounterVec // op: join|leave
	Messages      *prometheus.CounterVec // kind x scope (global|dm)
	Handoffs      *prometheus.CounterVec // op: upserted|deleted
	Polls         prometheus.Counter
	Waits         *prometheus.CounterVec // long-poll outcome: nowait|immediate|hit|timeout|cancel (nowait=no ?wait param)
	ActiveRooms   prometheus.Gauge
	StoreDuration *prometheus.HistogramVec // operation: per store op
	StoreErrors   *prometheus.CounterVec   // operation: per store op (excludes not-found)
	SweeperRuns   prometheus.Counter
	SweeperErrors *prometheus.CounterVec // phase: archive|purge|count
}

// NewMetrics registers and returns the chat metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Rooms: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_rooms_total", Help: "Chat rooms by operation."}, []string{"op"}),
		Participants: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_participants_total", Help: "Chat participant ops."}, []string{"op"}),
		Messages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_messages_total", Help: "Chat messages by kind and scope."}, []string{"kind", "scope"}),
		Handoffs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_handoffs_total", Help: "Chat handoffs by operation."}, []string{"op"}),
		Polls: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "chat_polls_total", Help: "Chat poll requests."}),
		Waits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_poll_waits_total", Help: "Long-poll waits by outcome."}, []string{"outcome"}),
		ActiveRooms: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "chat_active_rooms", Help: "Active chat rooms (sampled by the sweeper)."}),
		StoreDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "chat_store_duration_seconds", Help: "Duration of chat store operations.",
			Buckets: prometheus.DefBuckets}, []string{"operation"}),
		StoreErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_store_errors_total", Help: "Chat store operation failures (excludes not-found)."}, []string{"operation"}),
		SweeperRuns: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "chat_sweeper_runs_total", Help: "TTL/purge sweeper executions."}),
		SweeperErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_sweeper_errors_total", Help: "Sweeper failures by phase."}, []string{"phase"}),
	}
	reg.MustRegister(m.Rooms, m.Participants, m.Messages, m.Handoffs, m.Polls, m.Waits, m.ActiveRooms,
		m.StoreDuration, m.StoreErrors, m.SweeperRuns, m.SweeperErrors)
	return m
}
