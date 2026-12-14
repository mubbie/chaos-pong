package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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

// LivenessProbe reports whether the lobby can still make progress.
type LivenessProbe interface {
	Healthy(timeout time.Duration) bool
}

// healthTimeout is how long the health check waits for the lobby. It stays
// well inside the platform's own health check timeout.
const healthTimeout = 2 * time.Second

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
	probe, _ := stats.(LivenessProbe)
	r.HandleFunc("/api/health", handleHealth(probe)).Methods("GET")
	r.HandleFunc("/api/stats", handleStats(stats)).Methods("GET")
	r.HandleFunc("/ws", ws.HandleWebSocket(hub, router, cfg.IsOriginAllowed))

	// Serve frontend assets from the configured static directory
	r.PathPrefix("/").Handler(staticHandler(cfg.StaticDir))
}

// staticHandler serves the built client. Vite fingerprints everything under
// /assets/, so those files can be cached for good; other files (index.html,
// icons) are revalidated so a deploy is picked up on the next load.
// Directory listings are not served.
//
// index.html is revalidated by a hash of its content rather than its
// modification time: after rolling back to an older build, its older date
// would make browsers keep a newer index.html whose asset hashes no longer
// exist on the server.
func staticHandler(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	index, indexErr := os.ReadFile(filepath.Join(dir, "index.html"))
	sum := sha256.Sum256(index)
	indexETag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, "/assets/") && isFile(dir, r.URL.Path) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			// Including missing assets: a page from another build may ask
			// for a file that a later deploy provides.
			w.Header().Set("Cache-Control", "no-cache")
		}
		if r.URL.Path == "/" {
			if indexErr != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", indexETag)
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
			return
		}
		files.ServeHTTP(w, r)
	})
}

// isFile reports whether the URL path names a regular file under dir.
func isFile(dir, urlPath string) bool {
	f, err := http.Dir(dir).Open(urlPath)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	return err == nil && info.Mode().IsRegular()
}

// handleHealth reports 503 when the lobby is stuck, so the platform restarts
// a server that still answers HTTP but can no longer match players.
func handleHealth(probe LivenessProbe) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if probe != nil && !probe.Healthy(healthTimeout) {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]string{"status": "unavailable"})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}
}

func handleStats(stats StatsProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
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
