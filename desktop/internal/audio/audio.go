// Package audio plays the game's sound effects and spoken announcements.
package audio

import (
	"bytes"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/hajimehoshi/ebiten/v2/audio"
	"github.com/hajimehoshi/ebiten/v2/audio/mp3"

	"fosmfrenzy/assets"
)

const sampleRate = 44100

// Clip names an embedded sound.
type Clip int

const (
	Hit         Clip = iota // a lit button pressed (point scored)
	Miss                    // an unlit button pressed
	OnYourMarks             // start countdown, first stage
	GetSet                  // start countdown, second stage
	Go                      // the game has started
	Three                   // last seconds of a game
	Two                     // last seconds of a game
	One                     // last seconds of a game
	AllDone                 // the game is over
	ScoreIntro              // "Your score was:"
	HighScore               // "Woah, woah woah, that is a high score!"
	numberBase              // Number(0) … Number(MaxNumber) follow
)

// MaxNumber is the highest score with a spoken number.
const MaxNumber = 60

const clipCount = numberBase + MaxNumber + 1

// Number is the clip for n spoken aloud, 0 ≤ n ≤ MaxNumber.
func Number(n int) Clip { return numberBase + Clip(n) }

var fixedNames = [numberBase]string{"hit", "miss", "on_your_marks", "get_set", "go",
	"three", "two", "one", "all_done", "score_intro", "high_score"}

func (c Clip) String() string {
	if c >= 0 && c < numberBase {
		return fixedNames[c]
	}
	return fmt.Sprintf("number %d", c-numberBase)
}

func clipData() ([clipCount][]byte, error) {
	d := [clipCount][]byte{assets.HitMP3, assets.MissMP3, assets.OnYourMarksMP3, assets.GetSetMP3,
		assets.GoMP3, assets.ThreeMP3, assets.TwoMP3, assets.OneMP3, assets.AllDoneMP3,
		assets.ScoreIntroMP3, assets.HighScoreMP3}
	for n := 0; n <= MaxNumber; n++ {
		b, err := assets.Scores.ReadFile(fmt.Sprintf("audio/score/%02d.mp3", n))
		if err != nil {
			return d, err
		}
		d[Number(n)] = b
	}
	return d, nil
}

// SFX holds decoded clips. Each play gets its own player so quick
// repeated presses overlap instead of cutting each other off.
type SFX struct {
	ctx    *audio.Context
	pcm    [clipCount][]byte
	volume float64

	mu     sync.Mutex
	active []*audio.Player // kept referenced until finished
}

// New decodes the embedded clips. volume is 0..1.
func New(volume float64) (*SFX, error) {
	data, err := clipData()
	if err != nil {
		return nil, err
	}
	s := &SFX{volume: volume}
	for c, b := range data {
		pcm, err := decode(b)
		if err != nil {
			return nil, fmt.Errorf("%s sound: %w", Clip(c), err)
		}
		s.pcm[c] = pcm
	}
	s.ctx = audio.NewContext(sampleRate)
	return s, nil
}

func decode(mp3Data []byte) ([]byte, error) {
	s, err := mp3.DecodeF32(bytes.NewReader(mp3Data))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(s)
}

func pcmDuration(pcm []byte) time.Duration {
	return time.Duration(len(pcm)/8) * time.Second / sampleRate // f32 stereo
}

// Length is how long a clip plays (0 on a nil *SFX).
func (s *SFX) Length(c Clip) time.Duration {
	if s == nil || c < 0 || c >= clipCount {
		return 0
	}
	return pcmDuration(s.pcm[c])
}

// Hit plays the point-scored sound. Safe to call on a nil *SFX.
func (s *SFX) Hit() { s.Play(Hit) }

// Miss plays the no-point sound. Safe to call on a nil *SFX.
func (s *SFX) Miss() { s.Play(Miss) }

// Play plays a clip. Safe to call on a nil *SFX.
func (s *SFX) Play(c Clip) {
	if s == nil || s.volume <= 0 || c < 0 || c >= clipCount {
		return
	}
	p := s.ctx.NewPlayerF32FromBytes(s.pcm[c])
	p.SetVolume(s.volume)
	p.Play()

	s.mu.Lock()
	defer s.mu.Unlock()
	live := s.active[:0]
	for _, a := range s.active {
		if a.IsPlaying() {
			live = append(live, a)
		}
	}
	s.active = append(live, p)
}

// ScoreClips is what to say after "All done!": "Your score was:" and the
// number, or the high score line above MaxNumber.
func ScoreClips(score int) []Clip {
	switch {
	case score > MaxNumber:
		return []Clip{ScoreIntro, HighScore}
	case score < 0:
		return nil
	default:
		return []Clip{ScoreIntro, Number(score)}
	}
}

// Queue plays clips one after another without blocking: the game calls
// Update every frame. Safe to use with a nil *SFX (it stays silent).
type Queue struct {
	sfx   *SFX
	gap   time.Duration
	clips []Clip
	next  time.Time
}

// NewQueue makes a queue with gap of silence between clips.
func NewQueue(s *SFX, gap time.Duration) *Queue { return &Queue{sfx: s, gap: gap} }

// Say replaces anything still waiting with clips, the first one now.
func (q *Queue) Say(now time.Time, clips ...Clip) {
	q.clips = append(q.clips[:0], clips...)
	q.next = now
}

// Clear drops anything still waiting.
func (q *Queue) Clear() { q.clips = q.clips[:0] }

// Pending is the number of clips not yet started.
func (q *Queue) Pending() int { return len(q.clips) }

// Update starts the next clip when its turn comes.
func (q *Queue) Update(now time.Time) {
	if len(q.clips) == 0 || now.Before(q.next) {
		return
	}
	c := q.clips[0]
	q.clips = q.clips[1:]
	q.sfx.Play(c)
	q.next = now.Add(q.sfx.Length(c) + q.gap)
}
