package notify

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/hostinfo"
	"fosmfrenzy/internal/journal"
)

// Alert timings: how long a fault must last before anyone is told, so
// that brief blips (a reconnect, a restart of the app) don't page anyone.
const (
	appDownAfter      = 20 * time.Second
	appFrozenAfter    = 15 * time.Second
	boxDownAfter      = 15 * time.Second
	testScreenAfter   = 60 * time.Second
	mockModeAfter     = 60 * time.Second
	displayAfter      = 30 * time.Second
	stuckButtonAfter  = 30 * time.Second
	batteryAfter      = time.Minute
	lowDiskBytes      = 500 << 20
	badBurst          = 5 // damaged lines within badWindow
	badWindow         = time.Minute
	eventCooldown     = 10 * time.Minute // per instant event type
	deadButtonGames   = 3                // games in a summary window before judging a button
	deadButtonTimeout = 3                // a button lit this often with no hit, while others score
)

// Host is a snapshot of the laptop taken by the caller.
type Host struct {
	AppPIDs   []int
	Power     hostinfo.Power
	FreeBytes int64 // on the log disk; -1 unknown
}

// State is what survives a restart of the notifier (saved as JSON).
type State struct {
	LastSummary time.Time            `json:"last_summary"`
	Counted     time.Time            `json:"counted"` // records up to here are already counted
	Alerts      map[string]time.Time `json:"alerts"`  // alerts sent and not yet resolved
	Day         string               `json:"day"`
	DayGames    int                  `json:"day_games"`
	DayBest     int                  `json:"day_best"`
	DayScoreSum int                  `json:"day_score_sum"`
}

type btnCount struct{ hits, misses, timeouts int }

type window struct {
	games      int
	scores     []int
	lostEvents int
	buttons    [arduino.ButtonCount]btnCount
	reconnects int
	reboots    int
	startFails int
	badLines   int
}

// Monitor derives notifications from the app's log and host snapshots.
type Monitor struct {
	Prefix       string
	SummaryEvery time.Duration
	state        State
	started      time.Time

	// Live picture from the log.
	appStart   time.Time
	connected  bool
	downSince  time.Time
	lastErr    string
	aliveAt    time.Time
	alive      map[string]any
	display    map[string]any
	boxUptime  time.Duration
	boxBoot    uint32
	pressedAt  [arduino.ButtonCount]time.Time
	badTimes   []time.Time
	seenEvents map[string]bool
	cooldown   map[string]time.Time
	appGoneAt  time.Time
	sinceAt    map[string]time.Time

	win window
	out []Message
}

// NewMonitor resumes from a saved state (zero State for a fresh start).
func NewMonitor(prefix string, every time.Duration, st State, now time.Time) *Monitor {
	if st.Alerts == nil {
		st.Alerts = map[string]time.Time{}
	}
	if st.LastSummary.IsZero() {
		st.LastSummary = now
	}
	return &Monitor{
		Prefix: prefix, SummaryEvery: every, state: st, started: now,
		seenEvents: map[string]bool{}, cooldown: map[string]time.Time{},
	}
}

// State returns what should be saved.
func (m *Monitor) State() State { return m.state }

func (m *Monitor) emit(at time.Time, kind, title, body string) {
	m.out = append(m.out, Message{Created: at, Kind: kind, Title: m.Prefix + " " + title, Body: body})
}

// instant emits a one-off event notification, at most once per cooldown,
// and never for log records from before this notifier started (those were
// read as backlog to rebuild the picture).
func (m *Monitor) instant(at time.Time, key, title, body string) {
	if at.Before(m.started.Add(-5 * time.Second)) {
		return
	}
	if last, ok := m.cooldown[key]; ok && at.Sub(last) < eventCooldown {
		return
	}
	m.cooldown[key] = at
	m.emit(at, "event", title, body)
}

