package session

import (
	"encoding/json"
	"slices"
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

// When a tournament is cancelled just after its active match ended on its
// own, everyone is out of the match and has its game_end before they are
// told the tournament is over, so they can queue again straight away.
func TestLeaveTournamentAfterMatchEndsFreesPlayersFirst(t *testing.T) {
	h := newHarness(t)
	code, conns, ids := startedTournament(h)
	tour := h.manager.tournamentMgr.Get(code)
	p1, p2, _ := tour.GetCurrentMatch()
	p1Conn, leaver := -1, -1
	for i, id := range ids {
		switch {
		case id == p1.ClientID:
			p1Conn = i
		case id != p2.ClientID && leaver == -1:
			leaver = i
		}
	}
	h.send(conns[0], "continue_tournament", nil)
	eventually(t, "tournament match did not start", func() bool { return tour.GetActiveRoomID() != "" })
	room := h.manager.GetRoom(tour.GetActiveRoomID())
	h.read(conns[p1Conn], "game_start", nil)

	h.manager.lobbyMu.Lock()
	ended := make(chan struct{})
	go func() {
		room.ForceFinish(game.WinScore, 0)
		close(ended)
	}()
	eventually(t, "room did not finish", room.IsOver)
	h.manager.handleLeaveTournament(h.hub.GetClient(ids[leaver]))
	for i, id := range ids {
		if rid := h.hub.GetClient(id).GetRoomID(); rid != "" {
			t.Errorf("participant %d still in room %q after the tournament was cancelled", i, rid)
		}
	}
	// The player answers tournament_cancelled by queueing before the
	// room's own end-of-match callback gets the lobby.
	h.manager.handleJoinQueue(h.hub.GetClient(p1.ClientID), json.RawMessage(`{"name":"P1"}`))
	h.manager.lobbyMu.Unlock()
	<-ended

	var got []string
	var end gameEndPayload
	for {
		conns[p1Conn].SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		var env ws.Envelope
		if err := conns[p1Conn].ReadJSON(&env); err != nil {
			break
		}
		if env.Type == "game_state" {
			continue
		}
		got = append(got, env.Type)
		switch env.Type {
		case "game_end":
			if err := json.Unmarshal(env.Payload, &end); err != nil {
				t.Fatal(err)
			}
		case "error":
			t.Errorf("queueing after tournament_cancelled failed: %s", env.Payload)
		}
	}
	if count(got, "game_end") != 1 || count(got, "tournament_cancelled") != 1 ||
		slices.Index(got, "game_end") > slices.Index(got, "tournament_cancelled") {
		t.Fatalf("want one game_end, then tournament_cancelled; got %v", got)
	}
	if end.IsForfeit || end.WinnerID != p1.ClientID || end.FinalScore.Player1 != game.WinScore || end.Stats == nil {
		t.Errorf("game_end does not carry the match result: %+v", end)
	}
	if h.manager.QueueSize() != 1 {
		t.Errorf("queue has %d players, want 1", h.manager.QueueSize())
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

// A player who leaves a tournament mid-match (ESC, then LEAVE MATCH) is
// told it is cancelled, like everyone else, after their game_end.
func TestLeaverIsToldTournamentIsCancelled(t *testing.T) {
	h := newHarness(t)
	code, conns, ids := startedTournament(h)
	tour := h.manager.tournamentMgr.Get(code)
	p1, _, _ := tour.GetCurrentMatch()
	p1Conn := slices.Index(ids, p1.ClientID)
	h.send(conns[0], "continue_tournament", nil)
	eventually(t, "tournament match did not start", func() bool { return tour.GetActiveRoomID() != "" })
	h.read(conns[p1Conn], "game_start", nil)
	h.read(conns[p1Conn], "tournament_state", nil)

	h.send(conns[p1Conn], "leave_tournament", nil)
	var got []string
	for _, typ := range drain(conns[p1Conn], 200*time.Millisecond) {
		if typ != "game_state" && typ != "score_update" {
			got = append(got, typ)
		}
	}
	if !slices.Equal(got, []string{"game_end", "tournament_cancelled"}) {
		t.Fatalf("leaver got %v, want game_end then tournament_cancelled", got)
	}
	if c := h.hub.GetClient(p1.ClientID); c.GetRoomID() != "" || c.GetTournamentID() != "" {
		t.Fatalf("leaver still in room %q, tournament %q", c.GetRoomID(), c.GetTournamentID())
	}
}

// A room sends each frame after releasing its lock, so a frame can be sent
// after a player has left the room and started another match. It must not
// reach them, nor a spectator who has stopped watching.
func TestRoomFramesOnlyReachClientsStillInTheRoom(t *testing.T) {
	h := newHarness(t)
	newClient := func(id, room string) *ws.Client {
		c := &ws.Client{ID: id, Send: make(chan []byte, 4)}
		c.SetRoomID(room)
		return c
	}
	stays, left := newClient("stays", "r1"), newClient("left", "r1")
	watching, stopped := newClient("watching", "spec:r1"), newClient("stopped", "spec:r1")
	h.manager.addSpectator("r1", watching)
	h.manager.addSpectator("r1", stopped)
	send := h.manager.roomBroadcast("r1", stays, left)

	left.SetRoomID("r2")
	stopped.SetRoomID("spec:r2")
	send(game.GameState{})
	for c, want := range map[*ws.Client]int{stays: 1, watching: 1, left: 0, stopped: 0} {
		if got := len(c.Send); got != want {
			t.Errorf("%s got %d frames, want %d", c.ID, got, want)
		}
	}
}
