package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/szymonrychu/tatara-chat/internal/auth"
	"github.com/szymonrychu/tatara-chat/internal/httpapi"
)

// chatStore is the persistence surface the handler needs.
type chatStore interface {
	CreateRoom(ctx context.Context, name, createdBy string) (Room, error)
	ListRooms(ctx context.Context, status, after string, limit int64) ([]Room, string, error)
	GetRoom(ctx context.Context, id string) (Room, error)
	ArchiveRoom(ctx context.Context, id string) error
	AddParticipant(ctx context.Context, roomID, name, role string) (Participant, error)
	RemoveParticipant(ctx context.Context, roomID, participantID string) error
	ListParticipants(ctx context.Context, roomID string) ([]Participant, error)
	AddMessage(ctx context.Context, roomID, authorID string, target *string, kind, body string) (Message, error)
	Poll(ctx context.Context, roomID, participantID string) ([]Message, string, bool, error)
	Log(ctx context.Context, roomID string, after, limit int64) ([]Message, int64, error)
	UpsertHandoff(ctx context.Context, key, project, repo, kind, createdBy, body string) (Handoff, error)
	GetHandoff(ctx context.Context, key string) (Handoff, error)
	ListHandoffs(ctx context.Context, project, repo string) ([]Handoff, error)
	DeleteHandoff(ctx context.Context, key string) error
}

var (
	validRoles = []string{"orchestrator", "implementer", "reviewer", "human"}
	validKinds = []string{"message"}
)

// bodyMargin is the slack added to a field-length cap when sizing the
// request-body reader. It covers the JSON envelope (keys, braces, quotes) and
// the other small fields in each write request, so a legitimate at-limit field
// is never rejected by MaxBytesReader before the explicit length check runs.
const bodyMargin = 1024

// WriteLimits bounds the size of write inputs so a single authenticated client
// cannot persist unbounded data (mirrors the read-side caps in Limits). Both
// are measured in bytes, consistent with TEXT storage; no rune counting.
type WriteLimits struct {
	MaxMessageBytes int64 // max length of a message body
	MaxNameLen      int64 // max length of a room or participant name
}

// DefaultWriteLimits returns the write limits used when none are configured.
func DefaultWriteLimits() WriteLimits {
	return WriteLimits{MaxMessageBytes: 16384, MaxNameLen: 256}
}

// LongPollLimits bounds the optional blocking (long-poll) behavior of the
// message poll endpoint. MaxWait caps how long a single ?wait request may block
// before returning an empty page; 0 disables long-poll, so a ?wait is clamped
// to an ordinary non-blocking poll. Interval is how often the handler re-polls
// the store while waiting (the latency vs database-load trade-off); it must be
// > 0 whenever MaxWait > 0.
type LongPollLimits struct {
	MaxWait  time.Duration
	Interval time.Duration
}

// DefaultLongPollLimits returns the long-poll bounds used when none are configured.
func DefaultLongPollLimits() LongPollLimits {
	return LongPollLimits{MaxWait: 30 * time.Second, Interval: time.Second}
}

// Handler serves the chat API.
type Handler struct {
	store    chatStore
	metrics  *Metrics
	limits   WriteLimits
	longPoll LongPollLimits
	logger   *slog.Logger
}

// NewHandler creates a chat Handler. m must not be nil; call NewMetrics to
// create one. A nil logger falls back to slog.Default (mirroring NewSweeper).
func NewHandler(s chatStore, m *Metrics, limits WriteLimits, longPoll LongPollLimits, log *slog.Logger) *Handler {
	if m == nil {
		panic("chat.NewHandler: metrics must not be nil")
	}
	if log == nil {
		log = slog.Default()
	}
	return &Handler{store: s, metrics: m, limits: limits, longPoll: longPoll, logger: log}
}

