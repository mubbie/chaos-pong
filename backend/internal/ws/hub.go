package ws

import (
	"log"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Hub maintains the set of active clients and handles registration.
type Hub struct {
	clients    map[string]*Client
	mu         sync.RWMutex
	register   chan *Client
	unregister chan *Client

	// MaxClients caps concurrent connections; 0 means no limit.
	// Set it before the hub starts serving.
	MaxClients int
}

// NewHub creates a new Hub.
func NewHub() *Hub {
	return &Hub{
		clients:    make(map[string]*Client),
		register:   make(chan *Client),
		unregister: make(chan *Client),
	}
}

// Run starts the hub's event loop. Must be called in its own goroutine.
func (h *Hub) Run() {
	for {
		select {
		case client := <-h.register:
			h.mu.Lock()
			h.clients[client.ID] = client
			h.mu.Unlock()
			log.Printf("[hub] client registered: %s", client.ID)

		case client := <-h.unregister:
			h.mu.Lock()
			if _, ok := h.clients[client.ID]; ok {
				delete(h.clients, client.ID)
				client.Close()
			}
			h.mu.Unlock()
			log.Printf("[hub] client unregistered: %s", client.ID)
		}
	}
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
	return h.MaxClients > 0 && h.ClientCount() >= h.MaxClients
}

// CloseAll sends every client a "going away" close frame so browsers
// reconnect promptly, then waits up to timeout for the connections to drain.
func (h *Hub) CloseAll(timeout time.Duration) {
	h.mu.RLock()
	clients := make([]*Client, 0, len(h.clients))
	for _, c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()

	msg := websocket.FormatCloseMessage(websocket.CloseGoingAway, "server restarting")
	deadline := time.Now().Add(timeout)
	for _, c := range clients {
		c.Conn.WriteControl(websocket.CloseMessage, msg, deadline)
		c.Conn.Close()
	}
	for h.ClientCount() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}
