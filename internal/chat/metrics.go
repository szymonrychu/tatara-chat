package chat

import "github.com/prometheus/client_golang/prometheus"

// Metrics holds the chat domain counters/gauges.
type Metrics struct {
	Rooms        *prometheus.CounterVec // op: created|archived|ttl_archived|purged
	Participants *prometheus.CounterVec // op: join|leave
	Messages     *prometheus.CounterVec // kind x scope (global|dm)
	Polls        prometheus.Counter
	Waits        *prometheus.CounterVec // long-poll outcome: immediate|hit|timeout|cancel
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
		Waits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_poll_waits_total", Help: "Long-poll waits by outcome."}, []string{"outcome"}),
		ActiveRooms: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "chat_active_rooms", Help: "Active chat rooms (sampled by the sweeper)."}),
	}
	reg.MustRegister(m.Rooms, m.Participants, m.Messages, m.Polls, m.Waits, m.ActiveRooms)
	return m
}