// logAction emits one INFO business-action record (hard rule 12) for a
// successful mutating handler. It always carries the request-scoped request_id
// and authenticated user (empty when auth is disabled), then the
// action-specific fields the caller appends (resource_id and friends).
func (h *Handler) logAction(ctx context.Context, action string, args ...any) {
	user := ""
	if claims, ok := auth.ClaimsFromContext(ctx); ok {
		user = claims.Subject
	}
	fields := append([]any{
		"request_id", httpapi.RequestIDFromContext(ctx),
		"user", user,
		"action", action,
	}, args...)
	h.logger.InfoContext(ctx, "chat: "+action, fields...)
}

// limitBody wraps the request body so a payload larger than max bytes is
// rejected before it is fully buffered.
func limitBody(w http.ResponseWriter, r *http.Request, maxBytes int64) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
}

// decodeBody decodes JSON from r.Body into dst. When the body exceeds the
// MaxBytesReader cap it returns a "body is too long" 400 directly; other
// decode errors return "invalid request body". Returns true on success.
func decodeBody(w http.ResponseWriter, r *http.Request, dst any, hint string) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			WriteError(w, http.StatusBadRequest, "body is too long", "",
				fmt.Sprintf("body exceeds %d bytes", mbe.Limit))
			return false
		}
		WriteError(w, http.StatusBadRequest, "invalid request body", "", hint)
		return false
	}
	return true
}

// Routes registers chat routes on r.
func (h *Handler) Routes(r chi.Router) {
	r.Post("/rooms", h.createRoom)
	r.Get("/rooms", h.listRooms)
	r.Get("/rooms/{id}", h.getRoom)
	r.Delete("/rooms/{id}", h.archiveRoom)
	r.Post("/rooms/{id}/participants", h.addParticipant)
	r.Get("/rooms/{id}/participants", h.listParticipants)
	r.Delete("/rooms/{id}/participants/{participantId}", h.removeParticipant)
	r.Post("/rooms/{id}/messages", h.sendMessage)
	r.Get("/rooms/{id}/messages", h.pollMessages)
	r.Get("/rooms/{id}/log", h.log)
	r.Post("/handoffs", h.upsertHandoff)
	r.Get("/handoffs", h.listHandoffs)
	r.Get("/handoffs/{handoff_key}", h.getHandoff)
	r.Delete("/handoffs/{handoff_key}", h.deleteHandoff)
}

// validRoomID returns the room id from the URL, or "" (and writes 404) if it
// is not a valid UUID - keeps malformed ids out of the store's SQL.
func validRoomID(w http.ResponseWriter, r *http.Request) string {
	id := chi.URLParam(r, "id")
	if _, err := uuid.Parse(id); err != nil {
		WriteError(w, http.StatusNotFound, "room not found", "id", "check the room id")
		return ""
	}
	return id
}

type createRoomReq struct {
	Name      string `json:"name"`
	CreatedBy string `json:"created_by"` // ignored when OIDC claims are present; derived from claims instead
}

func (h *Handler) createRoom(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r, h.limits.MaxNameLen+bodyMargin)
	var req createRoomReq
	if !decodeBody(w, r, &req, "send JSON with a name field") {
		return
	}
	if req.Name == "" {
		WriteError(w, http.StatusBadRequest, "name is required", "name", "name the room after the implementation stream")
		return
	}
	if int64(len(req.Name)) > h.limits.MaxNameLen {
		WriteError(w, http.StatusBadRequest, "name is too long", "name",
			fmt.Sprintf("name exceeds %d bytes", h.limits.MaxNameLen))
		return
	}
	// Derive created_by from the verified identity when claims are present.
	// Falls through to the request body only when auth middleware is disabled
	// (e.g. local dev), with "orchestrator" as the last-resort default.
	createdBy := ""
	if claims, ok := auth.ClaimsFromContext(r.Context()); ok {
		createdBy = claims.PreferredUsername
		if createdBy == "" {
			createdBy = claims.Subject
		}
	}
	if createdBy == "" {
		createdBy = req.CreatedBy
	}
	if createdBy == "" {
		createdBy = "orchestrator"
	}
	rm, err := h.store.CreateRoom(r.Context(), req.Name, createdBy)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to create room", "", "")
		return
	}
	h.metrics.Rooms.WithLabelValues("created").Inc()
	h.logAction(r.Context(), "room_created", "resource_id", rm.ID, "created_by", rm.CreatedBy)
	WriteJSON(w, http.StatusCreated, rm)
}

