package ws

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type stubRouter struct {
	routed       atomic.Int64
	disconnected atomic.Int64
	onMessage    func(*Client, Envelope)
}

func (r *stubRouter) RouteMessage(c *Client, env Envelope) {
	r.routed.Add(1)
	if r.onMessage != nil {
		r.onMessage(c, env)
	}
}

func (r *stubRouter) HandleDisconnect(string) { r.disconnected.Add(1) }

func serve(t *testing.T, router MessageRouter) (*Hub, string) {
	t.Helper()
	hub := NewHub()
	go hub.Run()
	srv := httptest.NewServer(HandleWebSocket(hub, router, func(string) bool { return true }))
	t.Cleanup(srv.Close)
	return hub, "ws" + strings.TrimPrefix(srv.URL, "http")
}

func dial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := c.ReadMessage(); err != nil { // welcome
		t.Fatal(err)
	}
	return c
}

// closeCode reads until the server closes the connection.
func closeCode(t *testing.T, c *websocket.Conn) int {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			if ce, ok := err.(*websocket.CloseError); ok {
				return ce.Code
			}
			t.Fatalf("connection not closed cleanly: %v", err)
		}
	}
}

func TestFloodingClientIsDisconnected(t *testing.T) {
	router := &stubRouter{}
	_, url := serve(t, router)
	c := dial(t, url)
	go func() {
		for {
			if c.WriteMessage(websocket.TextMessage, []byte(`{"type":"ping"}`)) != nil {
				return
			}
		}
	}()
	if code := closeCode(t, c); code != websocket.ClosePolicyViolation {
		t.Fatalf("close code %d", code)
	}
	if n := router.routed.Load(); n > rateBurst+ratePerSec*5 {
		t.Fatalf("routed %d messages from a flooding client", n)
	}
}

func TestSteadyClientIsNotDisconnected(t *testing.T) {
	router := &stubRouter{}
	_, url := serve(t, router)
	c := dial(t, url)
	// Twice the sustained rate for a second: some messages are dropped,
	// but this is lag, not a flood.
	for i := 0; i < 2*ratePerSec; i++ {
		if err := c.WriteMessage(websocket.TextMessage, []byte(`{"type":"ping"}`)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second / (2 * ratePerSec))
	}
	c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, _, err := c.ReadMessage(); err != nil && !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("steady client disconnected: %v", err)
	}
}

func TestHandlerPanicClosesOnlyThatConnection(t *testing.T) {
	router := &stubRouter{onMessage: func(c *Client, env Envelope) {
		if env.Type == "boom" {
			var m map[string]int
			m["x"]++ // nil map write
		}
		c.SendMessage("ok", nil)
	}}
	hub, url := serve(t, router)
	bad, good := dial(t, url), dial(t, url)
	bad.WriteJSON(map[string]string{"type": "boom"})
	closeCode(t, bad)

	good.WriteJSON(map[string]string{"type": "hello"})
	if _, msg, err := good.ReadMessage(); err != nil || !strings.Contains(string(msg), `"ok"`) {
		t.Fatalf("server stopped serving after a handler panic: %v %s", err, msg)
	}
	for deadline := time.Now().Add(2 * time.Second); hub.ClientCount() != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("panicking client not cleaned up: %d clients", hub.ClientCount())
		}
	}
}

func TestConnectionLimit(t *testing.T) {
	hub := NewHub()
	hub.MaxClients = 2
	go hub.Run()
	srv := httptest.NewServer(HandleWebSocket(hub, &stubRouter{}, func(string) bool { return true }))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	dial(t, url)
	dial(t, url)
	_, resp, err := websocket.DefaultDialer.Dial(url, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("third connection accepted: %v", err)
	}
}

func TestCloseAllSendsGoingAway(t *testing.T) {
	hub, url := serve(t, &stubRouter{})
	conns := []*websocket.Conn{dial(t, url), dial(t, url)}
	done := make(chan struct{})
	go func() { hub.CloseAll(2 * time.Second); close(done) }()
	for _, c := range conns {
		if code := closeCode(t, c); code != websocket.CloseGoingAway {
			t.Fatalf("close code %d", code)
		}
	}
	<-done
	if hub.ClientCount() != 0 {
		t.Fatalf("%d clients left after CloseAll", hub.ClientCount())
	}
}

func TestNoGoroutineLeakAfterChurn(t *testing.T) {
	router := &stubRouter{}
	hub, url := serve(t, router)
	dial(t, url).Close() // warm up the server's own goroutines
	waitIdle := func() {
		for deadline := time.Now().Add(10 * time.Second); hub.ClientCount() != 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("clients not cleaned up")
			}
		}
	}
	waitIdle()
	time.Sleep(50 * time.Millisecond)
	before := runtime.NumGoroutine()
	for i := 0; i < 300; i++ {
		c := dial(t, url) // returns once registered (welcome received)
		c.WriteJSON(map[string]string{"type": "ping"})
		c.Close()
	}
	waitIdle()
	var after int
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if after = runtime.NumGoroutine(); after <= before+2 {
			break
		}
	}
	if after > before+2 {
		t.Fatalf("goroutines: %d before churn, %d after", before, after)
	}
	if router.disconnected.Load() != 301 {
		t.Fatalf("HandleDisconnect ran %d times", router.disconnected.Load())
	}
}
