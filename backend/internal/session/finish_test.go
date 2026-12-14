package session

import (
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mubbie/chaos-pong/backend/internal/game"
	"github.com/mubbie/chaos-pong/backend/internal/ws"
)

// drain returns the types of the messages c receives until it is quiet for d.
func drain(c *websocket.Conn, d time.Duration) []string {
	var types []string
	for {
		c.SetReadDeadline(time.Now().Add(d))
		var env ws.Envelope
		if err := c.ReadJSON(&env); err != nil {
			return types
		}
		types = append(types, env.Type)
	}
}

func count(types []string, kind string) int {
	n := 0
	for _, t := range types {
		if t == kind {
			n++
		}
	}
	return n
}

// A tournament match that ends on its own just as a player leaves the
// tournament reports its end once. The leave must not finish the room a
// second time on top of the room's own end-of-match callback.
func TestLeaveTournamentAsMatchEndsSendsOneGameEnd(t *testing.T) {
	h := newHarness(t)
	code, conns, ids := startedTournament(h)
	tour := h.manager.tournamentMgr.Get(code)
	p1, p2, _ := tour.GetCurrentMatch()
	p1Conn, waiter := -1, -1
	for i, id := range ids {
		switch {
		case id == p1.ClientID:
			p1Conn = i
		case id != p2.ClientID && i != 0:
			waiter = i
		}
	}
	h.send(conns[0], "continue_tournament", nil)
	eventually(t, "tournament match did not start", func() bool { return tour.GetActiveRoomID() != "" })
	room := h.manager.GetRoom(tour.GetActiveRoomID())
	h.read(conns[p1Conn], "game_start", nil)

	// The room finishes while another request holds the lobby, so its
	// end-of-match callback waits; the leave is handled first.
	h.manager.lobbyMu.Lock()
	ended := make(chan struct{})
	go func() {
		room.ForceFinish(game.WinScore, 0)
		close(ended)
	}()
	eventually(t, "room did not finish", room.IsOver)
	h.manager.handleLeaveTournament(h.hub.GetClient(ids[waiter]))
	h.manager.lobbyMu.Unlock()
	<-ended

	got := drain(conns[p1Conn], 200*time.Millisecond)
	if n := count(got, "game_end"); n != 1 {
		t.Fatalf("player got %d game_end messages: %v", n, got)
	}
	if count(got, "tournament_cancelled") != 1 {
		t.Fatalf("player was not told the tournament was cancelled: %v", got)
	}
}

// finishRoom acts once per room, whoever calls it.
func TestFinishRoomIsIdempotent(t *testing.T) {
	h := newHarness(t)
	a, b, aID, bID, roomID := startedMatch(h)
	h.manager.GetRoom(roomID).Stop()
	players := []*ws.Client{h.hub.GetClient(aID), h.hub.GetClient(bID)}
	h.manager.lobbyMu.Lock()
	first := h.manager.finishRoom(roomID, players, gameEndPayload{RoomID: roomID}, false)
	second := h.manager.finishRoom(roomID, players, gameEndPayload{RoomID: roomID}, false)
	h.manager.lobbyMu.Unlock()
	if !first || second {
		t.Fatalf("finishRoom returned %v then %v, want true then false", first, second)
	}
	for _, c := range []*websocket.Conn{a, b} {
		if n := count(drain(c, 100*time.Millisecond), "game_end"); n != 1 {
			t.Fatalf("player got %d game_end messages", n)
		}
	}
}

// Spectators of a forfeited match are told who left and who won, not the
// winning player's "you win by forfeit".
func TestSpectatorOfForfeitIsNotToldTheyWon(t *testing.T) {
	h := newHarness(t)
	a, b, _, _, roomID := startedMatch(h)
	spec, _ := h.connect()
	h.send(spec, "spectate_match", spectateMatchPayload{RoomID: roomID})
	h.read(spec, "game_start", nil)

	h.send(a, "leave_match", nil)
	var got gameEndPayload
	h.read(spec, "game_end", &got)
	if !got.IsSpectator || got.IsForfeit || got.LeaverName != "A" || got.WinnerName != "B" {
		t.Fatalf("spectator got %+v, want a spectator end naming A as leaver and B as winner", got)
	}
	var won gameEndPayload
	h.read(b, "game_end", &won)
	if !won.IsForfeit || won.IsSpectator || won.LeaverName != "" {
		t.Fatalf("winner got %+v, want a forfeit win", won)
	}
}
