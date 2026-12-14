package session

import (
	"testing"

	"github.com/gorilla/websocket"
	"github.com/mubbie/chaos-pong/backend/internal/game"
	"github.com/mubbie/chaos-pong/backend/internal/tournament"
)

// startedTournament creates a full tournament that is waiting for the host
// to start the first match. The host is players[0].
func startedTournament(h *harness) (code string, conns []*websocket.Conn, ids []string) {
	host, hostID := h.connect()
	h.send(host, "create_tournament", createTournamentPayload{Name: "Host"})
	var created tournamentCreatedPayload
	h.read(host, "tournament_created", &created)
	conns, ids = []*websocket.Conn{host}, []string{hostID}
	for i := 0; i < 3; i++ {
		c, id := h.connect()
		h.send(c, "join_tournament", joinTournamentPayload{Code: created.Code, Name: "P"})
		h.read(c, "tournament_state", nil)
		conns, ids = append(conns, c), append(ids, id)
	}
	h.send(host, "start_tournament", nil)
	t := h.manager.tournamentMgr.Get(created.Code)
	eventually(h.t, "tournament did not start", func() bool { return t.IsWaitingForContinue() })
	return created.Code, conns, ids
}

func TestTournamentHostDisconnectHandsOverHost(t *testing.T) {
	h := newHarness(t)
	code, conns, ids := startedTournament(h)
	tour := h.manager.tournamentMgr.Get(code)

	conns[0].Close()
	eventually(t, "host was not replaced by a connected player", func() bool {
		host := tour.GetHostID()
		return host != ids[0] && h.hub.GetClient(host) != nil
	})

	// The new host can start the next match.
	newHost := tour.GetHostID()
	for i, id := range ids {
		if id == newHost {
			h.send(conns[i], "continue_tournament", nil)
		}
	}
	eventually(t, "tournament stuck after host left", func() bool {
		return tour.GetActiveRoomID() != "" || tour.GetState() != tournament.StateSemiFinal1
	})
}

func TestAbandonedTournamentIsRemoved(t *testing.T) {
	h := newHarness(t)
	code, conns, _ := startedTournament(h)
	for _, c := range conns {
		c.Close()
	}
	eventually(t, "tournament kept after everyone disconnected", func() bool {
		return h.manager.tournamentMgr.Get(code) == nil
	})
}

// finishedMatch plays a private match to a forfeit and returns the room ID
// with both players still connected and eligible for a rematch.
func finishedMatch(h *harness) (a, b *websocket.Conn, roomID string) {
	a, _ = h.connect()
	b, _ = h.connect()
	h.send(a, "create_private", createPrivatePayload{Name: "A", ScoreToWin: 5})
	var lobby privateLobbyCreatedPayload
	h.read(a, "private_lobby_created", &lobby)
	h.send(b, "join_private", joinPrivatePayload{Name: "B", Code: lobby.Code})
	var start gameStartPayload
	h.read(a, "game_start", &start)
	room := h.manager.GetRoom(start.RoomID)
	// End the match naturally so a rematch is offered.
	room.ForceFinish(5, 0)
	h.read(a, "game_end", nil)
	h.read(b, "game_end", nil)
	return a, b, start.RoomID
}

func TestRematchDeclinedWhenPlayerAlreadyQueued(t *testing.T) {
	h := newHarness(t)
	a, b, roomID := finishedMatch(h)
	h.send(a, "rematch_request", rematchRequestPayload{RoomID: roomID})
	h.read(a, "rematch_status", nil)
	h.send(a, "join_queue", joinQueuePayload{Name: "A"})
	h.read(a, "queue_status", nil)
	h.send(b, "rematch_request", rematchRequestPayload{RoomID: roomID})
	var status rematchStatusPayload
	h.read(b, "rematch_status", &status)
	if status.Status != "declined" || h.manager.ActiveRoomCount() != 0 {
		t.Fatalf("rematch started for a queued player: %+v, rooms=%d", status, h.manager.ActiveRoomCount())
	}
}

func TestRematchStartsWhenBothFree(t *testing.T) {
	h := newHarness(t)
	a, b, roomID := finishedMatch(h)
	h.send(a, "rematch_request", rematchRequestPayload{RoomID: roomID})
	h.read(a, "rematch_status", nil)
	h.send(b, "rematch_request", rematchRequestPayload{RoomID: roomID})
	var start gameStartPayload
	h.read(b, "game_start", &start)
	if start.ScoreToWin != 5 {
		t.Fatalf("rematch lost its target score: %d", start.ScoreToWin)
	}
}

func TestCannotSpectateFinishedRoom(t *testing.T) {
	h := newHarness(t)
	spec, _ := h.connect()
	room := game.NewGameRoom("over", game.PlayerInfo{ID: "x"}, game.PlayerInfo{ID: "y"},
		func(game.GameState) {}, nil, nil)
	room.Stop()
	h.manager.mu.Lock()
	h.manager.rooms["over"] = room
	h.manager.mu.Unlock()

	h.send(spec, "spectate_match", spectateMatchPayload{RoomID: "over"})
	var e errorPayload
	h.read(spec, "error", &e)
	if e.Code != "ROOM_NOT_FOUND" {
		t.Fatalf("got %+v", e)
	}
	// The spectator is free to queue instead of being stuck "watching".
	h.send(spec, "join_queue", joinQueuePayload{Name: "S"})
	h.read(spec, "queue_status", nil)
}
