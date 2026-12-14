package session

import (
	"encoding/json"
	"io"
	"log"
	"math/rand"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Several clients sending random messages (valid and not) at once must not
// panic, deadlock or race, and once they all disconnect nothing may be left
// behind: no rooms, spectators, lobbies, tournaments, rematches or queue
// entries.
func TestRandomMessageStormLeavesNoState(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	h := newHarness(t)
	types := []string{
		"join_queue", "leave_queue", "player_input", "ping", "taunt", "rematch_request",
		"list_matches", "spectate_match", "leave_spectate", "spectator_reaction",
		"create_tournament", "join_tournament", "start_tournament", "continue_tournament",
		"leave_match", "pause_game", "leave_tournament", "create_private", "join_private",
		"leave_private", "bogus",
	}
	var mu sync.Mutex
	var roomIDs, codes []string
	pick := func(rng *rand.Rand, list *[]string) string {
		mu.Lock()
		defer mu.Unlock()
		xs := *list
		if len(xs) == 0 || rng.Intn(5) == 0 {
			return "nope"
		}
		return xs[rng.Intn(len(xs))]
	}

	const clients = 8
	var wg sync.WaitGroup
	for i := 0; i < clients; i++ {
		c, _ := h.connect()
		wg.Add(2)
		go func() { // collect room IDs and codes so messages can target them
			defer wg.Done()
			for {
				var env struct {
					Type    string
					Payload json.RawMessage
				}
				if c.ReadJSON(&env) != nil {
					return
				}
				var p struct{ RoomID, Code string }
				json.Unmarshal(env.Payload, &p)
				mu.Lock()
				if p.RoomID != "" {
					roomIDs = append(roomIDs, p.RoomID)
				}
				if p.Code != "" {
					codes = append(codes, p.Code)
				}
				mu.Unlock()
			}
		}()
		go func(seed int64, c *websocket.Conn) {
			defer wg.Done()
			defer c.Close()
			rng := rand.New(rand.NewSource(seed))
			for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
				kind := types[rng.Intn(len(types))]
				payload := map[string]any{
					"name": []string{"", "Al", "\n"}[rng.Intn(3)], "direction": rng.Intn(5) - 2,
					"tauntId": rng.Intn(8), "reactionId": rng.Intn(8), "scoreToWin": rng.Intn(12),
					"roomId": pick(rng, &roomIDs), "code": pick(rng, &codes), "clientTime": 1,
				}
				if c.WriteJSON(map[string]any{"type": kind, "payload": payload}) != nil {
					return
				}
				time.Sleep(time.Duration(rng.Intn(15)) * time.Millisecond)
			}
		}(int64(i), c)
	}
	wg.Wait()

	m := h.manager
	eventually(t, "state left behind after every client disconnected", func() bool {
		m.mu.RLock()
		rooms := len(m.rooms)
		m.mu.RUnlock()
		m.specMu.RLock()
		specs := len(m.spectators)
		m.specMu.RUnlock()
		m.privateMu.Lock()
		lobbies := len(m.privateLobbies)
		m.privateMu.Unlock()
		m.rematchMu.Lock()
		rematches := len(m.rematches)
		m.rematchMu.Unlock()
		m.tauntMu.Lock()
		cooldowns := len(m.tauntCooldowns) + len(m.spectatorReactionCooldowns)
		m.tauntMu.Unlock()
		left := rooms + specs + lobbies + rematches + cooldowns + m.QueueSize() + h.hub.ClientCount()
		if left != 0 {
			t.Logf("rooms=%d spectators=%d lobbies=%d rematches=%d cooldowns=%d queue=%d clients=%d",
				rooms, specs, lobbies, rematches, cooldowns, m.QueueSize(), h.hub.ClientCount())
		}
		return left == 0 && m.tournamentMgr.Count() == 0
	})
}