func (h *Handler) listRooms(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status != "" && status != "active" && status != "archived" {
		WriteError(w, http.StatusBadRequest, "invalid status filter", "status", "status must be active or archived")
		return
	}
	after := r.URL.Query().Get("after")
	limit, ok := queryInt(w, r, "limit")
	if !ok {
		return
	}
	rooms, next, err := h.store.ListRooms(r.Context(), status, after, limit)
	if errors.Is(err, ErrBadCursor) {
		WriteError(w, http.StatusBadRequest, "invalid after cursor", "after", "use the next value from a prior page")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to list rooms", "", "")
		return
	}
	if rooms == nil {
		rooms = []Room{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"rooms": rooms, "count": len(rooms), "next": next})
}

func (h *Handler) getRoom(w http.ResponseWriter, r *http.Request) {
	id := validRoomID(w, r)
	if id == "" {
		return
	}
	rm, err := h.store.GetRoom(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "room not found", "id", "check the room id")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to fetch room", "", "")
		return
	}
	parts, err := h.store.ListParticipants(r.Context(), id)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to fetch participants", "", "")
		return
	}
	if parts == nil {
		parts = []Participant{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"room": rm, "participants": parts})
}

func (h *Handler) archiveRoom(w http.ResponseWriter, r *http.Request) {
	id := validRoomID(w, r)
	if id == "" {
		return
	}
	err := h.store.ArchiveRoom(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "room not found", "id", "check the room id")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to archive room", "", "")
		return
	}
	h.metrics.Rooms.WithLabelValues("archived").Inc()
	h.logAction(r.Context(), "room_archived", "resource_id", id)
	w.WriteHeader(http.StatusNoContent)
}

type addParticipantReq struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

func (h *Handler) addParticipant(w http.ResponseWriter, r *http.Request) {
	id := validRoomID(w, r)
	if id == "" {
		return
	}
	limitBody(w, r, h.limits.MaxNameLen+bodyMargin)
	var req addParticipantReq
	if !decodeBody(w, r, &req, "send JSON with name and role") {
		return
	}
	if req.Name == "" {
		WriteError(w, http.StatusBadRequest, "name is required", "name", "give the participant a display name")
		return
	}
	if int64(len(req.Name)) > h.limits.MaxNameLen {
		WriteError(w, http.StatusBadRequest, "name is too long", "name",
			fmt.Sprintf("name exceeds %d bytes", h.limits.MaxNameLen))
		return
	}
	role := req.Role
	if role == "" {
		role = "implementer"
	}
	if !slices.Contains(validRoles, role) {
		WriteError(w, http.StatusBadRequest, "invalid role", "role",
			"role must be one of: orchestrator, implementer, reviewer, human")
		return
	}
	p, err := h.store.AddParticipant(r.Context(), id, req.Name, role)
	if errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "room not found", "id", "check the room id")
		return
	}
	if errors.Is(err, ErrRoomArchived) {
		WriteError(w, http.StatusConflict, "room is archived", "id", "the room is closed; participants can no longer join")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to add participant", "", "")
		return
	}
	h.metrics.Participants.WithLabelValues("join").Inc()
	h.logAction(r.Context(), "participant_joined", "resource_id", id, "participant_id", p.ID, "role", p.Role)
	WriteJSON(w, http.StatusCreated, p)
}

func (h *Handler) listParticipants(w http.ResponseWriter, r *http.Request) {
	id := validRoomID(w, r)
	if id == "" {
		return
	}
	if _, err := h.store.GetRoom(r.Context(), id); errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "room not found", "id", "check the room id")
		return
	}
	parts, err := h.store.ListParticipants(r.Context(), id)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to list participants", "", "")
		return
	}
	if parts == nil {
		parts = []Participant{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"participants": parts, "count": len(parts)})
}

