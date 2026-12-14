package session

import (
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mubbie/chaos-pong/backend/internal/game"
)

// startedMatch starts a private match to 5 and returns both players and the
// room ID. The match is still in its countdown.
func startedMatch(h *harness) (a, b *websocket.Conn, aID, bID, roomID string) {
	h.t.Helper()
	a, aID = h.connect()
	b, bID = h.connect()
	h.send(a, "create_private", createPrivatePayload{Name: "A", ScoreToWin: 5})
	var lobby privateLobbyCreatedPayload
	h.read(a, "private_lobby_created", &lobby)
	h.send(b, "join_private", joinPrivatePayload{Name: "B", Code: lobby.Code})
	var start gameStartPayload
	h.read(a, "game_start", &start)
	h.read(b, "game_start", nil)
	return a, b, aID, bID, start.RoomID
}

// next returns the type of the first message that is one of kinds.
func (h *harness) next(c *websocket.Conn, kinds ...string) string {
	h.t.Helper()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var msg struct{ Type string }
		if err := c.ReadJSON(&msg); err != nil {
			h.t.Fatalf("waiting for %v: %v", kinds, err)
		}
		for _, k := range kinds {
			if msg.Type == k {
				return k
			}
		}
	}
}

// waitFor polls cond for up to d and reports whether it became true.
func waitFor(d time.Duration, cond func() bool) bool {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// A spectator who joins as the match ends must still be told it ended,
// after being told it started, and must not be left pointing at the room.
func TestSpectatorJoiningAsMatchEndsIsToldItEnded(t *testing.T) {
	h := newHarness(t)
	_, _, _, _, roomID := startedMatch(h)
	room := h.manager.GetRoom(roomID)
	spec, specID := h.connect()

	h.manager.testHook = func(point string) {
		if point != "spectate:before-start" {
			return
		}
		go room.ForceFinish(5, 0)
		// Give the end-of-match callback time to run if nothing holds it back.
		time.Sleep(100 * time.Millisecond)
	}
	h.send(spec, "spectate_match", spectateMatchPayload{RoomID: roomID})
	h.read(spec, "game_start", nil)
	h.read(spec, "game_end", nil)
	eventually(t, "spectator still attached to the finished room", func() bool {
		c := h.hub.GetClient(specID)
		return c != nil && c.GetRoomID() == ""
	})
}

// A player who disconnects while their match is finishing must not leave a
// rematch offer (and its timer) behind.
func TestNoRematchForPlayerWhoLeftAsMatchEnded(t *testing.T) {
	h := newHarness(t)
	a, b, _, bID, roomID := startedMatch(h)
	room := h.manager.GetRoom(roomID)

	h.manager.testHook = func(point string) {
		if point != "end:notified" {
			return
		}
		b.Close()
		// Let the disconnect be handled now if nothing holds it back.
		waitFor(300*time.Millisecond, func() bool { return h.hub.ClientCount() == 1 })
	}
	room.ForceFinish(5, 0)
	h.read(a, "game_end", nil)
	eventually(t, "player not disconnected", func() bool { return h.hub.ClientCount() == 1 })

	h.manager.rematchMu.Lock()
	n := len(h.manager.rematches)
	h.manager.rematchMu.Unlock()
	if n != 0 {
		t.Fatalf("rematch offered with a disconnected player (%s)", bID)
	}
}

// Players can queue again as soon as they are told the match ended.
func TestCanQueueRightAfterGameEnd(t *testing.T) {
	h := newHarness(t)
	a, _, _, _, roomID := startedMatch(h)
	room := h.manager.GetRoom(roomID)

	h.manager.testHook = func(point string) {
		if point == "end:notified" {
			time.Sleep(100 * time.Millisecond)
		}
	}
	go room.ForceFinish(5, 0)
	h.read(a, "game_end", nil)
	h.send(a, "join_queue", joinQueuePayload{Name: "A"})
	if got := h.next(a, "queue_status", "error"); got != "queue_status" {
		t.Fatal("join_queue right after game_end was rejected")
	}
}

var _ = game.WinScore
