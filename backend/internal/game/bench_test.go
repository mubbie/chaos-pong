package game

import (
	"io"
	"log"
	"os"
	"testing"

	"github.com/mubbie/chaos-pong/backend/internal/ws"
)

// BenchmarkMatchTick measures one server tick of a live match: physics,
// the state snapshot and the JSON frame sent to every viewer. Both paddles
// track the ball so the rally (and the power-ups) keep going.
func BenchmarkMatchTick(b *testing.B) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	r := NewGameRoom("bench",
		PlayerInfo{ID: "6f1c2a52-6c39-4c54-8a43-3f7e6c1f2b10", Name: "Alice"},
		PlayerInfo{ID: "0b8f3e2d-91a4-4c3e-b7a5-5d2e9c8f1a77", Name: "Bob"},
		func(GameState) {}, nil, nil)
	r.Status = StatusPlaying
	b.ReportAllocs()
	bytes := 0
	for i := 0; i < b.N; i++ {
		for _, p := range []*Player{r.Player1, r.Player2} {
			switch {
			case r.Ball.Y < p.Paddle.Y-10:
				p.Input = PaddleDirUp
			case r.Ball.Y > p.Paddle.Y+10:
				p.Input = PaddleDirDown
			default:
				p.Input = PaddleDirNone
			}
		}
		if r.advanceLocked(dt) {
			r.Player1.Score, r.Player2.Score = 0, 0
			r.Status, r.ended = StatusPlaying, false
		}
		state := r.buildState()
		r.Tick++
		data, err := ws.MarshalEnvelope("game_state", state)
		if err != nil {
			b.Fatal(err)
		}
		bytes += len(data)
	}
	b.ReportMetric(float64(bytes)/float64(b.N), "B/frame")
}
