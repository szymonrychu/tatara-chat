// Package chat provides the agent chat subsystem: named rooms, participants
// with server-generated UUID identity, and an append-only message log with
// per-participant read cursors.
package chat

import (
	"errors"
	"time"
)

// ErrNotFound is returned when a room or participant does not exist.
var ErrNotFound = errors.New("not found")

// ErrRoomArchived is returned when writing to an archived room.
var ErrRoomArchived = errors.New("room is archived")

// ErrBadCursor is returned when a pagination cursor cannot be decoded.
var ErrBadCursor = errors.New("invalid cursor")

// Room is a named chat instance.
type Room struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	CreatedBy      string    `json:"created_by"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	LastActivityAt time.Time `json:"last_activity_at"`
}

// Participant is an agent enrolled in a room. ID is server-generated and is
// the handle the agent uses to send and poll. Name is a display label only.
type Participant struct {
	ID         string     `json:"id"`
	RoomID     string     `json:"room_id"`
	Name       string     `json:"name"`
	Role       string     `json:"role"`
	JoinedAt   time.Time  `json:"joined_at"`
	LeftAt     *time.Time `json:"left_at,omitempty"`
	LastSeenID int64      `json:"last_seen_id"`
}

// Message is one entry in a room's append-only log. TargetID nil means the
// message went to the whole room; a non-nil TargetID is a direct message.
// AuthorID is nil for system-generated lifecycle notices.
type Message struct {
	ID         int64     `json:"id"`
	RoomID     string    `json:"room_id"`
	AuthorID   *string   `json:"author_id,omitempty"`
	AuthorName string    `json:"author_name"`
	TargetID   *string   `json:"target_id,omitempty"`
	Kind       string    `json:"kind"`
	Body       string    `json:"body"`
	CreatedAt  time.Time `json:"created_at"`
}

// Handoff is a compact continuation summary for one work item, keyed by the
// wrapper's stable-per-issue CONVERSATION_OBJECT_KEY. There is one current
// handoff per key (UNIQUE + upsert, latest wins) and no status column -
// "open" is existence; refine deletes handoffs that are stale or done.
type Handoff struct {
	ID         string    `json:"id"`
	HandoffKey string    `json:"handoff_key"`
	Project    string    `json:"project"`
	Repo       string    `json:"repo,omitempty"`
	Kind       string    `json:"kind,omitempty"`
	CreatedBy  string    `json:"created_by"`
	Body       string    `json:"body"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// filterVisible returns the messages visible to the participant id: global
// messages plus direct messages sent to or by the participant.
func filterVisible(msgs []Message, pid string) []Message {
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		switch {
		case m.TargetID == nil:
			out = append(out, m)
		case *m.TargetID == pid:
			out = append(out, m)
		case m.AuthorID != nil && *m.AuthorID == pid:
			out = append(out, m)
		}
	}
	return out
}
