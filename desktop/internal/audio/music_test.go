package audio

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"fosmfrenzy/assets"
)

func TestMusicDecodes(t *testing.T) {
	for name, b := range map[string][]byte{"menu": assets.MenuMP3, "gameplay": assets.GameplayMP3} {
		start := time.Now()
		pcm, err := decodeMusic(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d := pcmDuration16(pcm)
		t.Logf("%s: %v, decoded in %v", name, d.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
		if d < 30*time.Second {
			t.Errorf("%s: only %v", name, d)
		}
		if name == "gameplay" {
			if pcmOffset16(gameLoopEnd)+sampleRate/10*4 > int64(len(pcm)) {
				t.Errorf("gameplay: %v is too short for the loop ending at %v", d, gameLoopEnd)
			}
			t.Logf("gameplay loudness by second: %s", loudness(pcm))
		}
	}
}

// loudness is the RMS level of each second, for eyeballing the build.
func loudness(pcm []byte) string {
	var out []string
	const sec = sampleRate * 4
	for i := 0; i+sec <= len(pcm); i += sec {
		var sum float64
		for j := i; j < i+sec; j += 2 {
			v := float64(int16(binary.LittleEndian.Uint16(pcm[j:]))) / 32768
			sum += v * v
		}
		out = append(out, fmt.Sprintf("%.2f", math.Sqrt(sum/float64(sec/2))))
	}
	return strings.Join(out, " ")
}

type fakePlayer struct {
	playing bool
	rewinds int
	volume  float64
}

func (p *fakePlayer) Play()               { p.playing = true }
func (p *fakePlayer) Pause()              { p.playing = false }
func (p *fakePlayer) Rewind() error       { p.rewinds++; return nil }
func (p *fakePlayer) IsPlaying() bool     { return p.playing }
func (p *fakePlayer) SetVolume(v float64) { p.volume = v }

func TestMusicCrossfade(t *testing.T) {
	menu, game := &fakePlayer{}, &fakePlayer{}
	m := &Music{volume: 1}
	m.players[MenuTrack], m.players[GameTrack] = menu, game
	t0 := time.Now()
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

	m.Play(MenuTrack, time.Second, time.Second)
	for ms := 0; ms <= 1000; ms += 50 {
		m.Update(at(ms))
	}
	if !menu.playing || menu.volume != 1 {
		t.Fatalf("menu after fade-in: playing %v volume %v", menu.playing, menu.volume)
	}

	m.Play(GameTrack, 200*time.Millisecond, time.Second)
	m.Play(GameTrack, 200*time.Millisecond, time.Second) // repeated: no restart
	if game.rewinds != 1 || !game.playing {
		t.Fatalf("game: rewinds %d playing %v", game.rewinds, game.playing)
	}
	for ms := 1050; ms <= 1500; ms += 50 {
		m.Update(at(ms))
	}
	if game.volume != 1 || menu.volume == 0 || !menu.playing {
		t.Fatalf("mid-crossfade: game %v, menu %v (playing %v)", game.volume, menu.volume, menu.playing)
	}
	for ms := 1550; ms <= 2100; ms += 50 {
		m.Update(at(ms))
	}
	if menu.volume != 0 || menu.playing {
		t.Fatalf("menu after fade-out: volume %v playing %v", menu.volume, menu.playing)
	}

	// The menu faded out completely, so it starts again from the top.
	m.Play(MenuTrack, time.Second, time.Second)
	if menu.rewinds != 2 || !menu.playing {
		t.Fatalf("menu restart: rewinds %d playing %v", menu.rewinds, menu.playing)
	}
	// A new game while the last one is still fading restarts it.
	m.Play(GameTrack, 0, 0)
	m.Update(at(2150))
	if game.rewinds != 2 || game.volume != 1 || menu.volume != 0 {
		t.Fatalf("game restart: rewinds %d volume %v, menu %v", game.rewinds, game.volume, menu.volume)
	}
}

func TestNilMusicIsSilent(t *testing.T) {
	var m *Music
	m.Play(GameTrack, time.Second, time.Second)
	m.Update(time.Now())
	if m.Playing() != NoTrack {
		t.Error("nil music claims to play")
	}
	if m, err := NewMusic(nil, 1, time.Minute); m != nil || err != nil {
		t.Errorf("NewMusic(nil) = %v, %v", m, err)
	}
}
