package ws

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// A burst of simultaneous connections must not get past MaxClients.
func TestConnectionLimitHoldsUnderBurst(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	hub := NewHub()
	hub.MaxClients = 5
	go hub.Run()
	srv := httptest.NewServer(HandleWebSocket(hub, &stubRouter{}, func(string) bool { return true }))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http")

	var (
		start    = make(chan struct{})
		wg       sync.WaitGroup
		mu       sync.Mutex
		accepted []*websocket.Conn
	)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c, _, err := websocket.DefaultDialer.Dial(url, nil)
			if err != nil {
				return
			}
			mu.Lock()
			accepted = append(accepted, c)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if len(accepted) != hub.MaxClients {
		t.Fatalf("accepted %d connections with MaxClients=%d", len(accepted), hub.MaxClients)
	}

	// Slots are given back when connections end.
	for _, c := range accepted {
		c.Close()
	}
	for deadline := time.Now().Add(2 * time.Second); hub.ClientCount() != 0 || hub.slots.Load() != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("clients=%d slots=%d after every connection closed", hub.ClientCount(), hub.slots.Load())
		}
	}
	dial(t, url)
}

// One client that has stopped reading must not use up the shutdown budget
// and leave everyone else with an abnormal closure.
func TestCloseAllIsNotHeldUpByStalledClient(t *testing.T) {
	hub, url := serve(t, &stubRouter{})

	stalled := dial(t, url) // never read from again
	var stalledClient *Client
	func() {
		hub.mu.RLock()
		defer hub.mu.RUnlock()
		for _, c := range hub.clients {
			stalledClient = c
		}
	}()
	// Fill the socket buffers so the server's writes to it block.
	big := bytes.Repeat([]byte("x"), 256<<10)
	for i := 0; i < sendBufSize; i++ {
		stalledClient.SafeSendRaw(big)
	}
	time.Sleep(300 * time.Millisecond)
	_ = stalled

	const healthy = 10
	codes := make(chan int, healthy)
	for i := 0; i < healthy; i++ {
		c := dial(t, url)
		go func() {
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			for {
				if _, _, err := c.ReadMessage(); err != nil {
					code := websocket.CloseAbnormalClosure
					if ce, ok := err.(*websocket.CloseError); ok {
						code = ce.Code
					}
					codes <- code
					return
				}
			}
		}()
	}

	began := time.Now()
	hub.CloseAll(2 * time.Second)
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("CloseAll took %v", took)
	}
	for i := 0; i < healthy; i++ {
		if code := <-codes; code != websocket.CloseGoingAway {
			t.Fatalf("healthy client closed with %d, want %d", code, websocket.CloseGoingAway)
		}
	}
}

// A connection upgraded after shutdown began is closed too.
func TestConnectionDuringShutdownIsClosed(t *testing.T) {
	hub, url := serve(t, &stubRouter{})
	hub.CloseAll(100 * time.Millisecond)

	c, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		return // refused outright is fine too
	}
	defer c.Close()
	if code := closeCode(t, c); code != websocket.CloseGoingAway {
		t.Fatalf("close code %d", code)
	}
	if hub.ClientCount() != 0 || hub.slots.Load() != 0 {
		t.Fatalf("clients=%d slots=%d after a refused connection", hub.ClientCount(), hub.slots.Load())
	}
}

type panickyRouter struct{ stubRouter }

func (r *panickyRouter) HandleDisconnect(string) { panic("disconnect bug") }

// A panic in disconnect cleanup is contained: the client is still removed
// from the hub and the server keeps running.
func TestDisconnectPanicIsContained(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	hub, url := serve(t, &panickyRouter{})
	dial(t, url).Close()
	for deadline := time.Now().Add(2 * time.Second); hub.ClientCount() != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("client not removed after a panic in disconnect cleanup")
		}
	}
	dial(t, url)
}

// Anyone can send any Origin header as often as they like; the log must not
// grow with them.
func TestRejectedOriginLoggingIsLimited(t *testing.T) {
	var buf syncBuffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	hub := NewHub()
	go hub.Run()
	srv := httptest.NewServer(HandleWebSocket(hub, &stubRouter{}, func(string) bool { return false }))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http")

	origin := "https://evil.example/" + strings.Repeat("a\"b\t", 300)
	var refused atomic.Int64
	for i := 0; i < 50; i++ {
		_, resp, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": {origin}})
		if err != nil && resp != nil && resp.StatusCode == http.StatusForbidden {
			refused.Add(1)
		}
	}
	if refused.Load() != 50 {
		t.Fatalf("refused %d of 50 bad origins", refused.Load())
	}
	out := buf.String()
	if n := strings.Count(out, "rejected origin"); n != 1 {
		t.Fatalf("%d rejected-origin lines for 50 requests:\n%s", n, out)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.Contains(line, "rejected origin") && len(line) > 400 {
			t.Fatalf("rejected-origin line is %d bytes", len(line))
		}
		if strings.Contains(line, "rejected origin") && !strings.Contains(line, `a\"b\t`) {
			t.Fatalf("origin not quoted: %s", line)
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A panic during the upgrade (here from the origin check, which Upgrade
// calls) gives back the connection slot it reserved. net/http recovers the
// panic, so a leaked slot would stay counted until the cap was reached.
func TestPanicDuringUpgradeReleasesSlot(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	hub := NewHub()
	go hub.Run()
	srv := httptest.NewServer(HandleWebSocket(hub, nil, func(string) bool { panic("origin check failed") }))
	defer srv.Close()
	header := http.Header{"Origin": []string{"https://example.test"}}
	if c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), header); err == nil {
		c.Close()
		t.Fatal("upgrade succeeded")
	}
	if n := hub.slots.Load(); n != 0 {
		t.Fatalf("%d connection slots still reserved after a failed upgrade", n)
	}
}
