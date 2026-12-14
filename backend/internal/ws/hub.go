package ws

import (
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// closeWriteWait bounds how long CloseAll waits to send one client its
// close frame. A client that has stopped reading can hold its connection's
// write lock for the full write deadline.
const closeWriteWait = time.Second

// Hub maintains the set of active clients and handles registration.
type Hub struct {
	clients    map[string]*Client
	mu         sync.RWMutex
	unregister chan *Client
	closing    bool // guarded by mu; set once CloseAll starts

	// slots counts admitted connections, including ones still being
	// upgraded. It is reserved before the upgrade so a burst of
	// simultaneous requests cannot get past MaxClients.
	slots atomic.Int64

	// MaxClients caps concurrent connections; 0 means no limit.
	// Set it before the hub starts serving.
	MaxClients int
}

// NewHub creates a new Hub.
func NewHub() *Hub {
	return &Hub{
		clients:    make(map[string]*Client),
		unregister: make(chan *Client),
	}
}

// Run starts the hub's event loop. Must be called in its own goroutine.
func (h *Hub) Run() {
	for client := range h.unregister {
		if h.remove(client) {
			client.Close()
			h.release()
		}
		log.Printf("[hub] client unregistered: %s", client.ID)
	}
}

// reserve claims a connection slot, or reports that the hub is full.
func (h *Hub) reserve() bool {
	for {
		n := h.slots.Load()
		if h.MaxClients > 0 && n >= int64(h.MaxClients) {
			return false
		}
		if h.slots.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// release gives back a slot claimed with reserve.
func (h *Hub) release() {
	h.slots.Add(-1)
}

// add registers a client, unless the hub is shutting down.
func (h *Hub) add(c *Client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing {
		return false
	}
	h.clients[c.ID] = c
	return true
}

func (h *Hub) remove(c *Client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[c.ID]; !ok {
		return false
	}
	delete(h.clients, c.ID)
	return true
}

// GetClient returns a connected client by ID, or nil if it is unknown or
// its connection has already ended.
func (h *Hub) GetClient(id string) *Client {
	h.mu.RLock()
	c := h.clients[id]
	h.mu.RUnlock()
	if c == nil || c.isLeaving() {
		return nil
	}
	return c
}

// ClientCount returns the number of connected clients.
func (h *Hub) ClientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// Full reports whether the hub has reached MaxClients.
func (h *Hub) Full() bool {
	return h.MaxClients > 0 && h.slots.Load() >= int64(h.MaxClients)
}

// CloseAll sends every client a "going away" close frame so browsers
// reconnect promptly, then waits up to timeout for the connections to drain.
// Clients are closed in parallel, so one that has stopped reading cannot use
// up the time the others need. Connections upgraded after CloseAll starts
// are closed the same way as soon as they are set up.
func (h *Hub) CloseAll(timeout time.Duration) {
	h.mu.Lock()
	h.closing = true
	clients := make([]*Client, 0, len(h.clients))
	for _, c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()

	deadline := time.Now().Add(timeout)
	wait := min(closeWriteWait, timeout)
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			closeGoingAway(c.Conn, wait)
		}()
	}
	wg.Wait()
	for h.ClientCount() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

// closeGoingAway sends a "going away" close frame, waiting at most wait to
// do so, and closes the connection.
func closeGoingAway(conn *websocket.Conn, wait time.Duration) {
	msg := websocket.FormatCloseMessage(websocket.CloseGoingAway, "server restarting")
	conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(wait))
	conn.Close()
}