// Feed takes one record from the app's log.
func (m *Monitor) Feed(rec journal.Record) {
	ts, err := time.Parse(time.RFC3339Nano, rec.TS)
	if err != nil {
		return
	}
	count := ts.After(m.state.Counted) // not yet counted in a summary or the day totals
	if count {
		m.state.Counted = ts
	}
	data, _ := rec.Data.(map[string]any)
	switch rec.Ev {
	case "start":
		m.appStart, m.connected, m.aliveAt = ts, false, time.Time{}
		m.downSince = ts
	case "connect":
		m.connected, m.lastErr = true, ""
		m.downSince = time.Time{}
	case "disconnect":
		if m.connected && count {
			m.win.reconnects++
		}
		if m.connected || m.downSince.IsZero() {
			m.downSince = ts
		}
		m.connected, m.lastErr = false, rec.Err
	case "reboot":
		if count {
			m.win.reboots++
		}
		cause, _ := data["cause"].(string)
		if cause == "" {
			cause = "unknown"
		}
		m.instant(ts, "reboot", "⚠️ Button box restarted",
			fmt.Sprintf("The controller rebooted (reset cause: %s). The app reconnected by itself; a game in progress was lost.\nIf this repeats: check the USB cable and the 12 V supply.", cause))
	case "start_failed":
		if count {
			m.win.startFails++
		}
		m.instant(ts, "start_failed", "⚠️ A game failed to start", rec.Err+"\nIf it keeps happening: check the USB cable, or restart the app.")
	case "rx_bad":
		if count {
			m.win.badLines++
		}
		m.badTimes = append(m.badTimes, ts)
		cut := 0
		for cut < len(m.badTimes) && ts.Sub(m.badTimes[cut]) > badWindow {
			cut++
		}
		m.badTimes = m.badTimes[cut:]
		if len(m.badTimes) >= badBurst {
			m.instant(ts, "bad_lines", "⚠️ Damaged data from the button box",
				fmt.Sprintf("%d damaged lines in the last minute. Check the USB cable (reseat both ends, keep it away from the 12 V wiring).", len(m.badTimes)))
		}
	case "app_alive":
		m.aliveAt, m.alive = ts, data
	case "display":
		m.display = data
	case "session":
		if mock, _ := data["mock"].(bool); data["phase"] == "results" && count && !mock {
			score := intOf(data["score"])
			m.win.games++
			m.win.scores = append(m.win.scores, score)
			m.win.lostEvents += intOf(data["lost_events"])
			m.addDay(ts, score)
		}
	case "rx":
		m.feedLine(rec.Line, ts, count)
	}
}

func (m *Monitor) feedLine(line string, ts time.Time, count bool) {
	l, err := arduino.Parse(line)
	if err != nil {
		return
	}
	switch l.Kind {
	case arduino.KindStatus:
		st := l.Status
		m.boxUptime, m.boxBoot = time.Duration(st.UptimeMs)*time.Millisecond, st.Boot
		for i, b := range st.Buttons {
			if i >= arduino.ButtonCount {
				break
			}
			switch {
			case b.Pressed && m.pressedAt[i].IsZero():
				m.pressedAt[i] = ts
			case !b.Pressed:
				m.pressedAt[i] = time.Time{}
			}
		}
	case arduino.KindEvent:
		e := l.Event
		key := fmt.Sprintf("%d/%d", m.boxBoot, e.Seq)
		if m.seenEvents[key] || e.Button < 1 || e.Button > arduino.ButtonCount {
			return
		}
		m.seenEvents[key] = true
		if len(m.seenEvents) > 5000 {
			m.seenEvents = map[string]bool{key: true}
		}
		if !count {
			return
		}
		b := &m.win.buttons[e.Button-1]
		switch e.Type {
		case arduino.EventHit:
			b.hits++
		case arduino.EventMiss:
			b.misses++
		case arduino.EventTimeout:
			b.timeouts++
		}
	}
}

func (m *Monitor) addDay(ts time.Time, score int) {
	day := ts.Format("2006-01-02")
	if m.state.Day != day {
		m.state.Day, m.state.DayGames, m.state.DayBest, m.state.DayScoreSum = day, 0, 0, 0
	}
	m.state.DayGames++
	m.state.DayScoreSum += score
	m.state.DayBest = max(m.state.DayBest, score)
}

func intOf(v any) int {
	f, _ := v.(float64)
	return int(f)
}

// condition raises an alert when bad has held for after, and sends a
// "resolved" message when it clears.
func (m *Monitor) condition(now time.Time, key string, bad bool, since time.Time, after time.Duration, title, body, fixed string) {
	sentAt, sent := m.state.Alerts[key]
	switch {
	case bad && !sent && !since.IsZero() && now.Sub(since) >= after:
		m.state.Alerts[key] = now
		m.emit(now, "alert", title, body)
	case !bad && sent:
		delete(m.state.Alerts, key)
		m.emit(now, "resolved", "✅ "+fixed, fmt.Sprintf("Resolved after %v.", now.Sub(sentAt).Round(time.Second)))
	}
}

