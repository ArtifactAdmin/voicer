package server

import "testing"

func TestNormalizeParticipantName(t *testing.T) {
	t.Parallel()

	if got := normalizeParticipantName("   "); got != "Guest" {
		t.Fatalf("expected Guest fallback, got %q", got)
	}

	if got := normalizeParticipantName("  Alice & Bob  "); got != "Alice  Bob" {
		t.Fatalf("expected sanitized name, got %q", got)
	}
}

func TestNormalizeRoomName(t *testing.T) {
	t.Parallel()

	if got := normalizeRoomName(" General Voice "); got != "general-voice" {
		t.Fatalf("expected general-voice, got %q", got)
	}

	if got := normalizeRoomName("!!!"); got != defaultRoomName {
		t.Fatalf("expected default room, got %q", got)
	}
}

func TestNormalizeChatMessage(t *testing.T) {
	t.Parallel()

	if got := normalizeChatMessage("   \n\t  "); got != "" {
		t.Fatalf("expected empty chat for whitespace only input, got %q", got)
	}

	if got := normalizeChatMessage("hello\x00 world"); got != "hello world" {
		t.Fatalf("expected control characters removed, got %q", got)
	}

	long := ""
	for i := 0; i < maxChatLength+12; i++ {
		long += "a"
	}

	if got := normalizeChatMessage(long); len([]rune(got)) != maxChatLength {
		t.Fatalf("expected chat length capped at %d, got %d", maxChatLength, len([]rune(got)))
	}
}

func TestParticipantSnapshotsSorted(t *testing.T) {
	t.Parallel()

	room := &room{
		participants: map[string]*participant{
			"b": {id: "b", name: "Zed"},
			"a": {id: "a", name: "Ada"},
			"c": {id: "c", name: "Ada"},
		},
	}

	got := room.participantSnapshotsLocked()
	if len(got) != 3 {
		t.Fatalf("expected 3 snapshots, got %d", len(got))
	}

	if got[0].ID != "a" || got[1].ID != "c" || got[2].ID != "b" {
		t.Fatalf("unexpected order: %#v", got)
	}
}
