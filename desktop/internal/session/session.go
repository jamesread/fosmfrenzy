// Package session tracks one player's game against the controller: the
// title → playing → results flow, the countdown clock, and score feedback.
// It is pure state (no I/O, no Ebiten) so it can be unit tested.
package session

import (
	"time"

	"fosmfrenzy/internal/arduino"
)

// Phase is the screen the app is on.
type Phase int

const (
	Title     Phase = iota // waiting for the player to press start
	Countdown              // 3, 2, 1 on screen; nothing sent yet
	Starting               // /start sent, waiting for the controller to confirm
	Playing
	Results
)

// FlashFor is how long hit/miss feedback stays on screen.
const FlashFor = 350 * time.Millisecond

// Session is driven from a single goroutine (the Ebiten Update loop).
type Session struct {
	Phase    Phase
	Duration time.Duration

	// Status is the latest controller status for the current game (or the
	// latest idle status outside a game).
	Status arduino.Status
	// Events are this game's hit/miss/timeout events in order.
	Events []arduino.Event
	// LostEvents counts events the controller dropped from its ring buffer
	// before the app fetched them.
	LostEvents int
	// Err is a user-facing message about the last failure, if any.
	Err string

	game        uint32
	countEnd    time.Time
	startedAt   time.Time
	lastSeq     uint32
	lastHitAt   time.Time
	lastMissAt  time.Time
	finishedAt  time.Time
	haveGameSeq bool
}

// New returns a session on the title screen.
func New(d time.Duration) *Session {
	return &Session{Phase: Title, Duration: d}
}

// CanStart reports whether a new game may be requested now.
func (s *Session) CanStart() bool {
	return s.Phase == Title || s.Phase == Results
}

// BeginCountdown moves to Countdown, ending d after now. The caller sends
// start (RequestStart) once CountdownLeft reaches zero.
func (s *Session) BeginCountdown(now time.Time, d time.Duration) bool {
	if !s.CanStart() {
		return false
	}
	s.Phase = Countdown
	s.countEnd = now.Add(d)
	s.Err = ""
	return true
}

// CountdownLeft is the time left on the countdown (0 when not counting).
func (s *Session) CountdownLeft(now time.Time) time.Duration {
	if s.Phase != Countdown {
		return 0
	}
	return max(0, s.countEnd.Sub(now))
}

// CancelCountdown goes back to the title screen.
func (s *Session) CancelCountdown() {
	if s.Phase == Countdown {
		s.Phase = Title
	}
}

// RequestStart moves to Starting (from the title, results or a countdown);
// the caller then sends start.
func (s *Session) RequestStart() bool {
	if !s.CanStart() && s.Phase != Countdown {
		return false
	}
	s.Phase = Starting
	s.Err = ""
	return true
}

// Started records the controller's reply to /start. now is when the reply
// arrived; the local countdown is anchored to it.
func (s *Session) Started(now time.Time, st arduino.Status) {
	s.Phase = Playing
	s.Status = st
	s.Events = nil
	s.LostEvents = 0
	s.game = st.Game
	s.lastSeq = st.Seq
	s.haveGameSeq = true
	s.lastHitAt, s.lastMissAt = time.Time{}, time.Time{}
	if st.DurationMs > 0 {
		s.Duration = time.Duration(st.DurationMs) * time.Millisecond
	}
	s.startedAt = now.Add(-time.Duration(st.ElapsedMs) * time.Millisecond)
}

// StartFailed returns to the title screen with a short, friendly error;
// the caller logs the technical detail.
func (s *Session) StartFailed(error) {
	s.Phase = Title
	s.Err = "Couldn't reach the button box. Press START to try again."
}

// ApplyStatus folds in a polled status. It returns how many new hits and
// misses this status revealed, so the caller can play feedback sounds.
func (s *Session) ApplyStatus(now time.Time, st arduino.Status) (newHits, newMisses int) {
	switch s.Phase {
	case Starting:
		return 0, 0 // a poll sent before /start; the reply to /start wins
	case Playing:
		if st.Game != s.game {
			// Either way this game is gone: the controller rebooted (game
			// counter went back) or another app instance started a new game.
			s.Phase = Title
			s.Status = st
			if st.Game < s.game || st.State == arduino.StateIdle {
				s.Err = "The button box restarted during the game"
			} else {
				s.Err = "A new game was started somewhere else"
			}
			return 0, 0
		}
		if st.Score > s.Status.Score {
			s.lastHitAt = now
			newHits = st.Score - s.Status.Score
		}
		if st.Misses > s.Status.Misses {
			s.lastMissAt = now
			newMisses = st.Misses - s.Status.Misses
		}
		s.Status = st
		s.resync(now, st)
		if st.State == arduino.StateFinished {
			s.Phase = Results
			s.finishedAt = now
		}
	case Results:
		if st.Game == s.game {
			s.Status = st
		}
	default:
		s.Status = st
	}
	return newHits, newMisses
}

