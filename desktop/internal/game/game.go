// Package game is the Ebiten glue: input, the link to the controller, and
// screen flow. Game rules live on the Arduino; this package presents them.
package game

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/audio"
	"fosmfrenzy/internal/cvar"
	"fosmfrenzy/internal/hostinfo"
	"fosmfrenzy/internal/journal"
	"fosmfrenzy/internal/link"
	"fosmfrenzy/internal/mock"
	"fosmfrenzy/internal/pedal"
	"fosmfrenzy/internal/session"
	"fosmfrenzy/internal/stats"
)

// Logical screen size; Ebiten scales it to the window.
const (
	ScreenW = 1280
	ScreenH = 720
)

// offlineAfter is how long without a status before we call it offline.
const offlineAfter = 1500 * time.Millisecond

// Game implements ebiten.Game.
type Game struct {
	settings cvar.Settings
	link     controller // what the game talks to: real, mock, or nil offline
	real     *link.Link // the serial link; nil when running offline (-port none)
	mock     *mock.Controller
	// realConn is the serial link's connection state, kept up to date
	// while mock mode hides it.
	realConn linkState
	log      *journal.Journal
	cancel   context.CancelFunc
	sess     *session.Session

	connected bool
	lastOK    time.Time
	lastErr   error
	hello     arduino.Hello
	port      string
	hoverBtn  bool
	fonts     *fonts
	fxCache   map[fxKey]*ebiten.Image // outlinedFx labels
	scene     *scene
	sfx       *audio.SFX   // nil if audio failed to initialise
	voice     *audio.Queue // announcements played back to back
	music     *audio.Music // nil until loaded, or if music is off or failed
	musicCh   chan musicLoaded

	test      *testScreen // non-nil while the F1 test screen is open
	testOffAt time.Time   // rate limit for clearing a leftover test mode
	phase     session.Phase
	spoken    int       // start countdown stage last announced (0 = none)
	endSpoken int       // end-of-game 3, 2, 1 last announced (0 = none)
	goAt      time.Time // when play began ("GO!")
	doneAt    time.Time // when the last game finished ("All done!")

	opt Options

	// stopRequested is set when ESC ends the current game early, so it
	// is logged as stopped and left out of today's stats.
	stopRequested bool
	quitSig       chan os.Signal
	closeRefused  time.Time // last refused window-close, for log rate limiting

	// The USB foot switch staff press to start a game.
	pedal   *pedal.Pedal
	pedalAt time.Time // last press, for the test screen

	// Today's totals for the footer marquee, kept in stats.json across
	// restarts.
	today     stats.Day
	statsPath string

	// Display placement (display.go) and the app heartbeat in the log.
	displayAt  time.Time
	monitor    *ebiten.MonitorType
	fullscreen bool
	aliveAt    time.Time

	// Soak mode: back-to-back automatic games until soakUntil.
	soakUntil  time.Time
	soakNextAt time.Time
	soakLogAt  time.Time

	// Debug capture: write the screen to shotPath once shotAt passes.
	shotPath string
	shotAt   time.Time
	shotDone bool
}

// controller is what the game uses of the button box link; *link.Link
// and the mock mode's *mock.Controller both provide it.
type controller interface {
	Drain() []link.Msg
	Start(d time.Duration, maxLit int)
	Stop()
	Send(cmd string)
}

// linkState is the footer's view of a link.
type linkState struct {
	connected bool
	lastOK    time.Time
	lastErr   error
	hello     arduino.Hello
	port      string
}

// Options are developer switches set from the command line.
type Options struct {
	AutoStart bool          // start a game immediately
	ShotPath  string        // save a PNG of the screen, then quit
	ShotAfter time.Duration // delay before the screenshot
	Mood      *float64      // force the snowman's mood (-1..1) for previews
	Santa     bool          // send Santa over straight away
	Offline   bool          // don't open the serial port at all
	Soak      time.Duration // play automatic games for this long, then quit
	TestMode  bool          // open the F1 test screen at start
	Mock      bool          // start in mock mode (pretend button box)
}

