package session

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mubbie/chaos-pong/backend/internal/matchmaking"
	"github.com/mubbie/chaos-pong/backend/internal/ws"
)

func TestPrivateMatchLifecycle(t *testing.T) {
	hub := ws.NewHub()
	go hub.Run()
	manager := NewManager(hub, matchmaking.NewQueue())
	server := httptest.NewServer(ws.HandleWebSocket(hub, manager, func(string) bool { return true }))
	defer server.Close()
	read := func(c *websocket.Conn, kind string, into any) {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		for {
			var msg ws.Envelope
			if err := c.ReadJSON(&msg); err != nil {
				t.Fatal(err)
			}
			if msg.Type == "error" {
				t.Fatalf("server rejected request: %s", msg.Payload)
			}
			if msg.Type != kind {
				continue
			}
			if into != nil {
				if err := json.Unmarshal(msg.Payload, into); err != nil {
					t.Fatal(err)
				}
			}
			return
		}
	}
	connect := func() *websocket.Conn {
		t.Helper()
		c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		read(c, "welcome", nil)
		return c
	}
	send := func(c *websocket.Conn, kind string, payload any) {
		t.Helper()
		if err := c.WriteJSON(map[string]any{"type": kind, "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	host, guest, spectator := connect(), connect(), connect()
	send(host, "create_private", createPrivatePayload{Name: "Host", ScoreToWin: 5})
	var lobby privateLobbyCreatedPayload
	read(host, "private_lobby_created", &lobby)
	send(guest, "join_private", joinPrivatePayload{Name: "Guest", Code: strings.ToLower(lobby.Code)})
	var start, other gameStartPayload
	read(host, "game_start", &start)
	read(guest, "game_start", &other)
	if start.ScoreToWin != 5 || start.RoomID == "" || start.RoomID != other.RoomID || start.You.ID != other.Opponent.ID {
		t.Fatal("private match mismatch")
	}
	send(spectator, "spectate_match", spectateMatchPayload{RoomID: start.RoomID})
	var view gameStartPayload
	read(spectator, "game_start", &view)
	if !view.IsSpectator || view.ScoreToWin != 5 {
		t.Fatal("missing spectator settings")
	}
	send(guest, "pause_game", nil)
	var state struct{ Paused bool }
	for i := 0; i < 60 && !state.Paused; i++ {
		read(host, "game_state", &state)
	}
	if !state.Paused {
		t.Fatal("pause not broadcast")
	}
	send(guest, "leave_match", nil)
	var result gameEndPayload
	read(host, "game_end", &result)
	if !result.IsForfeit || result.WinnerID != start.You.ID {
		t.Fatal("incorrect forfeit")
	}
	read(spectator, "game_end", &result)
	if !result.IsSpectator {
		t.Fatal("missing spectator result")
	}
	send(guest, "list_matches", nil)
	var list matchListPayload
	read(guest, "match_list", &list)
	if len(list.Matches) != 0 {
		t.Fatal("room leaked after forfeit")
	}
}

func TestTournamentPlayerCannotQueue(t *testing.T) {
	manager := NewManager(ws.NewHub(), matchmaking.NewQueue())
	player := &ws.Client{ID: "p", Send: make(chan []byte, 2)}
	player.SetTournamentID("abcd")
	manager.handleJoinQueue(player, json.RawMessage(`{"name":"Sam"}`))
	if manager.QueueSize() != 0 || len(player.Send) != 1 {
		t.Fatal("tournament player queued")
	}
}