// Tick evaluates conditions and the summary schedule, returning new
// messages.
func (m *Monitor) Tick(now time.Time, h Host) []Message {
	appUp := len(h.AppPIDs) > 0
	if !appUp && m.appGoneAt.IsZero() {
		m.appGoneAt = now
	}
	if appUp {
		m.appGoneAt = time.Time{}
	}
	m.condition(now, "app_down", !appUp, m.appGoneAt, appDownAfter,
		"🔴 Game app is not running",
		"Start it on the laptop:\ncd ~/Arduino/fosmfrenzy/desktop && make run",
		"Game app is running again")
	m.condition(now, "app_multi", len(h.AppPIDs) > 1, now.Add(-time.Hour), 5*time.Second,
		"🔴 Two copies of the game app are running",
		fmt.Sprintf("Only one can use the button box. Close one of them (pids %v).", h.AppPIDs),
		"Only one game app is running now")

	frozen := appUp && !m.aliveAt.IsZero() && now.Sub(m.aliveAt) > appFrozenAfter
	m.condition(now, "app_frozen", frozen, m.aliveAt, appFrozenAfter,
		"🔴 Game app has frozen",
		fmt.Sprintf("No heartbeat for %v. Close the game window (or pkill fosmfrenzy) and start it again with make run.", now.Sub(m.aliveAt).Round(time.Second)),
		"Game app is responding again")

	boxDown := appUp && !m.connected && !frozen
	m.condition(now, "box_down", boxDown, m.downSince, boxDownAfter,
		"🔴 Button box not connected",
		"The app can't reach the controller"+errSuffix(m.lastErr)+".\nCheck the USB cable at both ends, and that the box has power (the lights chase when it's on but not connected).",
		"Button box connected again")

	testOpen := false
	if v, ok := m.alive["test_screen"].(bool); ok && v && appUp {
		testOpen = true
	}
	m.condition(now, "test_screen", testOpen, m.since("test_screen", testOpen, now), testScreenAfter,
		"⚠️ The F1 test screen is open",
		"Players can't start a game. Press F1 on the game screen to close it.",
		"Test screen closed")

	mockOn := false
	if v, ok := m.alive["mock"].(bool); ok && v && appUp {
		mockOn = true
	}
	m.condition(now, "mock_mode", mockOn, m.since("mock_mode", mockOn, now), mockModeAfter,
		"⚠️ Mock mode is on",
		"The game is playing against a pretend button box, so the real buttons do nothing. Press F1, then F2 to turn mock mode off (or restart the game).",
		"Mock mode is off")

	badDisplay := false
	if m.display != nil && appUp {
		ext, _ := m.display["external"].(bool)
		full, _ := m.display["fullscreen"].(bool)
		badDisplay = !ext || !full
	}
	m.condition(now, "display", badDisplay, m.since("display", badDisplay, now), displayAfter,
		"⚠️ Game is not fullscreen on the external monitor",
		"Check the monitor cable. The game moves to the external monitor within a few seconds of it appearing.",
		"Game is fullscreen on the external monitor")

	for i, at := range m.pressedAt {
		held := !at.IsZero() && m.connected
		m.condition(now, fmt.Sprintf("stuck_%d", i+1), held, at, stuckButtonAfter,
			fmt.Sprintf("⚠️ Button %d is stuck down", i+1),
			fmt.Sprintf("Button %d has read as pressed for over %v. Is something leaning on it, or is the switch jammed or shorted?", i+1, stuckButtonAfter),
			fmt.Sprintf("Button %d released", i+1))
	}

	onBattery := h.Power == hostinfo.OnBattery
	m.condition(now, "battery", onBattery, m.since("battery", onBattery, now), batteryAfter,
		"⚠️ Laptop is on battery", "Plug the laptop's charger in.", "Laptop is on mains power again")
	lowDisk := h.FreeBytes >= 0 && h.FreeBytes < lowDiskBytes
	m.condition(now, "disk", lowDisk, m.since("disk", lowDisk, now), 0,
		"⚠️ Laptop disk nearly full",
		fmt.Sprintf("Only %d MB free; the game's logs may stop being written.", h.FreeBytes>>20),
		"Disk space is OK again")

	if m.SummaryEvery > 0 && now.Sub(m.state.LastSummary) >= m.SummaryEvery {
		m.summary(now, h)
	}
	out := m.out
	m.out = nil
	return out
}

func errSuffix(e string) string {
	if e == "" {
		return ""
	}
	if len(e) > 120 {
		e = e[:120] + "…"
	}
	return " (" + e + ")"
}

