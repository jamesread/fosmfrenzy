package analyze

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/journal"
)

type logBuilder struct {
	t    time.Time
	recs []journal.Record
}

func (b *logBuilder) add(after time.Duration, ev, line string) {
	b.t = b.t.Add(after)
	b.recs = append(b.recs, journal.Record{TS: b.t.Format(time.RFC3339Nano), Ev: ev, Line: line, Prog: "app"})
}

func (b *logBuilder) rx(after time.Duration, body string) {
	b.add(after, "rx", strings.TrimRight(string(arduino.Command(body, 0)), "\n"))
}

func TestFindsWiringFaults(t *testing.T) {
	b := &logBuilder{t: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
	b.add(0, "start", "")
	b.add(0, "ready", "")
	b.rx(10*time.Millisecond, "H fosm 2 mega2560 6 100 power 1")
	b.rx(100*time.Millisecond, "S p 1 0 0 0 30000 0 30000 0 0 0 0 500 1000 100 0 0")
	// Button 2 hit, then a "miss" on it 40 ms later: bounce.
	b.rx(100*time.Millisecond, "E 1 h 2 1000 300")
	b.rx(40*time.Millisecond, "E 2 m 2 1040 40")
	// Button 4 pressed 3 ms after a light switched: with the 30 ms
	// debounce that press began before the switch, so not crosstalk.
	b.rx(100*time.Millisecond, "E 3 m 4 1200 3")
	b.rx(100*time.Millisecond, "E 3 m 4 1200 3") // replayed duplicate
	// Button 5 timed out and was pressed 4 ms later: the press began
	// while it was lit.
	b.rx(100*time.Millisecond, "E 4 t 5 1300 0")
	b.rx(4*time.Millisecond, "E 5 m 5 1304 4")
	// A 900 ms silence.
	b.rx(900*time.Millisecond, "S f 1 1 2 0 30000 30000 0 0 0 0 3 500 2000 100 0 0")
	// Button 6 input floating: edges, no presses.
	b.rx(100*time.Millisecond, "D 2100 2 0 0 0 0 57 1 0 0 0 0 0")
	// Controller reboots.
	b.rx(100*time.Millisecond, "H fosm 2 mega2560 6 200 wdt 8")
	b.add(10*time.Millisecond, "rx_bad", "junk")

	r := Analyze(b.recs)
	text := ""
	for _, f := range r.Findings {
		text += f.Severity + " " + f.Text + "\n"
	}
	for _, want := range []string{
		"button 2: 1 misses within",
		"1 presses began while the light was lit",
		"button 6: 57 raw input edges but no presses",
		"controller restarted",
		"reset cause wdt",
		"1 gaps over",
		"1 damaged lines",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing finding %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "crosstalk") {
		t.Errorf("crosstalk flagged for a single early miss:\n%s", text)
	}
	if b5 := r.Buttons[4]; b5.Misses != 1 || b5.LitAtPress != 1 || b5.MissSince[4] != 0 {
		t.Errorf("late press: %+v", b5)
	}
	if r.Buttons[3].Misses != 1 {
		t.Errorf("duplicate event counted: %+v", r.Buttons[3])
	}
	if r.Games != 1 {
		t.Errorf("games = %d", r.Games)
	}
}

// misses adds n misses on button at sinceMs after a light switched.
func (b *logBuilder) misses(seq *int, button, sinceMs, n int) {
	for range n {
		*seq++
		b.rx(50*time.Millisecond, fmt.Sprintf("E %d m %d %d %d", *seq, button, 1000+*seq, sinceMs))
	}
}

func TestCrosstalkNeedsASpikeAboveChance(t *testing.T) {
	b := &logBuilder{t: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	b.add(0, "start", "")
	b.rx(10*time.Millisecond, "S p 1 0 0 0 30000 0 30000 0 0 0 0 500 1000 100 0 0")
	seq := 0
	// Players: a few misses at every time since a switch, buttons 1 and 2.
	for ms := 0; ms < crosstalkSpan; ms += 3 {
		b.misses(&seq, 1, ms, 1)
		b.misses(&seq, 2, ms, 1)
	}
	// Button 2 also picks up a crosstalk spike just after the debounce.
	b.misses(&seq, 2, DebounceMs+1, 12)
	r := Analyze(b.recs)
	text := ""
	for _, f := range r.Findings {
		text += f.Severity + " " + f.Text + "\n"
	}
	if !strings.Contains(text, "button 2:") || !strings.Contains(text, "crosstalk?") {
		t.Errorf("spike on button 2 not flagged:\n%s", text)
	}
	if strings.Contains(text, "button 1:") {
		t.Errorf("even misses on button 1 flagged:\n%s", text)
	}
}

func TestLinkStartupWaitDropoutsAndChase(t *testing.T) {
	b := &logBuilder{t: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	// The app starts before the box is plugged in: retries, then ready.
	b.add(0, "start", "")
	for range 10 {
		b.addErr(time.Second, "disconnect", "no Arduino serial port found")
	}
	b.add(time.Second, "open", "")
	// The board was chasing because nothing talked to it: not a fallback.
	b.rx(10*time.Millisecond, "S w 0 0 0 0 30000 0 0 0 0 0 0 500 60000 100 0 0")
	b.add(10*time.Millisecond, "ready", "")
	b.rx(10*time.Millisecond, "S i 0 0 0 0 30000 0 0 0 0 0 0 500 60100 100 0 0")
	// A real dropout: lost, retried, back 6 s later.
	b.addErr(time.Minute, "disconnect", "port closed: EOF")
	for range 5 {
		b.addErr(time.Second, "disconnect", "no Arduino serial port found")
	}
	b.add(time.Second, "ready", "")
	r := Analyze(b.recs)
	if r.Dropouts != 1 || r.LongestOutage != 6*time.Second || r.StartupWait < 10*time.Second {
		t.Errorf("dropouts %d longest %v startup wait %v", r.Dropouts, r.LongestOutage, r.StartupWait)
	}
	if r.HostLostFallbacks != 0 {
		t.Errorf("chase seen on connecting counted as a fallback")
	}
}

func TestAppRecords(t *testing.T) {
	b := &logBuilder{t: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	b.addPID(1, 0, "start", nil)
	b.addPID(1, 0, "build", map[string]any{"sha256": "abc", "built": "2026-12-05T09:00:00Z"})
	b.addPID(1, 0, "screen_sleep", map[string]any{"ok": false, "issues": []any{map[string]any{"name": "DPMS", "detail": "off after 10m"}}})
	// Heartbeat: slow at start-up (ignored), then a slow spell in play.
	b.addPID(1, time.Second, "app_alive", map[string]any{"tps": 0.0, "phase": "title"})
	for range 10 {
		b.addPID(1, time.Second, "app_alive", map[string]any{"tps": 60.0, "phase": "title"})
	}
	for range 5 {
		b.addPID(1, time.Second, "app_alive", map[string]any{"tps": 4.0, "phase": "playing"})
	}
	b.addPID(1, time.Second, "app_alive", map[string]any{"tps": 60.0, "phase": "results"})
	b.addPID(1, 0, "session", map[string]any{"phase": "results", "score": 12.0, "complete": true, "ended_by": "time"})
	b.addPID(1, 0, "session", map[string]any{"phase": "results", "score": 2.0, "complete": false, "ended_by": "esc"})
	b.addPID(1, 0, "session", map[string]any{"phase": "results", "score": 40.0, "complete": true, "ended_by": "time", "mock": true})
	b.addPID(1, 0, "key", map[string]any{"key": "esc", "action": "ignored"})
	b.addPID(1, 0, "quit_refused", map[string]any{"how": "window close"})
	// Run 1 never logs stop (killed); run 2 quits properly; run 3 is live.
	b.addPID(2, time.Second, "start", nil)
	b.addPID(2, time.Second, "quit", map[string]any{"reason": "esc on the test screen"})
	b.addPID(2, 0, "stop", nil)
	b.addPID(3, time.Second, "start", nil)
	r := Analyze(b.recs)
	text := ""
	for _, f := range r.Findings {
		text += f.Severity + " " + f.Text + "\n"
	}
	for _, want := range []string{
		"FAIL game loop ran below 30 updates/s for 5s",
		"DURING PLAY",
		"stopped without logging it 1 times",
		"1 attempts to close the game window were refused",
		"DPMS: off after 10m",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Count(text, "game loop ran below") != 1 {
		t.Errorf("start-up heartbeat counted as a slow spell:\n%s", text)
	}
	if len(r.FullGames) != 1 || r.FullGames[0] != 12 || r.StoppedGames != 1 || r.MockGames != 1 {
		t.Errorf("games: full %v stopped %d mock %d", r.FullGames, r.StoppedGames, r.MockGames)
	}
	if r.Quits["esc on the test screen"] != 1 || r.EscActions["ignored"] != 1 || len(r.Builds) != 1 {
		t.Errorf("quits %v esc %v builds %v", r.Quits, r.EscActions, r.Builds)
	}
}

func (b *logBuilder) addErr(after time.Duration, ev, err string) {
	b.t = b.t.Add(after)
	b.recs = append(b.recs, journal.Record{TS: b.t.Format(time.RFC3339Nano), Ev: ev, Err: err, Prog: "app"})
}

func (b *logBuilder) addPID(pid int, after time.Duration, ev string, data any) {
	b.t = b.t.Add(after)
	b.recs = append(b.recs, journal.Record{TS: b.t.Format(time.RFC3339Nano), Ev: ev, Data: data, Prog: "app", PID: pid})
}
