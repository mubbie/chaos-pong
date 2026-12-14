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
