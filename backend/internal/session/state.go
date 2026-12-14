package session

import (
	"log"
	"math/rand"
	"time"

	"github.com/mubbie/chaos-pong/backend/internal/game"
	"github.com/mubbie/chaos-pong/backend/internal/ws"
)

// The helpers in this file are the only code that takes the manager's inner
// locks (mu, specMu, rematchMu, privateMu, tauntMu), and every one of them
// unlocks with defer. A panic in a message handler is recovered and only
// closes that connection; a lock it left held would freeze the lobby for
// everyone else.

// --- Rooms ---

func (m *Manager) addRoom(roomID string, room *game.GameRoom) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rooms[roomID] = room
}

// takeRoom removes a room and returns it, or nil if it was already gone.
func (m *Manager) takeRoom(roomID string) *game.GameRoom {
	m.mu.Lock()
	defer m.mu.Unlock()
	room := m.rooms[roomID]
	delete(m.rooms, roomID)
	return room
}

// roomWithPlayer returns the room a client is playing in, if any.
func (m *Manager) roomWithPlayer(clientID string) (string, *game.GameRoom) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for id, room := range m.rooms {
		if room.HasPlayer(clientID) {
			return id, room
		}
	}
	return "", nil
}

// roomList returns a snapshot of the registered rooms.
func (m *Manager) roomList() map[string]*game.GameRoom {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rooms := make(map[string]*game.GameRoom, len(m.rooms))
	for id, room := range m.rooms {
		rooms[id] = room
	}
	return rooms
}

// --- Spectators ---

func (m *Manager) addSpectator(roomID string, c *ws.Client) {
	m.specMu.Lock()
	defer m.specMu.Unlock()
	m.spectators[roomID] = append(m.spectators[roomID], c)
}

func (m *Manager) removeSpectator(roomID, clientID string) {
	m.specMu.Lock()
	defer m.specMu.Unlock()
	m.removeSpectatorLocked(roomID, clientID)
}

// removeSpectatorEverywhere removes a client from every room it watches.
func (m *Manager) removeSpectatorEverywhere(clientID string) {
	m.specMu.Lock()
	defer m.specMu.Unlock()
	for roomID, specs := range m.spectators {
		for _, s := range specs {
			if s.ID == clientID {
				m.removeSpectatorLocked(roomID, clientID)
				break
			}
		}
	}
}

// takeSpectators removes and returns a room's spectators.
func (m *Manager) takeSpectators(roomID string) []*ws.Client {
	m.specMu.Lock()
	defer m.specMu.Unlock()
	specs := m.spectators[roomID]
	delete(m.spectators, roomID)
	return specs
}

func (m *Manager) spectatorCount(roomID string) int {
	m.specMu.RLock()
	defer m.specMu.RUnlock()
	return len(m.spectators[roomID])
}

// eachSpectator calls fn for every spectator of a room. fn must not block.
func (m *Manager) eachSpectator(roomID string, fn func(*ws.Client)) {
	m.specMu.RLock()
	defer m.specMu.RUnlock()
	for _, s := range m.spectators[roomID] {
		fn(s)
	}
}

// removeSpectatorLocked removes a spectator from a room. Must hold specMu write lock.
func (m *Manager) removeSpectatorLocked(roomID, clientID string) {
	specs := m.spectators[roomID]
	for i, s := range specs {
		if s.ID == clientID {
			m.spectators[roomID] = append(specs[:i], specs[i+1:]...)
			break
		}
	}
	if len(m.spectators[roomID]) == 0 {
		delete(m.spectators, roomID)
	}
}

// --- Cooldowns ---

// cooldownOver reports whether a client's last action tracked in cooldowns
// was at least d ago, and if so records a new one now.
func (m *Manager) cooldownOver(cooldowns map[string]time.Time, clientID string, d time.Duration) bool {
	m.tauntMu.Lock()
	defer m.tauntMu.Unlock()
	now := time.Now()
	if last, ok := cooldowns[clientID]; ok && now.Sub(last) < d {
		return false
	}
	cooldowns[clientID] = now
	return true
}

func (m *Manager) forgetCooldowns(clientID string) {
	m.tauntMu.Lock()
	defer m.tauntMu.Unlock()
	delete(m.tauntCooldowns, clientID)
	delete(m.spectatorReactionCooldowns, clientID)
}

// --- Rematches ---

// offerRematch registers a rematch offer that lapses after 10 seconds.
func (m *Manager) offerRematch(rs *rematchState) {
	m.rematchMu.Lock()
	defer m.rematchMu.Unlock()
	rs.Timer = time.AfterFunc(10*time.Second, func() {
		if !m.dropRematch(rs) {
			return
		}
		for _, id := range []string{rs.Player1ID, rs.Player2ID} {
			if c := m.hub.GetClient(id); c != nil {
				c.SendMessage("rematch_status", rematchStatusPayload{Status: "timeout", RoomID: rs.RoomID})
			}
		}
	})
	m.rematches[rs.RoomID] = rs
}

// dropRematch removes rs if it is still the offer for its room.
func (m *Manager) dropRematch(rs *rematchState) bool {
	m.rematchMu.Lock()
	defer m.rematchMu.Unlock()
	if m.rematches[rs.RoomID] != rs {
		return false
	}
	delete(m.rematches, rs.RoomID)
	return true
}

// Results of requestRematch.
const (
	rematchUnknown = iota // no offer for that room (lapsed or never made)
	rematchIgnored        // the client was not in that match
	rematchWaiting        // waiting for the other player
	rematchAgreed         // both asked; the offer has been removed
)

