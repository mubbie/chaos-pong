package main

import (
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mubbie/chaos-pong/backend/internal/ws"
)

type noRouter struct{}

func (noRouter) RouteMessage(*ws.Client, ws.Envelope) {}
func (noRouter) HandleDisconnect(string)              {}

// Players are sent away as soon as shutdown starts, not after the HTTP
// server has waited out a browser's idle preconnect socket.
func TestShutdownClosesPlayersImmediately(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	hub := ws.NewHub()
	go hub.Run()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: ws.HandleWebSocket(hub, noRouter{}, func(string) bool { return true })}
	go srv.Serve(ln)

	player, _, err := websocket.DefaultDialer.Dial("ws://"+ln.Addr().String()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer player.Close()
	preconnect, err := net.Dial("tcp", ln.Addr().String()) // never sends a request
	if err != nil {
		t.Fatal(err)
	}
	defer preconnect.Close()
	time.Sleep(50 * time.Millisecond)

	start := time.Now()
	go shutdown(srv, hub, 10*time.Second)
	player.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		_, _, err := player.ReadMessage()
		if err == nil {
			continue
		}
		if !websocket.IsCloseError(err, websocket.CloseGoingAway) {
			t.Fatalf("player connection ended with %v, want going away", err)
		}
		break
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("player was sent away after %v", waited)
	}
}
