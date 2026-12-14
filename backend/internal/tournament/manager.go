package tournament

import (
	"math/rand"
	"sync"
)

const codeChars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no I/O/0/1 for clarity

// Manager manages all active tournaments.
type Manager struct {
	tournaments map[string]*Tournament // code -> tournament
	mu          sync.RWMutex
}

// NewManager creates a new tournament manager.
func NewManager() *Manager {
	return &Manager{
		tournaments: make(map[string]*Tournament),
	}
}

// Create makes a new tournament with a random 4-letter code.
func (m *Manager) Create(id, hostID string) *Tournament {
	m.mu.Lock()
	defer m.mu.Unlock()

	code := m.generateCode()
	t := NewTournament(id, code, hostID)
	m.tournaments[code] = t
	return t
}

// Get returns a tournament by code.
func (m *Manager) Get(code string) *Tournament {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.tournaments[code]
}

// Remove deletes a tournament by code.
func (m *Manager) Remove(code string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tournaments, code)
}

// RemoveTournament deletes t if it is still registered under its code.
func (m *Manager) RemoveTournament(t *Tournament) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tournaments[t.Code] == t {
		delete(m.tournaments, t.Code)
	}
}

// FindByPlayer finds the code of the unfinished tournament a player is in.
// Finished tournaments stay registered for a while so their result can be
// shown, and by then the player may have joined another one.
func (m *Manager) FindByPlayer(clientID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for code, t := range m.tournaments {
		if t.GetState() != StateComplete && t.HasParticipant(clientID) {
			return code
		}
	}
	return ""
}

// generateCode creates a unique 4-letter code.
func (m *Manager) generateCode() string {
	for {
		code := make([]byte, 4)
		for i := range code {
			code[i] = codeChars[rand.Intn(len(codeChars))]
		}
		s := string(code)
		if _, exists := m.tournaments[s]; !exists {
			return s
		}
	}
}

// Count returns the number of tournaments being tracked.
func (m *Manager) Count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.tournaments)
}