func (m *Manager) requestRematch(roomID, clientID string) (*rematchState, int) {
	m.rematchMu.Lock()
	defer m.rematchMu.Unlock()
	rs, ok := m.rematches[roomID]
	if !ok {
		return nil, rematchUnknown
	}
	if clientID != rs.Player1ID && clientID != rs.Player2ID {
		return nil, rematchIgnored
	}
	rs.Requests[clientID] = true
	if len(rs.Requests) < 2 {
		return rs, rematchWaiting
	}
	rs.Timer.Stop()
	delete(m.rematches, roomID)
	return rs, rematchAgreed
}

// cancelRematch withdraws the offer for a room, if any.
func (m *Manager) cancelRematch(roomID string) {
	m.rematchMu.Lock()
	defer m.rematchMu.Unlock()
	if rs, ok := m.rematches[roomID]; ok {
		rs.Timer.Stop()
		delete(m.rematches, roomID)
	}
}

// cancelRematchesOf withdraws every offer involving a client and returns them.
func (m *Manager) cancelRematchesOf(clientID string) []*rematchState {
	m.rematchMu.Lock()
	defer m.rematchMu.Unlock()
	var out []*rematchState
	for roomID, rs := range m.rematches {
		if rs.Player1ID == clientID || rs.Player2ID == clientID {
			rs.Timer.Stop()
			delete(m.rematches, roomID)
			out = append(out, rs)
		}
	}
	return out
}

// --- Private lobbies ---

const privateLobbyCodeChars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// generatePrivateLobbyCodeLocked returns an unused code. Must hold privateMu.
func (m *Manager) generatePrivateLobbyCodeLocked() string {
	for {
		code := make([]byte, 4)
		for i := range code {
			code[i] = privateLobbyCodeChars[rand.Intn(len(privateLobbyCodeChars))]
		}
		s := string(code)
		if _, exists := m.privateLobbies[s]; !exists {
			return s
		}
	}
}

// openPrivateLobby registers a lobby that expires after two minutes.
func (m *Manager) openPrivateLobby(hostID, hostName string, scoreToWin int) *PrivateLobby {
	m.privateMu.Lock()
	defer m.privateMu.Unlock()
	lobby := &PrivateLobby{
		Code:       m.generatePrivateLobbyCodeLocked(),
		HostID:     hostID,
		HostName:   hostName,
		ScoreToWin: scoreToWin,
		CreatedAt:  time.Now(),
	}
	lobby.Timer = time.AfterFunc(2*time.Minute, func() { m.expirePrivateLobby(lobby) })
	m.privateLobbies[lobby.Code] = lobby
	return lobby
}

func (m *Manager) expirePrivateLobby(lobby *PrivateLobby) {
	m.lobbyMu.Lock()
	defer m.lobbyMu.Unlock()
	if !m.dropPrivateLobby(lobby) {
		return
	}
	if c := m.hub.GetClient(lobby.HostID); c != nil {
		c.ClearRoomID("private:" + lobby.Code)
		c.SendMessage("error", errorPayload{
			Code:    "LOBBY_EXPIRED",
			Message: "Private lobby expired (2 minute timeout).",
		})
	}
	log.Printf("[private] lobby %s expired", lobby.Code)
}

// dropPrivateLobby removes lobby if it is still registered.
func (m *Manager) dropPrivateLobby(lobby *PrivateLobby) bool {
	m.privateMu.Lock()
	defer m.privateMu.Unlock()
	if m.privateLobbies[lobby.Code] != lobby {
		return false
	}
	lobby.Timer.Stop()
	delete(m.privateLobbies, lobby.Code)
	return true
}

// claimPrivateLobby removes and returns the lobby with that code for a
// joiner, or returns an error code.
func (m *Manager) claimPrivateLobby(code, joinerID string) (*PrivateLobby, string) {
	m.privateMu.Lock()
	defer m.privateMu.Unlock()
	lobby, ok := m.privateLobbies[code]
	if !ok {
		return nil, "LOBBY_NOT_FOUND"
	}
	if lobby.HostID == joinerID {
		return nil, "SELF_JOIN"
	}
	lobby.Timer.Stop()
	delete(m.privateLobbies, code)
	return lobby, ""
}

// closePrivateLobby removes the lobby with that code, if any.
func (m *Manager) closePrivateLobby(code string) {
	m.privateMu.Lock()
	defer m.privateMu.Unlock()
	if lobby, ok := m.privateLobbies[code]; ok {
		lobby.Timer.Stop()
		delete(m.privateLobbies, code)
	}
}

// closePrivateLobbiesOf removes every lobby a client is hosting.
func (m *Manager) closePrivateLobbiesOf(hostID string) {
	m.privateMu.Lock()
	defer m.privateMu.Unlock()
	for code, lobby := range m.privateLobbies {
		if lobby.HostID == hostID {
			lobby.Timer.Stop()
			delete(m.privateLobbies, code)
			log.Printf("[private] lobby %s removed (host %s disconnected)", code, hostID)
		}
	}
}

// --- Liveness ---

// Healthy reports whether every lock that guards the lobby can be taken
// within timeout. A handler stuck while holding one would leave matchmaking
// frozen while the process still answered HTTP; this lets the health check
// see it so the platform restarts the server.
func (m *Manager) Healthy(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	locks := []interface {
		TryLock() bool
		Unlock()
	}{&m.lobbyMu, &m.mu, &m.specMu, &m.rematchMu, &m.privateMu, &m.tauntMu}
	for _, l := range locks {
		for !l.TryLock() {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(time.Millisecond)
		}
		l.Unlock()
	}
	return true
}