// resync nudges the local clock if it drifts from the controller's.
func (s *Session) resync(now time.Time, st arduino.Status) {
	if st.State != arduino.StatePlaying {
		return
	}
	controller := time.Duration(st.ElapsedMs) * time.Millisecond
	local := now.Sub(s.startedAt)
	if d := local - controller; d > 250*time.Millisecond || d < -250*time.Millisecond {
		s.startedAt = now.Add(-controller)
	}
}

// ApplyEvents folds in events from the controller; anything for another
// game or already seen is ignored. It returns the events that were new, so
// the caller can play feedback sounds for them.
func (s *Session) ApplyEvents(ev arduino.Events) (added []arduino.Event) {
	if !s.haveGameSeq || ev.Game != s.game || (s.Phase != Playing && s.Phase != Results) {
		return nil
	}
	for _, e := range ev.Events {
		if e.Seq <= s.lastSeq {
			continue
		}
		if gap := e.Seq - s.lastSeq - 1; gap > 0 {
			s.LostEvents += int(gap)
		}
		s.Events = append(s.Events, e)
		added = append(added, e)
		s.lastSeq = e.Seq
	}
	return added
}

// ControllerRestarted abandons a game in progress after the controller
// rebooted.
func (s *Session) ControllerRestarted() {
	if s.Phase == Playing || s.Phase == Starting {
		s.Phase = Title
		s.Err = "The button box restarted during the game"
	}
}

// LastSeq is the newest event sequence number this session has seen.
func (s *Session) LastSeq() uint32 { return s.lastSeq }

// Remaining is the countdown value to display.
func (s *Session) Remaining(now time.Time) time.Duration {
	switch s.Phase {
	case Playing:
		r := s.Duration - now.Sub(s.startedAt)
		if r < 0 {
			return 0
		}
		return r
	case Results:
		return 0
	default:
		return s.Duration
	}
}

// HitFlash and MissFlash return 0..1 strength of recent feedback.
func (s *Session) HitFlash(now time.Time) float64  { return flash(now, s.lastHitAt) }
func (s *Session) MissFlash(now time.Time) float64 { return flash(now, s.lastMissAt) }

func flash(now, at time.Time) float64 {
	if at.IsZero() {
		return 0
	}
	d := now.Sub(at)
	if d < 0 || d >= FlashFor {
		return 0
	}
	return 1 - float64(d)/float64(FlashFor)
}

// MaxHappyScore is the score at which the snowman is happiest.
const MaxHappyScore = 15

// sadAfterMisses is how many missed chances (lights missed plus presses on
// an unlit button) with no points make the snowman fully sad.
const sadAfterMisses = 4

// Mood is the snowman's mood from -1 (sad) through 0 (neutral) to 1
// (happiest). It is neutral outside a game, gets happier with every point
// up to MaxHappyScore, and gets sadder with missed chances while the score
// is still zero.
func (s *Session) Mood() float64 {
	if s.Phase != Playing && s.Phase != Results {
		return 0
	}
	score := s.Status.Score
	if score > 0 {
		// Even one point gets a visible smile.
		n := min(score, MaxHappyScore)
		return 0.15 + 0.85*float64(n-1)/float64(MaxHappyScore-1)
	}
	if s.Phase == Results {
		return -1
	}
	missed := s.Status.Expired + s.Status.Misses
	return -min(1, float64(missed)/sadAfterMisses)
}

// Summary is the results-screen breakdown.
type Summary struct {
	Score, Misses, Expired int
	// Accuracy is hits / presses, or -1 with no presses.
	Accuracy      float64
	AvgReaction   time.Duration
	BestReaction  time.Duration
	ReactionCount int
}

// Summary computes results for the current game.
func (s *Session) Summary() Summary {
	sum := Summary{
		Score:    s.Status.Score,
		Misses:   s.Status.Misses,
		Expired:  s.Status.Expired,
		Accuracy: -1,
	}
	if presses := sum.Score + sum.Misses; presses > 0 {
		sum.Accuracy = float64(sum.Score) / float64(presses)
	}
	var total time.Duration
	for _, e := range s.Events {
		if e.Type != arduino.EventHit {
			continue
		}
		r := time.Duration(e.ReactionMs) * time.Millisecond
		total += r
		if sum.ReactionCount == 0 || r < sum.BestReaction {
			sum.BestReaction = r
		}
		sum.ReactionCount++
	}
	if sum.ReactionCount > 0 {
		sum.AvgReaction = total / time.Duration(sum.ReactionCount)
	}
	return sum
}
