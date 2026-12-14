package session

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mubbie/chaos-pong/backend/internal/game"
)

// Busy readers of the room list must not make the lobby look stuck. Polling
// TryLock on the read-write lock lost to them every time, so the health
// check returned 503 and the platform restarted a working server.
func TestHealthyUnderReaderLoad(t *testing.T) {
	h := newHarness(t)
	h.manager.healthCacheTTL = 0
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("room-%d", i)
		h.manager.addRoom(id, game.NewGameRoom(id, game.PlayerInfo{ID: "a" + id}, game.PlayerInfo{ID: "b" + id},
			func(game.GameState) {}, nil, nil))
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					h.manager.roomList()
				}
			}
		}()
	}
	defer func() {
		close(stop)
		wg.Wait()
	}()
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 5; i++ {
		if !h.manager.Healthy(500 * time.Millisecond) {
			t.Fatalf("check %d: busy but working lobby reported unhealthy", i)
		}
	}
}

// While a lock is wedged every check fails, from a single probe that is
// waiting on it rather than one per request, and the lobby is reported
// healthy again once the lock is released.
func TestHealthyWedgedLockUsesOneProbe(t *testing.T) {
	h := newHarness(t)
	h.manager.healthCacheTTL = 0
	var probes atomic.Int32
	h.manager.testHook = func(point string) {
		if point == "health:probe" {
			probes.Add(1)
		}
	}
	h.manager.lobbyMu.Lock()
	var wg sync.WaitGroup
	var healthy atomic.Int32
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h.manager.Healthy(30 * time.Millisecond) {
				healthy.Add(1)
			}
		}()
	}
	wg.Wait()
	start := time.Now()
	stillDown := !h.manager.Healthy(30 * time.Millisecond)
	waited := time.Since(start)
	h.manager.lobbyMu.Unlock()

	if healthy.Load() != 0 || !stillDown {
		t.Fatal("wedged lobby reported healthy")
	}
	if waited > 100*time.Millisecond {
		t.Fatalf("check waited %v on a probe that was already overdue", waited)
	}
	if n := probes.Load(); n != 1 {
		t.Fatalf("%d probes started for one wedged lock", n)
	}
	eventually(t, "lobby not healthy after the lock was released", func() bool {
		return h.manager.Healthy(time.Second)
	})
}

// A health result is reused for a short while, so a stream of requests to
// the health endpoint does not keep taking the lobby's locks.
func TestHealthyCachesResult(t *testing.T) {
	h := newHarness(t)
	h.manager.healthCacheTTL = time.Hour
	if !h.manager.Healthy(time.Second) {
		t.Fatal("idle manager reported unhealthy")
	}
	var probes atomic.Int32
	h.manager.testHook = func(point string) {
		if point == "health:probe" {
			probes.Add(1)
		}
	}
	for i := 0; i < 100; i++ {
		h.manager.Healthy(time.Second)
	}
	if n := probes.Load(); n != 0 {
		t.Fatalf("%d probes started within the cache period", n)
	}
}

// Many requests arriving at once with nothing cached share one probe, even
// those that arrive after it has finished but before the others return.
func TestHealthyBurstStartsOneProbe(t *testing.T) {
	for round := 0; round < 20; round++ {
		h := newHarness(t)
		var probes atomic.Int32
		h.manager.testHook = func(point string) {
			if point == "health:probe" {
				probes.Add(1)
			}
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if !h.manager.Healthy(time.Second) {
					t.Error("idle manager reported unhealthy")
				}
			}()
		}
		close(start)
		wg.Wait()
		if n := probes.Load(); n != 1 {
			t.Fatalf("round %d: a burst of 50 checks started %d probes", round, n)
		}
	}
}

// Once a stuck lock is released, the next check says so, rather than
// repeating the cached failure until it expires.
func TestHealthyRecoversAtOnce(t *testing.T) {
	h := newHarness(t)
	h.manager.healthCacheTTL = time.Hour
	h.manager.lobbyMu.Lock()
	if h.manager.Healthy(20 * time.Millisecond) {
		t.Fatal("wedged lobby reported healthy")
	}
	h.manager.lobbyMu.Unlock()
	eventually(t, "probe did not finish", func() bool {
		h.manager.health.mu.Lock()
		defer h.manager.health.mu.Unlock()
		return h.manager.health.probe == nil
	})
	if !h.manager.Healthy(time.Second) {
		t.Fatal("still unhealthy after the stuck lock was released")
	}
}
