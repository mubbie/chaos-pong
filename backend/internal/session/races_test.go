package session

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mubbie/chaos-pong/backend/internal/game"
	"github.com/mubbie/chaos-pong/backend/internal/tournament"
	"github.com/mubbie/chaos-pong/backend/internal/ws"
)

// playTournamentMatch starts the current tournament match and lets player 1
// win it. The host must be connected as conns[0].
func playTournamentMatch(h *harness, tour *tournament.Tournament, host *websocket.Conn) {
	h.t.Helper()
	h.send(host, "continue_tournament", nil)
	eventually(h.t, "tournament match did not start", func() bool { return tour.GetActiveRoomID() != "" })
	room := h.manager.GetRoom(tour.GetActiveRoomID())
	go room.ForceFinish(game.WinScore, 0)
}

// Players are out of a finished tournament by the time they are told it is
// over, so they can queue straight away.
func TestTournamentPlayersFreeWhenToldItIsOver(t *testing.T) {
	h := newHarness(t)
	code, conns, _ := startedTournament(h)
	tour := h.manager.tournamentMgr.Get(code)
	for round := 0; round < 2; round++ {
		playTournamentMatch(h, tour, conns[0])
		eventually(t, "tournament did not wait for the next match", tour.IsWaitingForContinue)
	}
	h.manager.testHook = func(point string) {
		if point == "tournament:complete-sent" {
			time.Sleep(100 * time.Millisecond)
		}
	}
	playTournamentMatch(h, tour, conns[0])

	for {
		var state tournamentStatePayload
		h.read(conns[0], "tournament_state", &state)
		if state.State == int(tournament.StateComplete) {
			break
		}
	}
	h.send(conns[0], "join_queue", joinQueuePayload{Name: "Host"})
	if got := h.next(conns[0], "queue_status", "error"); got != "queue_status" {
		t.Fatal("join_queue right after the tournament ended was rejected")
	}
}

// A waiting tournament player who was watching another match is moved to the
// tournament match, and the other match ending must not pull them out of it.
func TestTournamentSpectatorLeavesPreviousRoom(t *testing.T) {
	h := newHarness(t)
	_, _, _, _, otherRoom := startedMatch(h)
	code, conns, ids := startedTournament(h)
	tour := h.manager.tournamentMgr.Get(code)
	p1, p2, _ := tour.GetCurrentMatch()
	w := 0
	for ids[w] == p1.ClientID || ids[w] == p2.ClientID {
		w++
	}
	h.send(conns[w], "spectate_match", spectateMatchPayload{RoomID: otherRoom})
	h.read(conns[w], "game_start", nil)

	h.send(conns[0], "continue_tournament", nil)
	eventually(t, "tournament match did not start", func() bool { return tour.GetActiveRoomID() != "" })
	want := "spec:" + tour.GetActiveRoomID()
	watcher := h.hub.GetClient(ids[w])
	eventually(t, "waiting player not watching the tournament match", func() bool { return watcher.GetRoomID() == want })

	h.manager.GetRoom(otherRoom).ForceFinish(5, 0)
	eventually(t, "other room not removed", func() bool { return h.manager.GetRoom(otherRoom) == nil })
	if got := watcher.GetRoomID(); got != want {
		t.Fatalf("waiting player moved to %q by another match ending, want %q", got, want)
	}
}

// Joining a private lobby whose host is disconnecting fails cleanly instead
// of putting the joiner in the public queue.
func TestJoinPrivateWithDepartingHost(t *testing.T) {
	h := newHarness(t)
	host, hostID := h.connect()
	h.send(host, "create_private", createPrivatePayload{Name: "Host"})
	var lobby privateLobbyCreatedPayload
	h.read(host, "private_lobby_created", &lobby)
	guest, guestID := h.connect()

	// Queue the join behind the lobby lock, then let the host's connection
	// end so the join sees a host that is leaving.
	h.manager.lobbyMu.Lock()
	h.send(guest, "join_private", joinPrivatePayload{Name: "Guest", Code: lobby.Code})
	time.Sleep(20 * time.Millisecond)
	host.Close()
	ok := waitFor(time.Second, func() bool { return h.hub.GetClient(hostID) == nil })
	h.manager.lobbyMu.Unlock()
	if !ok {
		t.Fatal("host connection did not end")
	}

	var e errorPayload
	if got := h.next(guest, "error", "queue_status", "game_start"); got != "error" {
		t.Fatalf("got %s, want an error", got)
	}
	_ = e
	if h.manager.queue.Contains(guestID) {
		t.Fatal("private lobby joiner was put in the public queue")
	}
}

// A rematch whose other player disconnects at the last moment is declined,
// not accepted with the survivor dropped into the public queue.
func TestRematchWithDepartingPlayerIsDeclined(t *testing.T) {
	h := newHarness(t)
	a, b, aID, bID, roomID := startedMatch(h)
	h.manager.GetRoom(roomID).ForceFinish(5, 0)
	h.read(a, "game_end", nil)
	h.read(b, "game_end", nil)
	h.send(a, "rematch_request", rematchRequestPayload{RoomID: roomID})
	h.read(a, "rematch_status", nil)

	h.manager.testHook = func(point string) {
		if point == "rematch:before-start" {
			a.Close()
			waitFor(time.Second, func() bool { return h.hub.GetClient(aID) == nil })
		}
	}
	h.send(b, "rematch_request", rematchRequestPayload{RoomID: roomID})
	var status rematchStatusPayload
	h.read(b, "rematch_status", &status)
	if status.Status != "declined" {
		t.Fatalf("rematch status %q, want declined", status.Status)
	}
	if h.manager.queue.Contains(bID) || h.manager.ActiveRoomCount() != 0 {
		t.Fatal("rematch survivor was queued or put in a room")
	}
}

