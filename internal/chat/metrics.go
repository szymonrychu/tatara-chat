package chat

import "github.com/prometheus/client_golang/prometheus"

// Operation labels for chat_errors_total. These name the business action whose
// store call (or sweep) failed, so a 500/skip is attributable without grepping
// logs. Kept in one place so tests and pre-initialization stay in sync.
const (
	OpCreateRoom        = "create_room"
	OpListRooms         = "list_rooms"
	OpGetRoom           = "get_room"
	OpArchiveRoom       = "archive_room"
	OpAddParticipant    = "add_participant"
	OpListParticipants  = "list_participants"
	OpRemoveParticipant = "remove_participant"
	OpSendMessage       = "send_message"
	OpPollMessages      = "poll_messages"
	OpLog               = "log"
	OpSweepArchive      = "sweep_archive"
	OpSweepPurge        = "sweep_purge"
	OpSweepCount        = "sweep_count"
)

// errorOps is every op label, pre-initialized to zero so Gather() exposes the
// family before the first failure.
var errorOps = []string{
	OpCreateRoom, OpListRooms, OpGetRoom, OpArchiveRoom,
	OpAddParticipant, OpListParticipants, OpRemoveParticipant,
	OpSendMessage, OpPollMessages, OpLog,
	OpSweepArchive, OpSweepPurge, OpSweepCount,
}

// Metrics holds the chat domain counters/gauges.
type Metrics struct {
	Rooms        *prometheus.CounterVec // op: created|archived|ttl_archived|purged
	Participants *prometheus.CounterVec // op: join|leave
	Messages     *prometheus.CounterVec // kind x scope (global|dm)
	Polls        prometheus.Counter
	Waits        *prometheus.CounterVec // long-poll outcome: immediate|hit|timeout|cancel
	ActiveRooms  prometheus.Gauge
	Errors       *prometheus.CounterVec // op: store/sweep failures by business action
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
		Errors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "chat_errors_total", Help: "Chat store/sweep failures by business action."}, []string{"op"}),
	}
	reg.MustRegister(m.Rooms, m.Participants, m.Messages, m.Polls, m.Waits, m.ActiveRooms, m.Errors)
	for _, op := range errorOps {
		m.Errors.WithLabelValues(op)
	}
	return m
}