// since tracks when a level condition became true.
func (m *Monitor) since(key string, bad bool, now time.Time) time.Time {
	if m.sinceAt == nil {
		m.sinceAt = map[string]time.Time{}
	}
	if !bad {
		delete(m.sinceAt, key)
		return time.Time{}
	}
	if _, ok := m.sinceAt[key]; !ok {
		m.sinceAt[key] = now
	}
	return m.sinceAt[key]
}

// Summary builds a summary message now (also used for -summary-now).
func (m *Monitor) summary(now time.Time, h Host) {
	from := m.state.LastSummary
	if from.IsZero() {
		from = m.started
	}
	m.state.LastSummary = now
	w := m.win
	m.win = window{}

	var b strings.Builder
	if w.games == 0 {
		b.WriteString("No games in this period.\n")
	} else {
		sum, best := 0, 0
		for _, s := range w.scores {
			sum += s
			best = max(best, s)
		}
		fmt.Fprintf(&b, "🎮 Games: %d · average score %.1f · best %d\n", w.games, float64(sum)/float64(w.games), best)
	}
	if m.state.DayGames > 0 {
		fmt.Fprintf(&b, "📅 Today: %d games · average %.1f · best %d\n", m.state.DayGames,
			float64(m.state.DayScoreSum)/float64(m.state.DayGames), m.state.DayBest)
	}
	hits, misses, timeouts := 0, 0, 0
	var per []string
	for i, c := range w.buttons {
		hits, misses, timeouts = hits+c.hits, misses+c.misses, timeouts+c.timeouts
		per = append(per, fmt.Sprintf("%d:%d", i+1, c.hits))
	}
	if hits+misses+timeouts > 0 {
		fmt.Fprintf(&b, "👆 Hits %d · misses %d · lights missed %d\n", hits, misses, timeouts)
		fmt.Fprintf(&b, "   Hits per button: %s\n", strings.Join(per, "  "))
	}

	// A button that keeps lighting up but never scores while the others
	// do is the classic sign of a broken switch or a loose wire.
	var warnings []string
	if w.games >= deadButtonGames {
		scoring := 0
		for _, c := range w.buttons {
			if c.hits > 0 {
				scoring++
			}
		}
		for i, c := range w.buttons {
			if c.hits == 0 && c.timeouts >= deadButtonTimeout && scoring >= 3 {
				warnings = append(warnings, fmt.Sprintf("Button %d lit %d times but never scored, while others did: check its switch and wiring.", i+1, c.timeouts))
			}
		}
	}
	if w.lostEvents > 0 {
		warnings = append(warnings, fmt.Sprintf("%d game events were lost (reaction stats incomplete).", w.lostEvents))
	}
	if w.reconnects+w.reboots+w.startFails+w.badLines > 0 {
		warnings = append(warnings, fmt.Sprintf("Link: %d reconnects · %d box restarts · %d failed starts · %d damaged lines.",
			w.reconnects, w.reboots, w.startFails, w.badLines))
	}

	// Current status in one line.
	var status []string
	switch {
	case len(h.AppPIDs) == 0:
		status = append(status, "🔴 app NOT running")
	case m.connected:
		status = append(status, "🟢 box connected")
	default:
		status = append(status, "🔴 box NOT connected")
	}
	if !m.appStart.IsZero() && len(h.AppPIDs) > 0 {
		status = append(status, "app up "+now.Sub(m.appStart).Round(time.Minute).String())
	}
	if m.boxUptime > 0 && m.connected && len(h.AppPIDs) > 0 {
		status = append(status, "box up "+m.boxUptime.Round(time.Minute).String())
	}
	if len(m.state.Alerts) > 0 {
		keys := make([]string, 0, len(m.state.Alerts))
		for k := range m.state.Alerts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		status = append(status, "open alerts: "+strings.Join(keys, ", "))
	}
	fmt.Fprintf(&b, "%s\n", strings.Join(status, " · "))
	for _, wl := range warnings {
		fmt.Fprintf(&b, "⚠️ %s\n", wl)
	}
	fmt.Fprintf(&b, "Next summary about %s", now.Add(m.SummaryEvery).Format("15:04"))

	title := fmt.Sprintf("📊 %s–%s", from.Format("15:04"), now.Format("15:04"))
	m.emit(now, "summary", title, b.String())
}

// SummaryNow forces a summary on the next Tick.
func (m *Monitor) SummaryNow() { m.state.LastSummary = time.Time{} }

// LoadState reads saved state (a missing file is a fresh start).
func LoadState(path string) State {
	var st State
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

// SaveState writes state atomically.
func SaveState(path string, st State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
