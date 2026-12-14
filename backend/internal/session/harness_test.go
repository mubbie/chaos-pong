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

// harness runs a manager behind a real WebSocket endpoint.
type harness struct {
	t       *testing.T
	hub     *ws.Hub
	manager *Manager
	server  *httptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	hub := ws.NewHub()
	go hub.Run()
	manager := NewManager(hub, matchmaking.NewQueue())
	server := httptest.NewServer(ws.HandleWebSocket(hub, manager, func(string) bool { return true }))
	t.Cleanup(server.Close)
	return &harness{t: t, hub: hub, manager: manager, server: server}
}

// connect dials the server and returns the connection and its client ID.
func (h *harness) connect() (*websocket.Conn, string) {
	h.t.Helper()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(h.server.URL, "http"), nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { c.Close() })
	var welcome struct{ ID string }
	h.read(c, "welcome", &welcome)
	return c, welcome.ID
}

func (h *harness) send(c *websocket.Conn, kind string, payload any) {
	h.t.Helper()
	if err := c.WriteJSON(map[string]any{"type": kind, "payload": payload}); err != nil {
		h.t.Fatal(err)
	}
}

// read skips messages until one of the given type arrives.
func (h *harness) read(c *websocket.Conn, kind string, into any) {
	h.t.Helper()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var msg ws.Envelope
		if err := c.ReadJSON(&msg); err != nil {
			h.t.Fatalf("waiting for %s: %v", kind, err)
		}
		if msg.Type != kind {
			continue
		}
		if into != nil {
			if err := json.Unmarshal(msg.Payload, into); err != nil {
				h.t.Fatal(err)
			}
		}
		return
	}
}

// eventually polls cond for up to two seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal(what)
}