// New connects to the controller described by settings.
func New(s cvar.Settings, opt Options, jl *journal.Journal) (*Game, error) {
	f, err := loadFonts()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())

	quitSig := make(chan os.Signal, 1)
	signal.Notify(quitSig, os.Interrupt, syscall.SIGTERM)

	sfx, err := audio.New(float64(s.SFXVolume) / 100)
	if err != nil {
		log.Printf("sound disabled: %v", err)
		jl.Error("sound_disabled", err, nil)
	}

	g := &Game{
		settings:  s,
		log:       jl,
		cancel:    cancel,
		sess:      session.New(time.Duration(s.GameSeconds) * time.Second),
		fonts:     f,
		scene:     newScene(),
		sfx:       sfx,
		voice:     audio.NewQueue(sfx, voiceGap),
		musicCh:   make(chan musicLoaded, 1),
		quitSig:   quitSig,
		opt:       opt,
		port:      s.SerialPort,
		shotPath:  opt.ShotPath,
		shotAt:    time.Now().Add(opt.ShotAfter),
		statsPath: stats.Path(),
	}
	if d, err := stats.Load(g.statsPath); err != nil {
		log.Printf("today's stats: %v (starting afresh)", err)
		jl.Error("stats_load", err, nil)
	} else {
		g.today = d
	}
	g.sess.Status.Buttons = make([]arduino.Button, arduino.ButtonCount)
	// Decoding the music takes a few seconds; the menu track fades in
	// once it is ready.
	go func() {
		t0 := time.Now()
		m, err := audio.NewMusic(sfx, float64(s.MusicVolume)/100, time.Duration(s.GameSeconds)*time.Second)
		if err == nil {
			jl.Event("music_ready", map[string]any{"enabled": m != nil, "decode_ms": time.Since(t0).Milliseconds()})
		}
		g.musicCh <- musicLoaded{m, err}
	}()
	go watchScreenSleep(ctx, jl)
	if s.FootSwitch != "off" && opt.ShotPath == "" {
		g.pedal = pedal.New(s.FootSwitch, jl)
		go g.pedal.Run(ctx)
	}
	if !opt.Offline {
		g.real = link.New(link.Config{Port: s.SerialPort, Log: jl})
		g.link = g.real
		go g.real.Run(ctx)
	}
	// Before RunGame, so the window opens on the right monitor.
	g.placeWindow(time.Now())
	if opt.Santa {
		g.scene.santa.summon(0)
	}
	if opt.Soak > 0 {
		g.soakUntil = time.Now().Add(opt.Soak)
		g.soakNextAt = time.Now().Add(3 * time.Second)
		jl.Event("soak_start", map[string]any{"duration": opt.Soak.String()})
	}
	if opt.Mock {
		g.toggleMock()
	}
	if opt.AutoStart {
		g.startGame()
	}
	if opt.TestMode {
		g.openTest()
	}
	return g, nil
}

// Close stops background I/O.
func (g *Game) Close() { g.cancel() }

func (g *Game) online(now time.Time) bool {
	return g.connected && !g.lastOK.IsZero() && now.Sub(g.lastOK) < offlineAfter
}

// countdownFor is the "On your marks… Get set!" shown after the player
// presses START, countdownStage per phrase; "GO!" comes with the first
// light.
const (
	countdownFor   = 3 * time.Second
	countdownStage = 1500 * time.Millisecond
)

// countdownStageAt is the start countdown stage: 2 "On your marks…", 1
// "Get set!", 0 when not counting.
func countdownStageAt(left time.Duration) int {
	return int((left + countdownStage - 1) / countdownStage)
}

// endCountFrom is how many seconds of play are left before the end-of-game
// 3, 2, 1 starts.
const endCountFrom = 3

