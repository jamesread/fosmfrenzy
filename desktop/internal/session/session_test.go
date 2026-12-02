package session

import (
	"errors"
	"testing"
	"time"

	"fosmfrenzy/internal/arduino"
)

var t0 = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

func playing(game uint32, score, misses int, elapsedMs int64) arduino.Status {
	return arduino.Status{State: arduino.StatePlaying, Game: game, Score: score,
		Misses: misses, DurationMs: 30000, ElapsedMs: elapsedMs, RemainingMs: 30000 - elapsedMs}
}

func started(t *testing.T) *Session {
	t.Helper()
	s := New(30 * time.Second)
	if !s.RequestStart() {
		t.Fatal("RequestStart refused on title screen")
	}
	st := playing(3, 0, 0, 0)
	st.Seq = 10
	s.Started(t0, st)
	return s
}

func TestCountdownRunsFromStartReply(t *testing.T) {
	s := started(t)
	if got := s.Remaining(t0.Add(12 * time.Second)); got != 18*time.Second {
		t.Errorf("remaining = %v, want 18s", got)
	}
	if got := s.Remaining(t0.Add(45 * time.Second)); got != 0 {
		t.Errorf("remaining after end = %v, want 0", got)
	}
}

func TestCannotStartTwice(t *testing.T) {
	s := started(t)
	if s.RequestStart() {
		t.Error("RequestStart allowed while playing")
	}
}

func TestScoreIncreaseFlashesHit(t *testing.T) {
	s := started(t)
	now := t0.Add(2 * time.Second)
	if h, m := s.ApplyStatus(now, playing(3, 1, 0, 2000)); h != 1 || m != 0 {
		t.Errorf("new hits/misses = %d/%d, want 1/0", h, m)
	}
	if s.HitFlash(now) != 1 || s.MissFlash(now) != 0 {
		t.Errorf("hit=%v miss=%v", s.HitFlash(now), s.MissFlash(now))
	}
	if s.HitFlash(now.Add(FlashFor)) != 0 {
		t.Error("flash should fade out")
	}
	if h, m := s.ApplyStatus(now, playing(3, 1, 1, 2100)); h != 0 || m != 1 {
		t.Errorf("new hits/misses = %d/%d, want 0/1", h, m)
	}
	if s.MissFlash(now) != 1 {
		t.Error("miss increase should flash")
	}
}

func TestFinishedStatusShowsResults(t *testing.T) {
	s := started(t)
	st := playing(3, 7, 2, 30000)
	st.State = arduino.StateFinished
	s.ApplyStatus(t0.Add(30*time.Second), st)
	if s.Phase != Results || s.Status.Score != 7 {
		t.Fatalf("phase=%v score=%d", s.Phase, s.Status.Score)
	}
	if !s.CanStart() {
		t.Error("should be able to play again from results")
	}
}

func TestStalePollBeforeStartIsIgnored(t *testing.T) {
	s := New(30 * time.Second)
	s.RequestStart()
	old := playing(2, 9, 0, 30000)
	old.State = arduino.StateFinished
	s.ApplyStatus(t0, old)
	if s.Phase != Starting {
		t.Errorf("phase = %v, want Starting", s.Phase)
	}
}

func TestControllerRebootAbortsGame(t *testing.T) {
	s := started(t)
	s.ApplyStatus(t0.Add(5*time.Second), arduino.Status{State: arduino.StateIdle, Game: 0})
	if s.Phase != Title || s.Err == "" {
		t.Errorf("phase=%v err=%q", s.Phase, s.Err)
	}
}

func TestGameStartedElsewhereAbortsGame(t *testing.T) {
	s := started(t) // game 3
	s.ApplyStatus(t0.Add(5*time.Second), playing(4, 0, 0, 100))
	if s.Phase != Title || s.Err == "" {
		t.Errorf("phase=%v err=%q", s.Phase, s.Err)
	}
	if !s.CanStart() {
		t.Error("should be able to start again")
	}
}

func TestClockResyncsOnDrift(t *testing.T) {
	s := started(t)
	// Local clock says 10s elapsed, controller says 9s: re-anchor.
	now := t0.Add(10 * time.Second)
	s.ApplyStatus(now, playing(3, 0, 0, 9000))
	if got := s.Remaining(now); got != 21*time.Second {
		t.Errorf("remaining = %v, want 21s", got)
	}
}

