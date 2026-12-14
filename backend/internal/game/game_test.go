package game

import "testing"

func testRoom() *GameRoom {
	return NewGameRoom("test", PlayerInfo{ID: "left"}, PlayerInfo{ID: "right"}, func(GameState) {}, nil, nil, WithScoreToWin(5))
}

func TestExtraGoalEndsRallyOnce(t *testing.T) {
	r := testRoom()
	r.ExtraBalls = []Ball{{X: 0, Size: BallSize}, {X: ArenaWidth, Size: BallSize}}
	if !r.scoreExtraBall() || len(r.ExtraBalls) != 0 || r.Player1.Score != 1 || r.Player2.Score != 0 || r.Stats.TotalRallies != 1 {
		t.Fatal("simultaneous goals must award one point and clear the rally")
	}
	if r.scoreExtraBall() {
		t.Fatal("scored twice")
	}
}

func TestDeuceAndEndCallback(t *testing.T) {
	r := testRoom()
	calls := 0
	r.onEnd = func(_, winner, _ string, left, right int, _ MatchStats) {
		if !r.mu.TryLock() {
			t.Fatal("callback holds room lock")
		}
		r.mu.Unlock()
		if winner != "right" || left != 4 || right != 6 || r.Stop() {
			t.Fatal("incorrect finished room")
		}
		calls++
	}
	r.mu.Lock()
	r.Player1.Score, r.Player2.Score = 4, 5
	if r.checkWin() {
		t.Fatal("must win by two")
	}
	r.Player2.Score++
	if !r.checkWin() {
		t.Fatal("winning point ignored")
	}
	r.finishLocked()
	if calls != 1 {
		t.Fatal("missing end callback")
	}
}

func TestForfeitOnlyOnce(t *testing.T) {
	r := testRoom()
	if !r.Stop() || r.Stop() {
		t.Fatal("stop must be idempotent")
	}
	if winner, _, _, _, _, done := r.GetForfeitResult("left"); done || winner != "right" {
		t.Fatal("incorrect forfeit")
	}
	if _, _, _, _, _, done := r.GetForfeitResult("right"); !done {
		t.Fatal("duplicate forfeit")
	}
}

// The final state goes out before the end-of-match callback, which frees
// the players: one who has moved on to another room by then must not get a
// frame from this one.
func TestFinalStateBroadcastBeforeEnd(t *testing.T) {
	var events []string
	r := NewGameRoom("test", PlayerInfo{ID: "left"}, PlayerInfo{ID: "right"},
		func(GameState) { events = append(events, "state") }, nil,
		func(string, string, string, int, int, MatchStats) { events = append(events, "end") },
		WithScoreToWin(5))
	r.ForceFinish(5, 0)
	if len(events) != 2 || events[0] != "state" || events[1] != "end" {
		t.Fatalf("events %v, want [state end]", events)
	}
}

func TestResultOnlyForPlayedMatches(t *testing.T) {
	stopped := testRoom()
	stopped.Stop()
	if _, ok := stopped.Result(); ok {
		t.Fatal("a stopped match has no result")
	}
	r := testRoom()
	if _, ok := r.Result(); ok {
		t.Fatal("a match in progress has no result")
	}
	r.ForceFinish(2, 5)
	res, ok := r.Result()
	if !ok || res.WinnerID != "right" || res.P1Score != 2 || res.P2Score != 5 {
		t.Fatalf("Result() = %+v, %v", res, ok)
	}
	r.ForceFinish(2, 5) // a second finish is ignored
}
