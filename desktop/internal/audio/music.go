package audio

import (
	"bytes"
	"fmt"
	"io"
	"time"

	"github.com/hajimehoshi/ebiten/v2/audio"
	"github.com/hajimehoshi/ebiten/v2/audio/mp3"

	"fosmfrenzy/assets"
)

// Track names a music track.
type Track int

const (
	NoTrack   Track = iota // silence
	MenuTrack              // calm title-screen loop
	GameTrack              // count-in, then builds over one game
	numTracks
)

func (t Track) String() string {
	return [...]string{"none", "menu", "game"}[t]
}

// Gameplay track layout (assets.GameplayMP3), measured from its loudness:
// quiet until ~9.5 s, building, peaking 26-29 s with a final hit at ~28.75 s,
// then ringing out by ~32 s. It starts on "GO!", so it fits a game of
// GameTrackFits. For a longer game the build and peak (gameLoopStart to
// gameLoopEnd, just before the final hit) loop until the end.
const (
	GameTrackFits = 30 * time.Second
	gameLoopStart = 19250 * time.Millisecond
	gameLoopEnd   = 28 * time.Second
)

// player is the part of *audio.Player that Music uses (faked in tests).
type player interface {
	Play()
	Pause()
	Rewind() error
	IsPlaying() bool
	SetVolume(float64)
}

// Music crossfades between looping tracks. Play picks the track; Update,
// called every frame, moves the volumes. Safe to use as a nil *Music
// (silent).
type Music struct {
	volume  float64
	players [numTracks]player // NoTrack has none

	want    Track
	gain    [numTracks]float64 // 0..1 fade level per track
	fadeIn  time.Duration
	fadeOut time.Duration
	last    time.Time
}

// NewMusic decodes the music and builds players on s's audio context:
// the menu loops, and the game track loops its peak if gameLen is longer
// than GameTrackFits. volume is 0..1; at 0 nothing is decoded and Music
// stays silent. Decoding takes seconds (resampling), so call it off the
// game loop.
func NewMusic(s *SFX, volume float64, gameLen time.Duration) (*Music, error) {
	if s == nil || volume <= 0 {
		return nil, nil
	}
	menu, err := decodeMusic(assets.MenuMP3)
	if err != nil {
		return nil, fmt.Errorf("menu music: %w", err)
	}
	game, err := decodeMusic(assets.GameplayMP3)
	if err != nil {
		return nil, fmt.Errorf("gameplay music: %w", err)
	}
	// Keep ~0.1 s after each loop end: InfiniteLoop blends it into the
	// loop start so the joint doesn't click.
	const blend = sampleRate / 10 * 4
	menuLoop := audio.NewInfiniteLoop(bytes.NewReader(menu), int64(len(menu)-blend))
	var gameSrc io.Reader = bytes.NewReader(game)
	if gameLen > GameTrackFits {
		ls, le := pcmOffset16(gameLoopStart), pcmOffset16(gameLoopEnd)
		if le+blend > int64(len(game)) {
			return nil, fmt.Errorf("gameplay music is %v, too short for its loop", pcmDuration16(game))
		}
		gameSrc = audio.NewInfiniteLoopWithIntro(bytes.NewReader(game), ls, le-ls)
	}

	m := &Music{volume: volume}
	for t, src := range map[Track]io.Reader{MenuTrack: menuLoop, GameTrack: gameSrc} {
		p, err := s.ctx.NewPlayer(src)
		if err != nil {
			return nil, fmt.Errorf("%s music: %w", t, err)
		}
		// Small buffer so a fade or rewind is heard promptly.
		p.SetBufferSize(100 * time.Millisecond)
		m.players[t] = p
	}
	return m, nil
}

// decodeMusic returns 16-bit stereo PCM at the game's sample rate.
func decodeMusic(b []byte) ([]byte, error) {
	s, err := mp3.DecodeWithSampleRate(sampleRate, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(s)
}

func pcmOffset16(d time.Duration) int64 { return int64(d * sampleRate / time.Second * 4) }

func pcmDuration16(pcm []byte) time.Duration {
	return time.Duration(len(pcm)/4) * time.Second / sampleRate
}

// Play fades t in over fadeIn and every other track out over fadeOut. The
// game track always restarts from its count-in; the menu restarts from the
// top if it had faded out completely. Repeating the current track is a
// no-op, so the caller may call Play every frame.
func (m *Music) Play(t Track, fadeIn, fadeOut time.Duration) {
	if m == nil || t == m.want {
		return
	}
	m.want, m.fadeIn, m.fadeOut = t, fadeIn, fadeOut
	p := m.players[t]
	if p == nil {
		return
	}
	if t == GameTrack || m.gain[t] == 0 {
		m.gain[t] = 0
		p.SetVolume(0)
		p.Pause()
		_ = p.Rewind() // only fails for a player that is closed
	}
	p.Play()
}

// Playing is the track most recently asked for.
func (m *Music) Playing() Track {
	if m == nil {
		return NoTrack
	}
	return m.want
}

// Update moves the fades on; call it every frame.
func (m *Music) Update(now time.Time) {
	if m == nil {
		return
	}
	dt := time.Duration(0)
	if !m.last.IsZero() {
		dt = min(now.Sub(m.last), 100*time.Millisecond) // no jump after a stall
	}
	m.last = now
	for t := MenuTrack; t < numTracks; t++ {
		p := m.players[t]
		if p == nil {
			continue
		}
		if t == m.want {
			m.gain[t] = step(m.gain[t], 1, dt, m.fadeIn)
		} else {
			m.gain[t] = step(m.gain[t], 0, dt, m.fadeOut)
		}
		g := m.gain[t]
		p.SetVolume(m.volume * g * g) // squared: sounds like an even fade
		if g == 0 && t != m.want && p.IsPlaying() {
			p.Pause()
		}
	}
}

// step moves v toward target at a rate that covers 0..1 in fade.
func step(v, target float64, dt, fade time.Duration) float64 {
	if fade <= 0 {
		return target
	}
	d := float64(dt) / float64(fade)
	if v < target {
		return min(target, v+d)
	}
	return max(target, v-d)
}
