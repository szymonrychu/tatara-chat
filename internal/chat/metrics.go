package chat

import "github.com/prometheus/client_golang/prometheus"

// Metrics holds the chat domain counters/gauges.
type Metrics struct {
	Rooms        *prometheus.CounterVec // op: created|archived|ttl_archived
	Participants *prometheus.CounterVec // op: join|leave
	Messages     *prometheus.CounterVec // kind x scope (global|dm)
	Polls        prometheus.Counter
	PollWait     prometheus.Histogram // seconds a long-poll held before returning
	ActiveRooms  prometheus.Gauge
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
		Polls: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "chat_polls_total", Help: "Chat poll requests."}),
		PollWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "chat_poll_wait_seconds", Help: "Seconds a long-poll held before returning.",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 20, 30}}),
		ActiveRooms: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "chat_active_rooms", Help: "Active chat rooms (sampled by the sweeper)."}),
	}
	reg.MustRegister(m.Rooms, m.Participants, m.Messages, m.Polls, m.PollWait, m.ActiveRooms)
	return m
}
