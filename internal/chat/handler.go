package chat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// defaultPollInterval is how often a long-poll re-checks the store while
// waiting for new messages.
const defaultPollInterval = time.Second

// chatStore is the persistence surface the handler needs.
type chatStore interface {
	CreateRoom(ctx context.Context, name, createdBy string) (Room, error)
	ListRooms(ctx context.Context, status string) ([]Room, error)
	GetRoom(ctx context.Context, id string) (Room, error)
	ArchiveRoom(ctx context.Context, id string) error
	AddParticipant(ctx context.Context, roomID, name, role string) (Participant, error)
	RemoveParticipant(ctx context.Context, roomID, participantID string) error
	ListParticipants(ctx context.Context, roomID string) ([]Participant, error)
	AddMessage(ctx context.Context, roomID, authorID string, target *string, kind, body string) (Message, error)
	Poll(ctx context.Context, roomID, participantID string) ([]Message, string, bool, error)
	Log(ctx context.Context, roomID string, after, limit int64) ([]Message, int64, error)
}

var (
	validRoles = []string{"orchestrator", "implementer", "reviewer", "human"}
	validKinds = []string{"message", "system"}
)

// Handler serves the chat API.
type Handler struct {
	store        chatStore
	metrics      *Metrics
	longPollMax  time.Duration // upper bound on a poll's ?wait; 0 disables long-poll
	pollInterval time.Duration // re-check cadence while a long-poll waits
}

// NewHandler creates a chat Handler. longPollMax caps the ?wait a poll may
// request; 0 disables long-polling (every poll returns immediately).
func NewHandler(s chatStore, m *Metrics, longPollMax time.Duration) *Handler {
	return &Handler{store: s, metrics: m, longPollMax: longPollMax, pollInterval: defaultPollInterval}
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
	CreatedBy string `json:"created_by"`
}

func (h *Handler) createRoom(w http.ResponseWriter, r *http.Request) {
	var req createRoomReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid request body", "", "send JSON with a name field")
		return
	}
	if req.Name == "" {
		WriteError(w, http.StatusBadRequest, "name is required", "name", "name the room after the implementation stream")
		return
	}
	createdBy := req.CreatedBy
	if createdBy == "" {
		createdBy = "orchestrator"
	}
	rm, err := h.store.CreateRoom(r.Context(), req.Name, createdBy)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to create room", "", "")
		return
	}
	h.metrics.Rooms.WithLabelValues("created").Inc()
	WriteJSON(w, http.StatusCreated, rm)
}

func (h *Handler) listRooms(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status != "" && status != "active" && status != "archived" {
		WriteError(w, http.StatusBadRequest, "invalid status filter", "status", "status must be active or archived")
		return
	}
	rooms, err := h.store.ListRooms(r.Context(), status)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to list rooms", "", "")
		return
	}
	if rooms == nil {
		rooms = []Room{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"rooms": rooms, "count": len(rooms)})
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
	var req addParticipantReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid request body", "", "send JSON with name and role")
		return
	}
	if req.Name == "" {
		WriteError(w, http.StatusBadRequest, "name is required", "name", "give the participant a display name")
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
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "failed to add participant", "", "")
		return
	}
	h.metrics.Participants.WithLabelValues("join").Inc()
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
	var req sendMessageReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid request body", "", "send JSON with participant_id and body")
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
	kind := req.Kind
	if kind == "" {
		kind = "message"
	}
	if !slices.Contains(validKinds, kind) {
		WriteError(w, http.StatusBadRequest, "invalid kind", "kind", "kind must be message or system")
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

	ctx := r.Context()
	start := time.Now()
	deadline := start.Add(wait)
	for {
		msgs, status, hasMore, err := h.store.Poll(ctx, id, participant)
		if errors.Is(err, ErrNotFound) {
			WriteError(w, http.StatusNotFound, "room or participant not found", "participant", "join the room before polling")
			return
		}
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "failed to poll messages", "", "")
			return
		}
		// Stop waiting on an archived room: it can never receive new messages.
		if len(msgs) > 0 || wait <= 0 || status == "archived" || !time.Now().Before(deadline) {
			h.metrics.Polls.Inc()
			if wait > 0 {
				h.metrics.PollWait.Observe(time.Since(start).Seconds())
			}
			if msgs == nil {
				msgs = []Message{}
			}
			WriteJSON(w, http.StatusOK, map[string]any{"messages": msgs, "count": len(msgs), "room_status": status, "has_more": hasMore})
			return
		}
		interval := h.pollInterval
		if rem := time.Until(deadline); rem < interval {
			interval = rem
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// pollWait parses the ?wait long-poll duration, clamped to [0, longPollMax]. A
// missing or empty value yields 0 (immediate return). A malformed or negative
// value writes a 400 and returns ok=false.
func (h *Handler) pollWait(w http.ResponseWriter, r *http.Request) (time.Duration, bool) {
	v := r.URL.Query().Get("wait")
	if v == "" {
		return 0, true
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		WriteError(w, http.StatusBadRequest, "invalid wait parameter", "wait",
			"wait must be a non-negative duration like 10s")
		return 0, false
	}
	if d > h.longPollMax {
		d = h.longPollMax
	}
	return d, true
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