// endCount is the end-of-game count (3, 2, 1) during the last seconds of
// play, or 0. Very short games skip it.
func (g *Game) endCount(now time.Time) int {
	if g.sess.Phase != session.Playing || g.sess.Duration < 2*endCountFrom*time.Second {
		return 0
	}
	rem := g.sess.Remaining(now)
	if rem <= 0 || rem > endCountFrom*time.Second {
		return 0
	}
	return int((rem + time.Second - 1) / time.Second)
}

// beginCountdown starts the on-screen countdown; Update sends start when it
// ends. source is the key or click that asked for it, for the log.
func (g *Game) beginCountdown(now time.Time, source string) {
	if g.link == nil || !g.sess.BeginCountdown(now, countdownFor) {
		return
	}
	g.log.Event("countdown", g.tagMock(map[string]any{"seconds": countdownFor.Seconds(), "source": source}))
}

func (g *Game) startGame() {
	if g.link == nil || !g.sess.RequestStart() {
		return
	}
	g.stopRequested = false
	g.log.Event("start_requested", g.tagMock(map[string]any{"seconds": g.settings.GameSeconds, "max_lit": g.settings.MaxLit}))
	g.link.Start(time.Duration(g.settings.GameSeconds)*time.Second, g.settings.MaxLit)
}

// Update handles input and applies controller messages.
func (g *Game) Update() error {
	if g.shotDone {
		return g.quit("screenshot taken")
	}
	select {
	case sig := <-g.quitSig:
		return g.quit("signal " + sig.String())
	default:
	}
	now := time.Now()
	if ebiten.IsWindowBeingClosed() {
		// Only ESC on the F1 test screen quits; a stray close (or a
		// window manager kill key) must not end the event.
		if g.test != nil {
			return g.quit("window closed on the test screen")
		}
		if now.Sub(g.closeRefused) > 5*time.Second {
			g.closeRefused = now
			g.log.Event("quit_refused", map[string]any{"how": "window close", "phase": phaseName(g.sess.Phase)})
		}
	}
	g.scene.update()
	g.placeWindow(now)
	g.heartbeat(now)

	if g.mock != nil && g.real != nil {
		for _, m := range g.real.Drain() {
			g.shadowReal(m)
		}
	}
	if g.link != nil {
		for _, m := range g.link.Drain() {
			g.apply(m)
		}
	}
	g.logPhase()
	g.voice.Update(now)
	g.updateMusic(now)

	if g.opt.Mood != nil {
		g.scene.setMood(*g.opt.Mood)
	} else {
		g.scene.setMood(g.sess.Mood())
	}

	if !g.soakUntil.IsZero() {
		if done := g.updateSoak(now); done {
			return g.quit("soak finished")
		}
	}

	g.readPedal(now)

	if g.test != nil {
		return g.test.update(g)
	}

	if g.sess.Phase == session.Countdown {
		g.announceCountdown(now)
		if g.sess.CountdownLeft(now) == 0 {
			g.startGame()
		}
	}
	g.announceEnd(now)

	if inpututil.IsKeyJustPressed(ebiten.KeyF1) && g.sess.CanStart() {
		g.openTest()
		return nil
	}

	mx, my := ebiten.CursorPosition()
	g.hoverBtn = g.sess.CanStart() && startButtonRect().contains(mx, my)

	switch {
	case inpututil.IsKeyJustPressed(ebiten.KeySpace):
		g.beginCountdown(now, "space")
	case inpututil.IsKeyJustPressed(ebiten.KeyEnter), inpututil.IsKeyJustPressed(ebiten.KeyKPEnter):
		g.beginCountdown(now, "enter")
	case g.hoverBtn && inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonLeft):
		g.beginCountdown(now, "click")
	case inpututil.IsKeyJustPressed(ebiten.KeyF8) && !g.pedal.Connected():
		// The foot switch types F8. Read directly it is handled in
		// readPedal; this is the fallback when it can't be (no access
		// to /dev/input), and only works while the window has focus.
		g.footSwitch(now, "f8 key")
	}

	// ESC ends a game or cancels the countdown, but never quits: that is
	// only ESC on the F1 test screen.
	if inpututil.IsKeyJustPressed(ebiten.KeyEscape) {
		action := "ignored"
		switch g.sess.Phase {
		case session.Playing:
			action, g.stopRequested = "end_game", true
			g.link.Stop()
		case session.Countdown:
			action = "cancel_countdown"
			g.sess.CancelCountdown()
		}
		g.log.Event("key", g.tagMock(map[string]any{"key": "esc", "action": action, "phase": phaseName(g.sess.Phase)}))
	}
	return nil
}

