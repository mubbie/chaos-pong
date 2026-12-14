package game

import (
	"io"
	"log"
	"math"
	"math/rand"
	"os"
	"testing"

	"github.com/mubbie/chaos-pong/backend/internal/game/powerup"
)

const dt = float64(TickDuration) / 1e9

// A ball at the fastest possible speed, aimed at the middle of a paddle
// from any angle, must bounce instead of passing through it.
func TestFastBallDoesNotTunnelThroughPaddle(t *testing.T) {
	for _, side := range []PlayerSide{SideLeft, SideRight} {
		for deg := -60.0; deg <= 60; deg += 5 {
			for offset := 0.0; offset < 1; offset += 0.1 {
				r := testRoom()
				p := r.Player1
				dir := -1.0
				if side == SideRight {
					p, dir = r.Player2, 1.0
				}
				a := deg * math.Pi / 180
				r.Ball.Speed = BallSpeedMax
				r.Ball.VX = dir * BallSpeedMax * math.Cos(a)
				r.Ball.VY = BallSpeedMax * math.Sin(a)
				// Start a few ticks away, shifted by a fraction of a tick so
				// every alignment of ball and paddle face is covered.
				ticks := 5 + offset
				r.Ball.X = p.Paddle.X - dir*(p.Paddle.Width/2+r.Ball.Size/2) - r.Ball.VX*dt*ticks
				r.Ball.Y = p.Paddle.Y - r.Ball.VY*dt*ticks
				bounced := false
				for i := 0; i < 20 && !bounced; i++ {
					r.updateBall(dt)
					r.checkWallCollisions()
					r.checkPaddleCollisions()
					if scored, _ := r.checkScoring(); scored {
						t.Fatalf("side %d angle %.0f offset %.1f: ball passed through the paddle", side, deg, offset)
					}
					bounced = r.Ball.VX*dir < 0
				}
				if !bounced {
					t.Fatalf("side %d angle %.0f: ball never reached the paddle", side, deg)
				}
			}
		}
	}
}

// Random inputs and power-ups over many matches must keep the simulation
// inside the arena and finite.
func TestRandomMatchesKeepInvariants(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	rng := rand.New(rand.NewSource(1))
	finite := func(vs ...float64) bool {
		for _, v := range vs {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return false
			}
		}
		return true
	}
	for match := 0; match < 2000; match++ {
		r := testRoom()
		r.Status = StatusPlaying
		for tick := 0; tick < 3000; tick++ {
			r.Player1.Input = PaddleDirection(rng.Intn(3) - 1)
			r.Player2.Input = PaddleDirection(rng.Intn(3) - 1)
			if rng.Intn(200) == 0 && r.PowerUps.Spawned == nil {
				// Drop a random power-up on the ball to exercise every effect.
				r.PowerUps.Spawned = &powerup.SpawnedPowerUp{
					Type: powerup.PowerUpType(1 + rng.Intn(9)), X: r.Ball.X, Y: r.Ball.Y,
					Size: powerup.PowerUpCollisionSize, Active: true,
				}
				r.PowerUps.SetLastHitter([]string{"left", "right"}[rng.Intn(2)])
			}
			p1, p2 := r.Player1.Score, r.Player2.Score
			if r.advanceLocked(dt) {
				break
			}
			r.Tick++
			if r.Player1.Score < p1 || r.Player2.Score < p2 || r.Player1.Score+r.Player2.Score > p1+p2+1 {
				t.Fatalf("match %d tick %d: score went %d-%d -> %d-%d", match, tick, p1, p2, r.Player1.Score, r.Player2.Score)
			}
			balls := append([]Ball{r.Ball}, r.ExtraBalls...)
			for _, b := range balls {
				if !finite(b.X, b.Y, b.VX, b.VY) || b.Y < b.Size/2-1e-9 || b.Y > ArenaHeight-b.Size/2+1e-9 {
					t.Fatalf("match %d tick %d: ball out of bounds %+v", match, tick, b)
				}
				if speed := math.Hypot(b.VX, b.VY); speed > BallSpeedMax+1e-6 {
					t.Fatalf("match %d tick %d: ball speed %.1f over the cap", match, tick, speed)
				}
			}
			for _, p := range []*Player{r.Player1, r.Player2} {
				h := p.Paddle.Height / 2
				if p.Paddle.Height <= 0 || p.Paddle.Y-h < -1e-9 || p.Paddle.Y+h > ArenaHeight+1e-9 {
					t.Fatalf("match %d tick %d: paddle out of bounds %+v", match, tick, p.Paddle)
				}
			}
		}
	}
}
