package tournament

import "testing"

// A finished tournament lingers for a while so players can see the result.
// A player who has since joined another one must be found in the new one,
// or leaving or disconnecting would skip its cleanup.
func TestFindByPlayerSkipsFinishedTournaments(t *testing.T) {
	m := NewManager()
	old := m.Create("old", "p")
	old.AddParticipant("p", "P")
	old.mu.Lock()
	old.State = StateComplete
	old.mu.Unlock()
	cur := m.Create("cur", "p")
	cur.AddParticipant("p", "P")

	for i := 0; i < 50; i++ {
		if got := m.FindByPlayer("p"); got != cur.Code {
			t.Fatalf("found %q, want the active tournament %q", got, cur.Code)
		}
	}
	if got := m.FindByPlayer("nobody"); got != "" {
		t.Fatalf("found %q for a stranger", got)
	}
}

// The delayed cleanup of a finished tournament must not remove a newer
// tournament that reused its code.
func TestRemoveTournamentLeavesReusedCode(t *testing.T) {
	m := NewManager()
	old := m.Create("old", "p")
	m.Remove(old.Code)
	m.mu.Lock()
	reused := NewTournament("new", old.Code, "q")
	m.tournaments[old.Code] = reused
	m.mu.Unlock()

	m.RemoveTournament(old)
	if m.Get(old.Code) != reused {
		t.Fatal("removed a different tournament with the same code")
	}
	m.RemoveTournament(reused)
	if m.Get(old.Code) != nil {
		t.Fatal("tournament not removed")
	}
}