// pedalSettle: presses this soon after a game ends are ignored, so a
// switch stomped on as time ran out doesn't skip the "All done!" and score.
const pedalSettle = 2 * time.Second

// readPedal handles foot switch presses read from its input device.
func (g *Game) readPedal(now time.Time) {
	for {
		select {
		case pr := <-g.pedal.Presses():
			g.footSwitch(now, pedal.KeyName(pr.Code))
		default:
			return
		}
	}
}

// footSwitch starts a game, like START; at any other time it does nothing,
// so a press mid-game can't end it.
func (g *Game) footSwitch(now time.Time, key string) {
	g.pedalAt = now
	phase := phaseName(g.sess.Phase) // before the press changes it
	action := "ignored"
	switch {
	case g.test != nil:
		action = "test_screen"
	case g.sess.Phase == session.Results && !g.doneAt.IsZero() && now.Sub(g.doneAt) < pedalSettle:
		action = "ignored_just_finished"
	case g.sess.CanStart():
		action = "start"
		g.beginCountdown(now, "foot switch")
	}
	g.log.Event("key", g.tagMock(map[string]any{"key": "foot_switch", "sent": key, "action": action, "phase": phase}))
}

// quit logs why the app is closing and stops the game loop. It leaves the
// box out of test mode if the test screen was open.
func (g *Game) quit(reason string) error {
	g.log.Event("quit", map[string]any{"reason": reason, "phase": phaseName(g.sess.Phase),
		"test_screen": g.test != nil, "mock": g.mock != nil})
	if g.test != nil && g.link != nil {
		g.link.Send("test off")
	}
	return ebiten.Termination
}

func (g *Game) apply(m link.Msg) {
	switch m.Kind {
	case link.KindConnected:
		g.connected, g.lastErr = true, nil
		g.hello, g.port = m.Hello, m.Port
	case link.KindDisconnected:
		g.connected, g.lastErr = false, m.Err
	case link.KindRebooted:
		log.Printf("controller restarted (boot id %d → new)", m.Hello.Boot)
		g.sess.ControllerRestarted()
		if m.Hello.Boot != 0 {
			g.hello = m.Hello
		}
	case link.KindStatus:
		g.lastOK = m.At
		g.sess.ApplyStatus(m.At, m.Status)
		if g.test != nil {
			g.test.status = m.Status
		} else if m.Status.State == arduino.StateTest && m.At.After(g.testOffAt) {
			// Left in test mode (by fosmctl, or a crash in the test
			// screen): the lights would stay on and games can't start.
			g.testOffAt = m.At.Add(2 * time.Second)
			g.log.Event("leftover_test_mode", nil)
			g.link.Send("test off")
		}
	case link.KindEvents:
		for _, e := range g.sess.ApplyEvents(m.Events) {
			switch e.Type {
			case arduino.EventHit:
				g.sfx.Hit()
			case arduino.EventMiss:
				g.sfx.Miss()
			}
		}
	case link.KindStarted:
		g.lastOK = m.At
		g.sess.Started(m.At, m.Status)
	case link.KindStartFailed:
		log.Printf("start game: %v", m.Err)
		g.lastErr = m.Err
		g.sess.StartFailed(m.Err)
	case link.KindAck:
		if g.test != nil {
			g.test.ack(m)
		}
	case link.KindInput:
		if g.test != nil {
			g.test.input(m.Input)
		}
	case link.KindDiag:
		if g.test != nil {
			g.test.diag = m.Diag
		}
	}
}

