package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/mubbie/chaos-pong/backend/internal/config"
	"github.com/mubbie/chaos-pong/backend/internal/ws"
)

// StatsProvider gives the server access to live stats.
type StatsProvider interface {
	ClientCount() int
	ActiveRoomCount() int
	QueueSize() int
}

// New creates and configures the HTTP server with all routes.
func New(hub *ws.Hub, router ws.MessageRouter, stats StatsProvider, cfg *config.Config) *http.Server {
	r := mux.NewRouter()
	setupRoutes(r, hub, router, stats, cfg)

	return &http.Server{
		Addr:    fmt.Sprintf(":%d", cfg.Port),
		Handler: r,
		// Without a header deadline a client can hold a connection (and its
		// goroutine) open forever by sending request headers one byte at a
		// time. WebSocket connections manage their own deadlines once
		// upgraded, so no overall read or write timeout is set here.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

func setupRoutes(r *mux.Router, hub *ws.Hub, router ws.MessageRouter, stats StatsProvider, cfg *config.Config) {
	r.HandleFunc("/api/health", handleHealth).Methods("GET")
	r.HandleFunc("/api/stats", handleStats(stats)).Methods("GET")
	r.HandleFunc("/ws", ws.HandleWebSocket(hub, router, cfg.IsOriginAllowed))

	// Serve frontend assets from the configured static directory
	r.PathPrefix("/").Handler(staticHandler(cfg.StaticDir))
}

// staticHandler serves the built client. Vite fingerprints everything under
// /assets/, so those files can be cached for good; other files (index.html,
// icons) are revalidated so a deploy is picked up on the next load.
// Directory listings are not served.
func staticHandler(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files.ServeHTTP(w, r)
	})
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func handleStats(stats StatsProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		clients := stats.ClientCount()
		rooms := stats.ActiveRoomCount()
		queue := stats.QueueSize()
		fmt.Fprintf(w, `<span>%d online · %d active game%s · %d in queue</span>`,
			clients, rooms, plural(rooms), queue)
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
