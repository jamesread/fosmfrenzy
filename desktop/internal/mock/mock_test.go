package mock

import (
	"testing"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/link"
	"fosmfrenzy/internal/session"
)

// A whole pretend game, frame by frame, through the real session logic.
func TestMockGameThroughSession(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	c := newAt(func() time.Time { return now }, 1)
	s := session.New(30 * time.Second)

	feed := func() (connected bool) {
		for _, m := range c.Drain() {
			switch m.Kind {
			case link.KindConnected:
				connected = m.Hello.Board == "mock"
			case link.KindStatus:
				s.ApplyStatus(m.At, m.Status)
				lit := 0
				for _, b := range m.Status.Buttons {
					if b.LED {
						lit++
					}
				}
				if m.Status.State == arduino.StatePlaying {
					third := 1 + int(3*float64(m.Status.ElapsedMs)/float64(m.Status.DurationMs))
					if lit > min(3, third) {
						t.Fatalf("%d lit at %d ms, allowance %d", lit, m.Status.ElapsedMs, third)
					}
				}
			case link.KindStarted:
				s.Started(m.At, m.Status)
			case link.KindEvents:
				s.ApplyEvents(m.Events)
			}
		}
		return connected
	}
	if !feed() {
		t.Fatal("no KindConnected from the mock")
	}

	if !s.RequestStart() {
		t.Fatal("RequestStart refused")
	}
	c.Start(30*time.Second, 3)
	for range 35 * 60 { // 35 s at 60 fps
		now = now.Add(time.Second / 60)
		feed()
	}
	if s.Phase != session.Results {
		t.Fatalf("phase %v after the game, want Results", s.Phase)
	}
	sum := s.Summary()
	t.Logf("score %d, misses %d, expired %d, avg reaction %v", sum.Score, sum.Misses, sum.Expired, sum.AvgReaction)
	if sum.Score < 10 || sum.Misses < 1 || sum.Expired < 1 {
		t.Errorf("unrealistic game: %+v", sum)
	}
	if s.LostEvents != 0 || len(s.Events) != sum.Score+sum.Misses+sum.Expired {
		t.Errorf("events: %d lost, %d received for %+v", s.LostEvents, len(s.Events), sum)
	}

	// A second game starts cleanly; Stop ends it at once.
	s.RequestStart()
	c.Start(30*time.Second, 3)
	now = now.Add(2 * time.Second)
	feed()
	c.Stop()
	feed()
	if s.Phase != session.Results || s.Status.Game != 2 {
		t.Errorf("after Stop: phase %v game %d", s.Phase, s.Status.Game)
	}
}

func TestMockTestCommands(t *testing.T) {
	now := time.Now()
	c := newAt(func() time.Time { return now }, 2)
	c.Drain()
	c.Send("test led 3 1")
	now = now.Add(time.Second)
	var st arduino.Status
	acked := false
	for _, m := range c.Drain() {
		switch m.Kind {
		case link.KindAck:
			acked = m.Ack.OK && m.Cmd == "test led 3 1"
		case link.KindStatus:
			st = m.Status
		}
	}
	if !acked || st.State != arduino.StateTest || !st.Buttons[2].LED || st.Buttons[0].LED {
		t.Fatalf("acked %v, status %+v", acked, st)
	}
	c.Send("test off")
	now = now.Add(time.Second)
	for _, m := range c.Drain() {
		if m.Kind == link.KindStatus {
			st = m.Status
		}
	}
	if st.State != arduino.StateIdle || st.Buttons[2].LED {
		t.Errorf("after test off: %+v", st)
	}
}
