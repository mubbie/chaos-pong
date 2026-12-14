package session

import (
	"strings"
	"sync"
	"testing"
)

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"  Sam  ":                         "Sam",
		"Sam\n[manager] forged log line":  "Sam[manager] for",
		"a‮evil":                          "aevil",
		"zero​width":                      "zerowidth",
		strings.Repeat("é", 40):           strings.Repeat("é", 16),
		"\t\r\n":                          "",
		"日本語の名前":                          "日本語の名前",
		"\x00\x01\x7f":                    "",
		"🏓 Pong Master 🏓 extra long text": "🏓 Pong Master 🏓 ",
	} {
		if got := cleanName(in); got != strings.TrimSpace(want) {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, strings.TrimSpace(want))
		}
	}
}

func TestHostileNameIsCleanedBeforeBroadcast(t *testing.T) {
	h := newHarness(t)
	a, _ := h.connect()
	b, _ := h.connect()
	h.send(a, "join_queue", joinQueuePayload{Name: strings.Repeat("A", 500) + "\nFORGED"})
	h.send(b, "join_queue", joinQueuePayload{Name: "Bob"})
	var start gameStartPayload
	h.read(b, "game_start", &start)
	if start.Opponent.Name != strings.Repeat("A", 16) {
		t.Fatalf("opponent name %q was not cleaned", start.Opponent.Name)
	}
	h.send(a, "join_queue", joinQueuePayload{Name: " \n\t "})
}

func TestBlankQueueNameRejected(t *testing.T) {
	h := newHarness(t)
	a, _ := h.connect()
	h.send(a, "join_queue", joinQueuePayload{Name: "​ \n"})
	var e errorPayload
	h.read(a, "error", &e)
	if e.Code != "INVALID_PAYLOAD" || h.manager.QueueSize() != 0 {
		t.Fatalf("blank name accepted: %+v", e)
	}
}

// A player repeating join_queue while another player's goroutine matches
// them must not race on the name, and must not end up queued again while
// already in the new room.
func TestRequeueWhileBeingMatched(t *testing.T) {
	h := newHarness(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		a, aID := h.connect()
		b, _ := h.connect()
		h.send(a, "join_queue", joinQueuePayload{Name: "Alice"})
		h.read(a, "queue_status", nil)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				a.WriteJSON(map[string]any{"type": "join_queue", "payload": joinQueuePayload{Name: "Renamed"}})
			}
		}()
		h.send(b, "join_queue", joinQueuePayload{Name: "Bob"})
		h.read(b, "game_start", nil)
		wg.Wait()
		h.send(a, "ping", pingPayload{}) // processed after every join_queue
		h.read(a, "pong", nil)
		if h.manager.queue.Contains(aID) {
			t.Fatal("player queued again while in a match")
		}
		a.Close()
		b.Close()
		eventually(t, "clients did not disconnect", func() bool { return h.hub.ClientCount() == 0 })
	}
}