func (h *Handler) removeParticipant(w http.ResponseWriter, r *http.Request) {
	id := validRoomID(w, r)
	if id == "" {
		return
	}
	pid := chi.URLParam(r, "participantId")
	if _, err := uuid.Parse(pid); err != nil {
		WriteError(w, http.StatusNotFound, "participant not found", "participantId", "check the participant id")
		return
	}
	err := h.store.RemoveParticipant(r.Context(), id, pid)
	if errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "participant not found", "participantId", "check the participant id")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to remove participant", "", "")
		return
	}
	h.metrics.Participants.WithLabelValues("leave").Inc()
	h.logAction(r.Context(), "participant_left", "resource_id", id, "participant_id", pid)
	w.WriteHeader(http.StatusNoContent)
}

type sendMessageReq struct {
	ParticipantID string  `json:"participant_id"`
	Target        *string `json:"target"`
	Kind          string  `json:"kind"`
	Body          string  `json:"body"`
}

func (h *Handler) sendMessage(w http.ResponseWriter, r *http.Request) {
	id := validRoomID(w, r)
	if id == "" {
		return
	}
	limitBody(w, r, h.limits.MaxMessageBytes+bodyMargin)
	var req sendMessageReq
	if !decodeBody(w, r, &req, "send JSON with participant_id and body") {
		return
	}
	if _, err := uuid.Parse(req.ParticipantID); err != nil {
		WriteError(w, http.StatusBadRequest, "participant_id is required", "participant_id", "use the id returned when the participant joined")
		return
	}
	if req.Body == "" {
		WriteError(w, http.StatusBadRequest, "body is required", "body", "provide message text")
		return
	}
	if int64(len(req.Body)) > h.limits.MaxMessageBytes {
		WriteError(w, http.StatusBadRequest, "body is too long", "body",
			fmt.Sprintf("body exceeds %d bytes", h.limits.MaxMessageBytes))
		return
	}
	kind := req.Kind
	if kind == "" {
		kind = "message"
	}
	if !slices.Contains(validKinds, kind) {
		WriteError(w, http.StatusBadRequest, "invalid kind", "kind", "kind must be message")
		return
	}
	if req.Target != nil {
		if *req.Target == "" {
			req.Target = nil
		} else if _, err := uuid.Parse(*req.Target); err != nil {
			WriteError(w, http.StatusBadRequest, "invalid target", "target", "target must be a participant id")
			return
		}
	}
	m, err := h.store.AddMessage(r.Context(), id, req.ParticipantID, req.Target, kind, req.Body)
	if errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "room or participant not found", "participant_id", "join the room before sending")
		return
	}
	if errors.Is(err, ErrRoomArchived) {
		WriteError(w, http.StatusConflict, "room is archived", "id", "the room is closed; messages can no longer be posted")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to send message", "", "")
		return
	}
	scope := "global"
	if m.TargetID != nil {
		scope = "dm"
	}
	h.metrics.Messages.WithLabelValues(m.Kind, scope).Inc()
	fields := []any{"resource_id", id, "message_id", m.ID, "participant_id", req.ParticipantID, "kind", m.Kind, "scope", scope}
	if m.TargetID != nil {
		fields = append(fields, "target", *m.TargetID)
	}
	h.logAction(r.Context(), "message_sent", fields...)
	WriteJSON(w, http.StatusCreated, m)
}

func (h *Handler) pollMessages(w http.ResponseWriter, r *http.Request) {
	id := validRoomID(w, r)
	if id == "" {
		return
	}
	participant := r.URL.Query().Get("participant")
	if _, err := uuid.Parse(participant); err != nil {
		WriteError(w, http.StatusBadRequest, "participant query parameter is required", "participant",
			"provide ?participant=<your participant id>")
		return
	}
	wait, ok := h.pollWait(w, r)
	if !ok {
		return
	}
	msgs, status, hasMore, err := h.pollWithWait(r.Context(), id, participant, wait)
	if errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "room or participant not found", "participant", "join the room before polling")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to poll messages", "", "")
		return
	}
	h.metrics.Polls.Inc()
	if msgs == nil {
		msgs = []Message{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"messages": msgs, "count": len(msgs), "room_status": status, "has_more": hasMore})
}

