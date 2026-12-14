package ws

import (
	"log"
	"runtime/debug"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = (pongWait * 9) / 10
	maxMessageSize = 1024
	sendBufSize    = 256

	// Rate limiting: allow a burst of messages, then throttle.
	// A 60 tick/s game client sends ~60 player_input/s + pings.
	// 120/s burst with 100/s sustained handles that comfortably.
	rateBurst  = 120 // max tokens in bucket
	ratePerSec = 100 // tokens refilled per second

	// A client that has more than floodLimit messages dropped within one
	// second is flooding rather than lagging, and is disconnected. Reading
	// and discarding an unbounded stream would otherwise cost CPU that the
	// game loops need.
	floodLimit = 200
)

// MessageRouter routes decoded messages from a client.
type MessageRouter interface {
	RouteMessage(client *Client, envelope Envelope)
	HandleDisconnect(clientID string)
}

// Client represents a single WebSocket connection.
type Client struct {
	ID           string
	Name         string // guarded by mu; use GetName/SetName once the client is live
	Conn         *websocket.Conn
	Hub          *Hub
	Send         chan []byte
	RoomID       string
	TournamentID string
	router       MessageRouter
	mu           sync.Mutex
	closed       bool
	leaving      bool
}

// SendMessage marshals and enqueues a message for the write pump.
// Safe to call concurrently, even after the client has been closed.
func (c *Client) SendMessage(msgType string, payload interface{}) error {
	data, err := MarshalEnvelope(msgType, payload)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	select {
	case c.Send <- data:
	default:
		log.Printf("[client] send buffer full for %s, dropping message", c.ID)
	}
	return nil
}

// SafeSendRaw enqueues pre-marshalled data for the write pump.
// Safe to call concurrently, even after the client has been closed.
func (c *Client) SafeSendRaw(data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	select {
	case c.Send <- data:
	default:
	}
}

// SendRawInRoom enqueues pre-marshalled data only while the client is in
// roomID. The check and the send happen under one lock, so data is either
// queued before the client leaves the room or not at all.
func (c *Client) SendRawInRoom(roomID string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.RoomID != roomID {
		return
	}
	select {
	case c.Send <- data:
	default:
	}
}

// Close marks the client as closed and closes the Send channel.
// Safe to call multiple times.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.Send)
	}
}

// isLeaving reports whether the connection has ended and is being cleaned up.
func (c *Client) isLeaving() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.leaving
}

// SetName safely sets the display name for this client.
func (c *Client) SetName(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Name = name
}

// GetName safely gets the display name for this client.
func (c *Client) GetName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Name
}

// SetRoomID safely sets the room ID for this client.
func (c *Client) SetRoomID(roomID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.RoomID = roomID
}

// GetRoomID safely gets the room ID for this client.
func (c *Client) GetRoomID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.RoomID
}

// ClearRoomID clears the room ID if it is still roomID, so a stale cleanup
// cannot pull the client out of a room it has since moved to.
func (c *Client) ClearRoomID(roomID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.RoomID == roomID {
		c.RoomID = ""
	}
}

// SetTournamentID safely sets the tournament code for this client.
func (c *Client) SetTournamentID(code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.TournamentID = code
}

// ClearTournamentID clears the tournament code if it is still code.
func (c *Client) ClearTournamentID(code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.TournamentID == code {
		c.TournamentID = ""
	}
}

// GetTournamentID safely gets the tournament code for this client.
func (c *Client) GetTournamentID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.TournamentID
}

// ReadPump reads messages from the WebSocket and routes them.
// Runs in its own goroutine. Blocks until connection closes.
// Includes a token-bucket rate limiter to prevent message flood abuse.
func (c *Client) ReadPump(router MessageRouter) {
	c.router = router
	defer func() {
		// Hide the client from lookups first so nothing starts a match
		// with a connection that is already going away.
		c.mu.Lock()
		c.leaving = true
		c.mu.Unlock()
		c.disconnect(router)
		c.Hub.unregister <- c
		c.Conn.Close()
	}()

	c.Conn.SetReadLimit(maxMessageSize)
	c.Conn.SetReadDeadline(time.Now().Add(pongWait))
	c.Conn.SetPongHandler(func(string) error {
		c.Conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	// Token bucket rate limiter
	tokens := float64(rateBurst)
	lastRefill := time.Now()
	dropped := 0
	dropWindow := lastRefill
	loggedInvalid := false

	for {
		_, message, err := c.Conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
				log.Printf("[client] read error for %s: %v", c.ID, err)
			}
			return
		}

		// Refill tokens based on elapsed time
		now := time.Now()
		elapsed := now.Sub(lastRefill).Seconds()
		tokens += elapsed * ratePerSec
		if tokens > rateBurst {
			tokens = rateBurst
		}
		lastRefill = now

		// Check rate limit
		if tokens < 1 {
			if now.Sub(dropWindow) > time.Second {
				dropWindow, dropped = now, 0
			}
			dropped++
			if dropped > floodLimit {
				log.Printf("[client] disconnecting %s: message flood", c.ID)
				c.Conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "rate limit exceeded"),
					time.Now().Add(time.Second))
				return
			}
			continue
		}
		tokens--

		env, err := ParseEnvelope(message)
		if err != nil {
			// Log once per connection so a misbehaving client cannot flood the log.
			if !loggedInvalid {
				loggedInvalid = true
				log.Printf("[client] invalid message from %s: %v", c.ID, err)
			}
			continue
		}

		if !c.route(router, env) {
			return
		}
	}
}

// route hands one message to the router. A panic in a handler is logged and
// closes only this connection instead of crashing the server for everyone.
func (c *Client) route(router MessageRouter, env Envelope) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[client] panic handling %q from %s: %v\n%s", env.Type, c.ID, r, debug.Stack())
			ok = false
		}
	}()
	router.RouteMessage(c, env)
	return true
}

// disconnect runs the router's cleanup for this client. A panic there is
// logged rather than crashing the server, and the client is still removed
// from the hub.
func (c *Client) disconnect(router MessageRouter) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[client] panic cleaning up after %s: %v\n%s", c.ID, r, debug.Stack())
		}
	}()
	router.HandleDisconnect(c.ID)
}

// WritePump writes messages from the Send channel to the WebSocket.
// Runs in its own goroutine. Blocks until Send is closed.
func (c *Client) WritePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.Conn.Close()
	}()

	for {
		select {
		case message, ok := <-c.Send:
			c.Conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				c.Conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.Conn.WriteMessage(websocket.TextMessage, message); err != nil {
				return
			}

		case <-ticker.C:
			c.Conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.Conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
