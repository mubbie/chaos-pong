package ws

import (
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// OriginChecker is a function that determines if a WebSocket origin is allowed.
type OriginChecker func(origin string) bool

// HandleWebSocket upgrades the HTTP connection and creates a Client.
// The checkOrigin function controls which origins are accepted.
func HandleWebSocket(hub *Hub, router MessageRouter, checkOrigin OriginChecker) http.HandlerFunc {
	// Anyone can send any Origin header, as often as they like.
	rejected := &logLimiter{every: 10 * time.Second}
	upgrader := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin: func(r *http.Request) bool {
			origin := r.Header.Get("Origin")
			if origin == "" {
				return true // Non-browser clients (curl, etc.)
			}
			allowed := checkOrigin(origin)
			if !allowed {
				if ok, suppressed := rejected.allow(); ok {
					log.Printf("[ws] rejected origin %q (%d more since the last report)", truncate(origin, 128), suppressed)
				}
			}
			return allowed
		},
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if !hub.reserve() {
			http.Error(w, "server is full, try again shortly", http.StatusServiceUnavailable)
			return
		}
		// The slot belongs to the client once it is registered; give it
		// back on every other way out, including a panic, which net/http
		// would recover from with the slot still counted.
		registered := false
		defer func() {
			if !registered {
				hub.release()
			}
		}()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return // Upgrade has already replied with the error
		}

		client := &Client{
			ID:   uuid.New().String(),
			Conn: conn,
			Hub:  hub,
			Send: make(chan []byte, sendBufSize),
		}

		if !hub.add(client) {
			// Shutting down: send this one away like the others.
			closeGoingAway(conn, closeWriteWait)
			return
		}
		registered = true
		log.Printf("[hub] client registered: %s", client.ID)

		// Send client their assigned ID immediately
		client.SendMessage("welcome", map[string]string{"id": client.ID})

		go client.WritePump()
		go client.ReadPump(router)
	}
}

// logLimiter allows one log line per interval and counts the rest.
type logLimiter struct {
	every      time.Duration
	mu         sync.Mutex
	last       time.Time
	suppressed int
}

func (l *logLimiter) allow() (ok bool, suppressed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := time.Now(); l.last.IsZero() || now.Sub(l.last) >= l.every {
		l.last = now
		suppressed, l.suppressed = l.suppressed, 0
		return true, suppressed
	}
	l.suppressed++
	return false, 0
}

// truncate shortens s to at most n bytes.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