// logPhase journals each screen change, with the result at game end.
func (g *Game) logPhase() {
	if g.sess.Phase == g.phase {
		return
	}
	prev := g.phase
	g.phase = g.sess.Phase
	g.announcePhase(prev, g.phase)
	data := g.tagMock(map[string]any{"phase": phaseName(g.phase), "game": g.sess.Status.Game})
	if g.sess.Err != "" {
		data["err"] = g.sess.Err
	}
	if g.phase == session.Results {
		sum := g.sess.Summary()
		data["score"], data["misses"], data["expired"] = sum.Score, sum.Misses, sum.Expired
		data["events"], data["lost_events"] = len(g.sess.Events), g.sess.LostEvents
		data["avg_reaction_ms"] = sum.AvgReaction.Milliseconds()
		st := g.sess.Status
		complete := !g.stopRequested && st.DurationMs > 0 && st.ElapsedMs >= st.DurationMs
		endedBy := "time"
		switch {
		case g.stopRequested:
			endedBy = "esc"
		case !complete:
			endedBy = "controller" // stopped by something else, e.g. fosmctl
		}
		data["complete"], data["ended_by"] = complete, endedBy
		data["elapsed_ms"], data["duration_ms"], data["max_lit"] = st.ElapsedMs, st.DurationMs, g.settings.MaxLit
		if complete {
			g.recordGame(sum)
		}
	}
	g.log.Event("session", data)
}

// countdownClips are spoken as each start countdown stage appears.
var countdownClips = map[int]audio.Clip{2: audio.OnYourMarks, 1: audio.GetSet}

// announceCountdown speaks each countdown phrase once, as draw.go shows it.
func (g *Game) announceCountdown(now time.Time) {
	n := countdownStageAt(g.sess.CountdownLeft(now))
	if n == g.spoken {
		return
	}
	g.spoken = n
	if c, ok := countdownClips[n]; ok {
		g.sfx.Play(c)
	}
}

// endClips count down the last seconds of a game.
var endClips = map[int]audio.Clip{3: audio.Three, 2: audio.Two, 1: audio.One}

// announceEnd says 3, 2, 1 over the last seconds of play, each once and
// only downwards (a clock resync can't repeat a number).
func (g *Game) announceEnd(now time.Time) {
	n := g.endCount(now)
	if n == 0 || (g.endSpoken != 0 && n >= g.endSpoken) {
		return
	}
	g.endSpoken = n
	g.sfx.Play(endClips[n])
}

// voiceGap is the pause between announcement clips.
const voiceGap = 150 * time.Millisecond

// announcePhase says "GO!" when play begins and, when a game ends with
// results (not when it is abandoned), "All done! Your score was: N".
// Leaving the results screen (a new countdown) cuts the score short.
func (g *Game) announcePhase(prev, cur session.Phase) {
	now := time.Now()
	if cur != session.Results {
		g.voice.Clear()
	}
	switch {
	case cur == session.Playing:
		g.goAt = now
		g.sfx.Play(audio.Go)
	case prev == session.Playing && cur == session.Results:
		g.doneAt = now
		g.voice.Say(now, append([]audio.Clip{audio.AllDone}, audio.ScoreClips(g.sess.Summary().Score)...)...)
	}
	if cur != session.Countdown {
		g.spoken = 0
	}
	g.endSpoken = 0
}

// recordGame adds a game that ran its full time to today's totals and
// saves them. Soak and mock games are left out: they are tests, not
// players.
func (g *Game) recordGame(sum session.Summary) {
	if !g.soakUntil.IsZero() || g.mock != nil {
		return
	}
	g.today = g.today.Add(time.Now(), sum.Score, sum.BestReaction)
	g.log.Event("stats_today", g.today)
	if err := stats.Save(g.statsPath, g.today); err != nil {
		log.Printf("save today's stats: %v", err)
		g.log.Error("stats_save", err, nil)
	}
}

