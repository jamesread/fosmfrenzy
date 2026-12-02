package audio

import (
	"testing"
	"time"
)

func TestEmbeddedSoundsDecode(t *testing.T) {
	data, err := clipData()
	if err != nil {
		t.Fatal(err)
	}
	for c, mp3Data := range data {
		name := Clip(c).String()
		pcm, err := decode(mp3Data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d := pcmDuration(pcm)
		t.Logf("%s: %v", name, d.Round(time.Millisecond))
		if d < 200*time.Millisecond || d > 4*time.Second {
			t.Errorf("%s: unexpected length %v", name, d)
		}
	}
}

// Countdown clips must finish before the next one: the end-of-game 3, 2, 1
// are 1 s apart, the start countdown's stages 1.5 s (game.countdownStage).
func TestCountdownClipsFitTheirSlot(t *testing.T) {
	data, _ := clipData()
	for c, slot := range map[Clip]time.Duration{Three: time.Second, Two: time.Second, One: time.Second,
		OnYourMarks: 1500 * time.Millisecond, GetSet: 1500 * time.Millisecond} {
		pcm, err := decode(data[c])
		if err != nil {
			t.Fatal(err)
		}
		if d := pcmDuration(pcm); d > slot {
			t.Errorf("%s: %v is longer than %v", c, d, slot)
		}
	}
}

func TestScoreClips(t *testing.T) {
	for _, tc := range []struct {
		score int
		want  []Clip
	}{
		{0, []Clip{ScoreIntro, Number(0)}},
		{42, []Clip{ScoreIntro, Number(42)}},
		{60, []Clip{ScoreIntro, Number(60)}},
		{61, []Clip{ScoreIntro, HighScore}},
		{999, []Clip{ScoreIntro, HighScore}},
		{-1, nil},
	} {
		got := ScoreClips(tc.score)
		if len(got) != len(tc.want) {
			t.Fatalf("score %d: %v, want %v", tc.score, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("score %d: %v, want %v", tc.score, got, tc.want)
			}
		}
	}
	if Number(MaxNumber) != clipCount-1 {
		t.Errorf("Number(%d) = %d, want last clip %d", MaxNumber, Number(MaxNumber), clipCount-1)
	}
}

func TestQueuePlaysInOrderWithNilSFX(t *testing.T) {
	q := NewQueue(nil, 100*time.Millisecond)
	t0 := time.Now()
	q.Say(t0, AllDone, ScoreIntro, Number(7))
	q.Update(t0)
	if q.Pending() != 2 {
		t.Fatalf("after first update: %d pending, want 2", q.Pending())
	}
	q.Update(t0.Add(50 * time.Millisecond)) // gap not over
	if q.Pending() != 2 {
		t.Fatalf("played inside the gap: %d pending", q.Pending())
	}
	q.Update(t0.Add(100 * time.Millisecond))
	q.Update(t0.Add(200 * time.Millisecond))
	if q.Pending() != 0 {
		t.Fatalf("%d pending, want 0", q.Pending())
	}
	q.Say(t0, AllDone, ScoreIntro)
	q.Clear()
	if q.Pending() != 0 {
		t.Fatal("Clear left clips")
	}
}

func TestNilSFXIsSilent(t *testing.T) {
	var s *SFX
	s.Hit()
	s.Miss()
	s.Play(Go)
	s.Play(Number(MaxNumber))
	if s.Length(AllDone) != 0 {
		t.Error("nil Length should be 0")
	}
}
