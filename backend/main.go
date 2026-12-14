package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mubbie/chaos-pong/backend/internal/config"
	"github.com/mubbie/chaos-pong/backend/internal/matchmaking"
	"github.com/mubbie/chaos-pong/backend/internal/server"
	"github.com/mubbie/chaos-pong/backend/internal/session"
	"github.com/mubbie/chaos-pong/backend/internal/ws"
)

func main() {
	cfg := config.Load()

	hub := ws.NewHub()
	hub.MaxClients = cfg.MaxConnections
	go hub.Run()

	queue := matchmaking.NewQueue()
	manager := session.NewManager(hub, queue)

	srv := server.New(hub, manager, manager, cfg)

	// Graceful shutdown on SIGINT / SIGTERM
	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGTERM)

	go func() {
		log.Printf("Chaos Pong server starting on %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-done
	log.Println("Shutting down server...")
	shutdown(srv, hub, 10*time.Second)
	log.Println("Server stopped")
}

// shutdown stops accepting connections and sends every player away, taking
// at most timeout, well inside the platform's grace period.
//
// srv.Shutdown does not touch upgraded WebSocket connections, so they are
// closed with "going away" so browsers reconnect (to the new instance
// during a deploy) instead of seeing an abnormal closure. That runs
// alongside srv.Shutdown rather than after it: Shutdown waits up to five
// seconds for connections that have not sent a request yet, such as a
// browser's preconnect, and players would sit on a frozen match until then.
func shutdown(srv *http.Server, hub *ws.Hub, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		hub.CloseAll(min(5*time.Second, timeout))
	}()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("Shutdown error: %v", err)
	}
	<-closed
}