// musicLoaded carries NewMusic's result from its goroutine.
type musicLoaded struct {
	m   *audio.Music
	err error
}

// Music fades. The menu track fades out across the start countdown, the
// gameplay track (timed from "GO!") comes in with the first light, and
// after a game the menu returns once "All done!" and the score are said.
const (
	menuFadeIn     = 2 * time.Second
	gameFadeIn     = 150 * time.Millisecond
	gameFadeOut    = 2500 * time.Millisecond
	menuAfterGame  = 4 * time.Second
	menuReturnFade = 3 * time.Second
)

// updateMusic picks the track for the current screen and moves the fades.
func (g *Game) updateMusic(now time.Time) {
	select {
	case r := <-g.musicCh:
		if r.err != nil {
			log.Printf("music disabled: %v", r.err)
			g.log.Error("music_disabled", r.err, nil)
		}
		g.music = r.m
	default:
	}
	switch g.sess.Phase {
	case session.Title:
		g.music.Play(audio.MenuTrack, menuFadeIn, time.Second)
	case session.Countdown, session.Starting:
		g.music.Play(audio.NoTrack, 0, countdownFor)
	case session.Playing:
		g.music.Play(audio.GameTrack, gameFadeIn, time.Second)
	case session.Results:
		if now.Sub(g.doneAt) < menuAfterGame {
			g.music.Play(audio.NoTrack, 0, gameFadeOut)
		} else {
			g.music.Play(audio.MenuTrack, menuReturnFade, time.Second)
		}
	}
	g.music.Update(now)
}

func phaseName(p session.Phase) string {
	switch p {
	case session.Title:
		return "title"
	case session.Countdown:
		return "countdown"
	case session.Starting:
		return "starting"
	case session.Playing:
		return "playing"
	default:
		return "results"
	}
}

// updateSoak plays games back to back and logs resource use; it reports
// true when the soak is over.
func (g *Game) updateSoak(now time.Time) bool {
	if now.After(g.soakLogAt) {
		g.soakLogAt = now.Add(5 * time.Minute)
		g.log.Event("soak", map[string]any{"rss_kb": rssKB(), "goroutines": runtime.NumGoroutine(),
			"online": g.online(now), "game": g.sess.Status.Game})
	}
	if now.After(g.soakUntil) && g.sess.CanStart() {
		g.log.Event("soak_end", map[string]any{"rss_kb": rssKB()})
		return true
	}
	if g.sess.CanStart() {
		if g.soakNextAt.IsZero() {
			g.soakNextAt = now.Add(3 * time.Second)
		}
		if now.After(g.soakNextAt) && g.online(now) {
			g.soakNextAt = time.Time{}
			g.startGame()
		}
	}
	return false
}

// heartbeat logs that the game loop is alive, once a second. "fosmctl
// check" follows the log and shows the app as frozen if these stop.
func (g *Game) heartbeat(now time.Time) {
	if now.Before(g.aliveAt) {
		return
	}
	g.aliveAt = now.Add(time.Second)
	g.log.Event("app_alive", map[string]any{
		"phase": phaseName(g.sess.Phase), "game": g.sess.Status.Game, "score": g.sess.Status.Score,
		"online": g.online(now), "test_screen": g.test != nil, "mock": g.mock != nil,
		"tps": int(ebiten.ActualTPS()), "fps": int(ebiten.ActualFPS()), "fullscreen": g.fullscreen,
	})
}

// rssKB is this process's resident memory, from /proc (Linux only).
func rssKB() int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				n, _ := strconv.ParseInt(f[0], 10, 64)
				return n
			}
		}
	}
	return 0
}

// Layout fixes the logical resolution; Ebiten letterboxes to the window.
func (g *Game) Layout(_, _ int) (int, int) { return ScreenW, ScreenH }