func TestEventsFilteredAndGapsCounted(t *testing.T) {
	s := started(t) // lastSeq 10
	s.ApplyEvents(arduino.Events{Game: 2, Events: []arduino.Event{{Seq: 11, Type: arduino.EventHit}}})
	if len(s.Events) != 0 {
		t.Fatal("events from another game accepted")
	}
	s.ApplyEvents(arduino.Events{Game: 3, Events: []arduino.Event{
		{Seq: 9, Type: arduino.EventHit},
		{Seq: 11, Type: arduino.EventHit, ReactionMs: 400},
		{Seq: 14, Type: arduino.EventHit, ReactionMs: 200},
		{Seq: 15, Type: arduino.EventMiss},
	}})
	if len(s.Events) != 3 || s.LostEvents != 2 || s.LastSeq() != 15 {
		t.Errorf("events=%d lost=%d last=%d", len(s.Events), s.LostEvents, s.LastSeq())
	}
	// Duplicate delivery is ignored.
	s.ApplyEvents(arduino.Events{Game: 3, Events: []arduino.Event{{Seq: 15, Type: arduino.EventMiss}}})
	if len(s.Events) != 3 {
		t.Error("duplicate event accepted")
	}

	s.Status.Score, s.Status.Misses = 3, 1
	sum := s.Summary()
	if sum.Accuracy != 0.75 || sum.BestReaction != 200*time.Millisecond ||
		sum.AvgReaction != 300*time.Millisecond || sum.ReactionCount != 2 {
		t.Errorf("summary %+v", sum)
	}
}

func TestSnowmanMood(t *testing.T) {
	if m := New(30 * time.Second).Mood(); m != 0 {
		t.Errorf("title mood = %v, want neutral", m)
	}

	s := started(t)
	if m := s.Mood(); m != 0 {
		t.Errorf("fresh game mood = %v, want neutral", m)
	}

	sad := func(expired, misses int) float64 {
		s.Status.Score, s.Status.Expired, s.Status.Misses = 0, expired, misses
		return s.Mood()
	}
	if m := sad(1, 0); m != -0.25 {
		t.Errorf("one missed light = %v, want -0.25", m)
	}
	if m := sad(1, 1); m != -0.5 {
		t.Errorf("missed light + bad press = %v, want -0.5", m)
	}
	if m := sad(9, 3); m != -1 {
		t.Errorf("many misses = %v, want -1", m)
	}

	happy := func(score int) float64 {
		s.Status.Score = score
		return s.Mood()
	}
	if m := happy(1); m <= 0 {
		t.Errorf("one point = %v, want a smile", m)
	}
	prev := 0.0
	for score := 1; score <= MaxHappyScore; score++ {
		m := happy(score)
		if m <= prev {
			t.Errorf("score %d mood %v not happier than %v", score, m, prev)
		}
		prev = m
	}
	if prev != 1 {
		t.Errorf("max mood = %v, want 1", prev)
	}
	if m := happy(40); m != 1 {
		t.Errorf("score 40 mood = %v, want capped at 1", m)
	}

	s.Phase = Results
	if m := happy(0); m != -1 {
		t.Errorf("zero final score mood = %v, want -1", m)
	}
}

func TestStartFailureReturnsToTitle(t *testing.T) {
	s := New(30 * time.Second)
	s.RequestStart()
	s.StartFailed(errors.New("timeout"))
	if s.Phase != Title || s.Err == "" {
		t.Errorf("phase=%v err=%q", s.Phase, s.Err)
	}
}

func TestStartCountdown(t *testing.T) {
	s := New(30 * time.Second)
	if !s.BeginCountdown(t0, 3*time.Second) || s.Phase != Countdown {
		t.Fatalf("BeginCountdown: phase %v, want Countdown", s.Phase)
	}
	if s.CanStart() || s.BeginCountdown(t0, 3*time.Second) {
		t.Error("a second START restarted the countdown")
	}
	if got := s.CountdownLeft(t0.Add(1200 * time.Millisecond)); got != 1800*time.Millisecond {
		t.Errorf("CountdownLeft = %v, want 1.8s", got)
	}
	if got := s.CountdownLeft(t0.Add(5 * time.Second)); got != 0 {
		t.Errorf("CountdownLeft after the end = %v, want 0", got)
	}
	if !s.RequestStart() || s.Phase != Starting {
		t.Errorf("RequestStart after the countdown: phase %v, want Starting", s.Phase)
	}

	s = New(30 * time.Second)
	s.BeginCountdown(t0, 3*time.Second)
	s.CancelCountdown()
	if s.Phase != Title || s.CountdownLeft(t0) != 0 {
		t.Errorf("after cancel: phase %v, want Title", s.Phase)
	}
}