// pollWait reads the optional ?wait long-poll duration. Absent or empty yields
// 0, a single non-blocking poll (the historical behavior). A malformed or
// negative value writes a 400 and returns ok=false. A value above the
// configured MaxWait is silently clamped to it.
func (h *Handler) pollWait(w http.ResponseWriter, r *http.Request) (time.Duration, bool) {
	v := r.URL.Query().Get("wait")
	if v == "" {
		return 0, true
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		WriteError(w, http.StatusBadRequest, "invalid wait parameter", "wait",
			"wait must be a non-negative Go duration like 30s")
		return 0, false
	}
	if d > h.longPoll.MaxWait {
		d = h.longPoll.MaxWait
	}
	return d, true
}

// pollWithWait performs one immediate poll and, when wait > 0 and that poll
// found nothing, keeps re-polling at the configured interval until a message
// arrives, the wait elapses, or the client disconnects. Each re-poll is an
// independent store call that holds no database connection between ticks; an
// empty poll never advances the cursor, so re-polling is loss-free. A timed-out
// or cancelled wait returns an empty page, identical to a non-blocking poll.
func (h *Handler) pollWithWait(ctx context.Context, roomID, participant string, wait time.Duration) ([]Message, string, bool, error) {
	msgs, status, hasMore, err := h.store.Poll(ctx, roomID, participant)
	if err != nil {
		return msgs, status, hasMore, err
	}
	if wait <= 0 {
		h.metrics.Waits.WithLabelValues("nowait").Inc()
		return msgs, status, hasMore, err
	}
	if len(msgs) > 0 || hasMore {
		h.metrics.Waits.WithLabelValues("immediate").Inc()
		return msgs, status, hasMore, nil
	}

	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(h.longPoll.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			h.metrics.Waits.WithLabelValues("cancel").Inc()
			// The client is gone (disconnect or server shutdown): do NOT issue a
			// final Poll. A Poll on a detached/background context would advance
			// the participant cursor over any message that just arrived while the
			// response is discarded, silently losing that message; it would also
			// run unbounded DB work right as the server is draining. Return the
			// last empty page, preserving the loss-free re-poll invariant.
			return msgs, status, hasMore, nil
		case <-deadline.C:
			h.metrics.Waits.WithLabelValues("timeout").Inc()
			// Refresh room_status via a non-cursor-advancing GetRoom so a
			// message that arrived just before the deadline is not silently
			// consumed (matches the loss-free invariant of the cancel branch).
			if rm, e2 := h.store.GetRoom(ctx, roomID); e2 == nil {
				status = rm.Status
			}
			return msgs, status, hasMore, nil
		case <-ticker.C:
			msgs, status, hasMore, err = h.store.Poll(ctx, roomID, participant)
			if err != nil {
				return nil, "", false, err
			}
			if len(msgs) > 0 || hasMore {
				h.metrics.Waits.WithLabelValues("hit").Inc()
				return msgs, status, hasMore, nil
			}
		}
	}
}

func (h *Handler) log(w http.ResponseWriter, r *http.Request) {
	id := validRoomID(w, r)
	if id == "" {
		return
	}
	after, ok := queryInt(w, r, "after")
	if !ok {
		return
	}
	limit, ok := queryInt(w, r, "limit")
	if !ok {
		return
	}
	msgs, next, err := h.store.Log(r.Context(), id, after, limit)
	if errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "room not found", "id", "check the room id")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to fetch log", "", "")
		return
	}
	if msgs == nil {
		msgs = []Message{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"messages": msgs, "count": len(msgs), "next": next})
}

