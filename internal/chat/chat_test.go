package chat

import "testing"

func sp(s string) *string { return &s }

func TestFilterVisible(t *testing.T) {
	me := "p-me"
	other := "p-other"
	msgs := []Message{
		{ID: 1, Body: "global", AuthorID: sp(other)},                            // global, visible
		{ID: 2, Body: "dm-to-me", AuthorID: sp(other), TargetID: sp(me)},        // dm to me, visible
		{ID: 3, Body: "dm-to-other", AuthorID: sp(me), TargetID: sp(other)},     // dm by me, visible
		{ID: 4, Body: "dm-elsewhere", AuthorID: sp(other), TargetID: sp(other)}, // hidden
		{ID: 5, Body: "system", Kind: "system"},                                 // global system, visible
	}
	got := filterVisible(msgs, me)
	if len(got) != 4 {
		t.Fatalf("want 4 visible, got %d", len(got))
	}
	for _, m := range got {
		if m.ID == 4 {
			t.Fatalf("message 4 should be hidden from %s", me)
		}
	}
}