// A panic in a handler while it holds one of the manager's locks must not
// freeze the lobby for everyone else.
func TestPanicInHandlerDoesNotWedgeLobby(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	h := newHarness(t)
	room := game.NewGameRoom("frozen", game.PlayerInfo{ID: "x", Name: "X"}, game.PlayerInfo{ID: "y", Name: "Y"},
		func(game.GameState) {}, nil, nil)
	h.manager.mu.Lock()
	h.manager.rooms["frozen"] = room
	h.manager.mu.Unlock()

	spec, _ := h.connect()
	h.send(spec, "spectate_match", spectateMatchPayload{RoomID: "frozen"})
	h.read(spec, "game_start", nil)

	// A broken spectator entry: sending to it panics.
	broken := &ws.Client{ID: "broken", Send: make(chan []byte)}
	close(broken.Send)
	h.manager.specMu.Lock()
	h.manager.spectators["frozen"] = append(h.manager.spectators["frozen"], broken)
	h.manager.specMu.Unlock()
	t.Cleanup(func() {
		h.manager.specMu.Lock()
		delete(h.manager.spectators, "frozen")
		h.manager.specMu.Unlock()
	})

	h.send(spec, "spectator_reaction", spectatorReactionPayload{ReactionID: 1})
	spec.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		if _, _, err := spec.ReadMessage(); err != nil {
			break // the panicking connection is closed
		}
	}

	// Everyone else can still be matched.
	a, _ := h.connect()
	b, _ := h.connect()
	h.send(a, "join_queue", joinQueuePayload{Name: "A"})
	h.send(b, "join_queue", joinQueuePayload{Name: "B"})
	var start gameStartPayload
	h.read(a, "game_start", &start)
	if !h.manager.Healthy(time.Second) {
		t.Fatal("manager reports itself unhealthy after recovering")
	}
	raw, _ := json.Marshal(start)
	if len(raw) == 0 {
		t.Fatal("no game_start")
	}
}

// The health probe fails while the lobby is stuck.
func TestHealthyReportsWedgedLobby(t *testing.T) {
	h := newHarness(t)
	h.manager.healthCacheTTL = 0
	if !h.manager.Healthy(time.Second) {
		t.Fatal("idle manager reported unhealthy")
	}
	h.manager.lobbyMu.Lock()
	unhealthy := !h.manager.Healthy(50 * time.Millisecond)
	h.manager.lobbyMu.Unlock()
	if !unhealthy {
		t.Fatal("wedged lobby reported healthy")
	}
	h.manager.specMu.RLock()
	unhealthy = !h.manager.Healthy(50 * time.Millisecond)
	h.manager.specMu.RUnlock()
	if !unhealthy {
		t.Fatal("leaked spectator read lock reported healthy")
	}
}

// A tournament player who was watching another match while waiting stops
// watching it when their own match starts; that match ending must not send
// them its game_end in the middle of their game.
func TestTournamentPlayerStopsSpectatingWhenTheirMatchStarts(t *testing.T) {
	h := newHarness(t)
	_, _, _, _, otherRoom := startedMatch(h)
	code, conns, ids := startedTournament(h)
	tour := h.manager.tournamentMgr.Get(code)
	p1, _, _ := tour.GetCurrentMatch()
	p := 0
	for ids[p] != p1.ClientID {
		p++
	}
	h.send(conns[p], "spectate_match", spectateMatchPayload{RoomID: otherRoom})
	h.read(conns[p], "game_start", nil)

	h.send(conns[0], "continue_tournament", nil)
	eventually(t, "tournament match did not start", func() bool { return tour.GetActiveRoomID() != "" })
	matchRoom := tour.GetActiveRoomID()
	for {
		var start gameStartPayload
		h.read(conns[p], "game_start", &start)
		if start.RoomID == matchRoom {
			break
		}
	}
	if n := h.manager.spectatorCount(otherRoom); n != 0 {
		t.Fatalf("player still listed as one of %d spectators of the other match", n)
	}

	h.manager.GetRoom(otherRoom).ForceFinish(5, 0)
	eventually(t, "other room not removed", func() bool { return h.manager.GetRoom(otherRoom) == nil })
	conns[p].SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for {
		var env ws.Envelope
		if err := conns[p].ReadJSON(&env); err != nil {
			break
		}
		var end gameEndPayload
		if env.Type == "game_end" && json.Unmarshal(env.Payload, &end) == nil && end.RoomID == otherRoom {
			t.Fatal("tournament player got the other match's game_end")
		}
	}
	if got := h.hub.GetClient(ids[p]).GetRoomID(); got != matchRoom {
		t.Fatalf("player's room is %q, want %q", got, matchRoom)
	}
}