type upsertHandoffReq struct {
	HandoffKey string `json:"handoff_key"`
	Project    string `json:"project"`
	Repo       string `json:"repo"`
	Kind       string `json:"kind"`
	Body       string `json:"body"`
}

// upsertHandoff creates or overwrites the handoff for handoff_key (latest
// wins). created_by is derived from the verified OIDC identity, matching
// createRoom, so a request body cannot spoof authorship.
func (h *Handler) upsertHandoff(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r, h.limits.MaxMessageBytes+bodyMargin)
	var req upsertHandoffReq
	if !decodeBody(w, r, &req, "send JSON with handoff_key, project, and body") {
		return
	}
	if req.HandoffKey == "" {
		WriteError(w, http.StatusBadRequest, "handoff_key is required", "handoff_key", "use the wrapper's CONVERSATION_OBJECT_KEY")
		return
	}
	if int64(len(req.HandoffKey)) > h.limits.MaxNameLen {
		WriteError(w, http.StatusBadRequest, "handoff_key is too long", "handoff_key",
			fmt.Sprintf("handoff_key exceeds %d bytes", h.limits.MaxNameLen))
		return
	}
	if req.Project == "" {
		WriteError(w, http.StatusBadRequest, "project is required", "project", "name the project this handoff belongs to")
		return
	}
	if req.Body == "" {
		WriteError(w, http.StatusBadRequest, "body is required", "body", "provide a compact continuation summary")
		return
	}
	if int64(len(req.Body)) > h.limits.MaxMessageBytes {
		WriteError(w, http.StatusBadRequest, "body is too long", "body",
			fmt.Sprintf("body exceeds %d bytes", h.limits.MaxMessageBytes))
		return
	}
	createdBy := ""
	if claims, ok := auth.ClaimsFromContext(r.Context()); ok {
		createdBy = claims.PreferredUsername
		if createdBy == "" {
			createdBy = claims.Subject
		}
	}
	if createdBy == "" {
		createdBy = "orchestrator"
	}
	hf, err := h.store.UpsertHandoff(r.Context(), req.HandoffKey, req.Project, req.Repo, req.Kind, createdBy, req.Body)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to upsert handoff", "", "")
		return
	}
	h.metrics.Handoffs.WithLabelValues("upserted").Inc()
	h.logAction(r.Context(), "handoff_upserted", "resource_id", hf.HandoffKey, "project", hf.Project, "created_by", hf.CreatedBy)
	WriteJSON(w, http.StatusCreated, hf)
}

func (h *Handler) getHandoff(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "handoff_key")
	hf, err := h.store.GetHandoff(r.Context(), key)
	if errors.Is(err, ErrNotFound) {
		WriteError(w, http.StatusNotFound, "handoff not found", "handoff_key", "check the handoff key")
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to fetch handoff", "", "")
		return
	}
	WriteJSON(w, http.StatusOK, hf)
}

func (h *Handler) listHandoffs(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	if project == "" {
		WriteError(w, http.StatusBadRequest, "project is required", "project", "pass ?project=<name>")
		return
	}
	repo := r.URL.Query().Get("repo")
	hs, err := h.store.ListHandoffs(r.Context(), project, repo)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to list handoffs", "", "")
		return
	}
	if hs == nil {
		hs = []Handoff{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"handoffs": hs, "count": len(hs)})
}

func (h *Handler) deleteHandoff(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "handoff_key")
	if err := h.store.DeleteHandoff(r.Context(), key); err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to delete handoff", "", "")
		return
	}
	h.metrics.Handoffs.WithLabelValues("deleted").Inc()
	h.logAction(r.Context(), "handoff_deleted", "resource_id", key)
	w.WriteHeader(http.StatusNoContent)
}

// queryInt parses a non-negative integer query parameter. A missing or empty
// value yields 0 (the store applies its default). A malformed value writes a
// 400 and returns ok=false.
func queryInt(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		WriteError(w, http.StatusBadRequest, "invalid "+name+" parameter", name, "must be a non-negative integer")
		return 0, false
	}
	return n, true
}