// statusText is the footer's link summary: short and friendly on the game
// screens, the port and board details on the F1 test screen.
func (g *Game) statusText(now time.Time) string {
	if g.mock != nil {
		return "MOCK MODE: pretend button box (F1 then F2 to turn off)"
	}
	if g.link == nil {
		return "offline mode"
	}
	if g.test == nil {
		if !g.online(now) {
			return "Reconnecting to the button box…"
		}
		if st := g.pedal.State(); st.Ever && !st.Connected {
			return "Foot switch unplugged: plug it back in (SPACE also starts a game)"
		}
		return "Everything Working!"
	}
	parts := []string{g.port}
	if g.online(now) {
		parts = append(parts, "online")
		if g.hello.Board != "" {
			parts = append(parts, fmt.Sprintf("%s · boot %d", g.hello.Board, g.hello.Boot))
		}
	} else {
		parts = append(parts, "reconnecting…")
		if g.lastErr != nil {
			parts = append(parts, shorten(g.lastErr.Error(), 60))
		}
	}
	return strings.Join(parts, "  ·  ")
}

// toggleMock switches between the real button box (or none, offline) and
// a pretend one that plays by itself, for trying sounds and screens
// without pressing buttons. It is only offered on the F1 test screen, so
// never mid-game, and it is never saved: a restart is always real.
func (g *Game) toggleMock() {
	cur := linkState{g.connected, g.lastOK, g.lastErr, g.hello, g.port}
	if g.mock == nil {
		if g.test != nil {
			g.send("test off") // leave the real box out of test mode
		}
		g.realConn = cur
		g.mock = mock.New()
		g.link = g.mock
		g.connected, g.lastOK, g.lastErr = false, time.Time{}, nil
	} else {
		g.mock = nil
		g.link = nil
		if g.real != nil {
			g.link = g.real
		}
		r := g.realConn
		g.connected, g.lastOK, g.lastErr, g.hello, g.port = r.connected, r.lastOK, r.lastErr, r.hello, r.port
	}
	g.log.Event("mock_mode", g.mock != nil)
	if g.test != nil {
		g.test.status = arduino.Status{Buttons: make([]arduino.Button, arduino.ButtonCount)}
		g.test.note(map[bool]string{true: "mock mode on", false: "mock mode off"}[g.mock != nil])
		g.send("test inputs")
	}
}

// screenSleepEvery is how often the app re-checks screen blanking.
const screenSleepEvery = 5 * time.Minute

// watchScreenSleep logs what could blank, lock or sleep the screen at
// start and whenever that changes, so a log shows why the game went dark.
func watchScreenSleep(ctx context.Context, jl *journal.Journal) {
	var last string
	for {
		s := hostinfo.ScreenSleepState()
		b, _ := json.Marshal(s)
		if string(b) != last {
			last = string(b)
			jl.Event("screen_sleep", map[string]any{"ok": s.OK(), "issues": s.Issues, "unchecked": s.Unchecked})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(screenSleepEvery):
		}
	}
}

// tagMock marks a game's log record "mock": true in mock mode, so
// fosmnotify and fosmctl leave pretend games out of real play.
func (g *Game) tagMock(data map[string]any) map[string]any {
	if g.mock != nil {
		data["mock"] = true
	}
	return data
}

// shadowReal tracks the serial link while mock mode hides it, so turning
// mock mode off shows the right connection state at once.
func (g *Game) shadowReal(m link.Msg) {
	r := &g.realConn
	switch m.Kind {
	case link.KindConnected:
		r.connected, r.lastErr, r.hello, r.port = true, nil, m.Hello, m.Port
	case link.KindDisconnected:
		r.connected, r.lastErr = false, m.Err
	case link.KindRebooted:
		if m.Hello.Boot != 0 {
			r.hello = m.Hello
		}
	case link.KindStatus, link.KindStarted:
		r.lastOK = m.At
	}
}
