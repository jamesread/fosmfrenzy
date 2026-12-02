// Package assets embeds game media.
package assets

import "embed"

// HitMP3 plays when a lit button is pressed (point scored).
// Generated with ElevenLabs sound effects.
//
//go:embed audio/hit.mp3
var HitMP3 []byte

// MissMP3 plays when an unlit button is pressed (no point).
// Generated with ElevenLabs sound effects.
//
//go:embed audio/miss.mp3
var MissMP3 []byte

// Spoken announcements, ElevenLabs text to speech (voice "Liam"): "On
// your marks…", "Get set!", "GO!", the 3, 2, 1 over the last seconds of
// a game, "All done!", then the final score.
var (
	//go:embed audio/on_your_marks.mp3
	OnYourMarksMP3 []byte
	//go:embed audio/get_set.mp3
	GetSetMP3 []byte
	//go:embed audio/go.mp3
	GoMP3 []byte
	//go:embed audio/three.mp3
	ThreeMP3 []byte
	//go:embed audio/two.mp3
	TwoMP3 []byte
	//go:embed audio/one.mp3
	OneMP3 []byte
	//go:embed audio/all_done.mp3
	AllDoneMP3 []byte
	//go:embed audio/score_intro.mp3
	ScoreIntroMP3 []byte // "Your score was:"
	//go:embed audio/high_score.mp3
	HighScoreMP3 []byte // "Woah, woah woah, that is a high score!"
)

// Scores holds score/00.mp3 … score/60.mp3, the numbers spoken after
// "Your score was:".
//
//go:embed audio/score/*.mp3
var Scores embed.FS

// Music, ElevenLabs music (48 kHz; resampled when loaded).
var (
	// MenuMP3 is the calm title-screen loop.
	//
	//go:embed audio/music/menu.mp3
	MenuMP3 []byte
	// GameplayMP3 starts on "GO!" and is timed to a default 30 s game:
	// quiet for the first third, building, a peak and final hit just
	// before 30 s (layout in internal/audio/music.go).
	//
	//go:embed audio/music/gameplay.mp3
	GameplayMP3 []byte
)
