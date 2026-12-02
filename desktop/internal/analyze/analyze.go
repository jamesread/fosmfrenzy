// Package analyze reads the JSONL journals written by the app and fosmctl
// and reports link, controller, game and wiring problems. It is meant for
// the prototype test plan (TESTPLAN.md) and for post-event forensics.
package analyze

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/journal"
)

// Thresholds for flagging suspicious behaviour.
const (
	HeartbeatGap     = 400 * time.Millisecond // firmware sends a line at least every 250 ms
	BounceWindow     = 250 * time.Millisecond // a miss this soon after a hit on the same button
	StuckPressed     = 5 * time.Second
	BounceEdgeFactor = 3 // more raw edges than this × presses (+ slack) is bouncy

	// DebounceMs is the firmware's DEBOUNCE_MS: a press registers only
	// after the switch has read closed this long. A miss's time since a
	// light switched is therefore at least DebounceMs for a press that
	// started at the switch, so electrical crosstalk (a light switching
	// pulls an input low) shows as a spike of misses just after
	// DebounceMs. Players' wrong presses land at any time, so each
	// button's spike window is compared with its neighbouring times.
	DebounceMs     = 30
	CrosstalkWidth = 8   // ms: the spike window, DebounceMs to DebounceMs+CrosstalkWidth
	crosstalkSpan  = 120 // ms of miss times kept per button for the comparison

	// ThrottledTPS: below this the app's game loop is being held back,
	// as when the screen blanks, sleeps or the window is hidden.
	ThrottledTPS = 30
)

// Main is "fosmctl analyze [-since 2h|2026-11-29T10:00] [files]": with no
// files, the live and rotated app and fosmctl logs.
func Main(w io.Writer, args []string) error {
	var since time.Time
	if len(args) >= 2 && args[0] == "-since" {
		if d, err := time.ParseDuration(args[1]); err == nil {
			since = time.Now().Add(-d)
		} else if t, err := time.ParseInLocation("2006-01-02T15:04", args[1], time.Local); err == nil {
			since = t
		} else {
			return fmt.Errorf("-since %q: want a duration (90m) or a local time (2026-11-29T10:00)", args[1])
		}
		args = args[2:]
	}
	files := args
	if len(files) == 0 {
		for _, prog := range []string{"app", "fosmctl"} {
			m, _ := filepath.Glob(filepath.Join(journal.Dir(), prog+"*.jsonl"))
			files = append(files, m...)
		}
		if len(files) == 0 {
			return fmt.Errorf("no logs in %s", journal.Dir())
		}
	}
	var recs []journal.Record
	for _, f := range files {
		r, err := Load(f)
		if err != nil {
			return err
		}
		for _, rec := range r {
			if !since.IsZero() {
				if ts, err := time.Parse(time.RFC3339Nano, rec.TS); err != nil || ts.Before(since) {
					continue
				}
			}
			recs = append(recs, rec)
		}
	}
	rep := Analyze(recs)
	rep.Files = files
	rep.Write(w)
	return nil
}

// Load reads one JSONL file, skipping lines that are not valid JSON.
func Load(path string) ([]journal.Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []journal.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var r journal.Record
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out, sc.Err()
}

// Finding is one flagged problem.
type Finding struct {
	Severity string // FAIL, WARN or INFO
	Text     string
}

// ButtonStats are per-button counts across all games and boots.
type ButtonStats struct {
	Hits, Misses, Timeouts int
	ReactionSum            int64
	// MissSince counts misses by ms since any light last switched (up to
	// crosstalkSpan), leaving out presses on a light that had just gone
	// out (players a moment too late). CrosstalkMisses and
	// CrosstalkExpected are the spike window's count and what chance
	// predicts from the neighbouring times.
	MissSince         [crosstalkSpan]int
	CrosstalkMisses   int
	CrosstalkExpected float64
	// LitAtPress counts misses whose press began while the button's own
	// light was still lit: it went out less than DebounceMs before the
	// press registered.
	LitAtPress     int
	BounceMisses   int // misses soon after a hit on the same button
	Edges, Presses int64
	StuckFor       time.Duration
	InputChanges   int // from input test mode
}

// Report is the analysis result.
type Report struct {
	Files               []string
	Records             int
	First, Last         time.Time
	Starts              map[string]int
	Opens, Readies      int
	Disconnects         int // disconnect records, including retries while down
	DisconnectReasons   map[string]int
	Dropouts            int           // connected, then lost the box
	Unrecovered         int           // dropouts still down when that program stopped
	LongestOutage       time.Duration // longest dropout
	StartupWait         time.Duration // longest wait for the box after a program started
	RX, RXBad, RXSync   int
	BadSamples          []string
	TX, TXErrors        int
	Boots               []bootInfo
	MaxLoopUs           int64
	FirmwareRxErrors    int
	FirmwareRejects     []string
	FirmwareTxDropped   int
	HeartbeatGaps       int
	WorstHeartbeat      time.Duration
	Games               int
	GameScores          []int
	Buttons             [arduino.ButtonCount]ButtonStats
	OtherPinChanges     map[int]int
	Replays, StartFails int
	StartRetries        int
	RSSFirstKB          int64
	RSSLastKB           int64
	RSSMaxKB            int64
	HostLostFallbacks   int // controller went back to its chase because the host went quiet

	// From the app's own records (newer builds).
	Builds        []string       // distinct builds, in order of first start
	Quits         map[string]int // quit reasons
	QuitRefused   int            // window-close attempts ignored
	UncleanExits  int            // app runs that ended without a stop record
	EscActions    map[string]int // what ESC did
	PedalActions  map[string]int // what foot switch presses did
	FullGames     []int          // scores of games that ran their full time
	StoppedGames  int            // ended early with ESC
	MockGames     int            // mock mode (not real play)
	ScreenSleep   []string       // the latest screen_sleep issues ("" = none)
	ScreenSleepAt time.Time      // when that was logged
	SawScreenSlp  bool           // any screen_sleep record at all
	Throttles     []throttle     // spells of a slowed game loop

	Findings []Finding
}

// throttle is a spell where the app's game loop ran slow.
type throttle struct {
	From, To time.Time
	Phases   map[string]bool
}

type bootInfo struct {
	Boot    uint32
	Cause   string
	Version string
	At      time.Time
}

// Analyze computes a report from records (any order; sorted by time here).
func Analyze(recs []journal.Record) *Report {
	// Sort on parsed times: RFC 3339 strings trim trailing zeros, so they
	// don't sort correctly as text.
	type timed struct {
		ts  time.Time
		rec journal.Record
	}
	ordered := make([]timed, 0, len(recs))
	for _, rec := range recs {
		if ts, err := time.Parse(time.RFC3339Nano, rec.TS); err == nil {
			ordered = append(ordered, timed{ts, rec})
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].ts.Before(ordered[j].ts) })
	r := &Report{
		Records:           len(recs),
		Starts:            map[string]int{},
		DisconnectReasons: map[string]int{},
		OtherPinChanges:   map[int]int{},
		Quits:             map[string]int{},
		EscActions:        map[string]int{},
		PedalActions:      map[string]int{},
	}
	// Each program (app, fosmctl) has its own connection.
	type linkState struct {
		connected, everReady bool
		since, downSince     time.Time
	}
	links := map[string]*linkState{}
	link := func(prog string) *linkState {
		if links[prog] == nil {
			links[prog] = &linkState{}
		}
		return links[prog]
	}
	endLink := func(l *linkState) {
		if !l.downSince.IsZero() {
			r.Dropouts++
			r.Unrecovered++
		}
	}
	var (
		lastRX       time.Time
		connected    bool
		curBoot      uint32
		appPIDs      []int
		appStopped   = map[int]bool{}
		seenBuild    = map[string]bool{}
		slow         *throttle
		appStartAt   time.Time
		lastRxErr    = -1
		lastTxDrop   = -1
		seenEvents   = map[string]bool{}
		lastHitAt    [arduino.ButtonCount]int64
		lastOutAt    [arduino.ButtonCount]int64 // when the button's light last timed out
		lastGame     uint32
		gameFinished = map[string]bool{}
		pressedSince [arduino.ButtonCount]time.Time
		diagPerBoot  = map[uint32]arduino.Diag{}
		pinState     = map[int]bool{} // input test mode: last reported level
		lastState    string
	)
	for i := range lastHitAt {
		lastHitAt[i], lastOutAt[i] = -1, -1
	}

	for _, o := range ordered {
		ts, rec := o.ts, o.rec
		if r.First.IsZero() {
			r.First = ts
		}
		r.Last = ts

		data, _ := rec.Data.(map[string]any)
		switch rec.Ev {
		case "start":
			r.Starts[rec.Prog]++
			connected = false
			lastRX = time.Time{}
			l := link(rec.Prog)
			endLink(l)
			*l = linkState{since: ts}
			lastState = "" // a chase seen on connecting happened while no program was talking
			if rec.Prog == "app" {
				appPIDs = append(appPIDs, rec.PID)
				appStartAt = ts
				if slow != nil { // a new run: its heartbeat starts afresh
					r.Throttles = append(r.Throttles, *slow)
					slow = nil
				}
			}
		case "stop", "quit":
			if rec.Prog == "app" {
				appStopped[rec.PID] = true
			}
			if rec.Ev == "quit" {
				reason, _ := data["reason"].(string)
				r.Quits[reason]++
			}
		case "quit_refused":
			r.QuitRefused++
		case "build":
			sha, _ := data["sha256"].(string)
			built, _ := data["built"].(string)
			if id := sha + " built " + built; sha != "" && !seenBuild[id] {
				seenBuild[id] = true
				r.Builds = append(r.Builds, id)
			}
		case "key":
			a, _ := data["action"].(string)
			switch data["key"] {
			case "esc":
				r.EscActions[a]++
			case "foot_switch":
				r.PedalActions[a]++
			}
		case "session":
			if data["phase"] != "results" {
				break
			}
			mock, _ := data["mock"].(bool)
			complete, hasComplete := data["complete"].(bool)
			switch {
			case mock:
				r.MockGames++
			case data["ended_by"] == "esc":
				r.StoppedGames++
			case hasComplete && complete:
				score, _ := data["score"].(float64)
				r.FullGames = append(r.FullGames, int(score))
			}
		case "screen_sleep":
			r.SawScreenSlp = true
			r.ScreenSleepAt = ts
			r.ScreenSleep = nil
			issues, _ := data["issues"].([]any)
			for _, is := range issues {
				m, _ := is.(map[string]any)
				name, _ := m["name"].(string)
				detail, _ := m["detail"].(string)
				r.ScreenSleep = append(r.ScreenSleep, name+": "+detail)
			}
		case "app_alive":
			if ts.Sub(appStartAt) < 5*time.Second {
				break // the measured rate starts near 0 in a new run
			}
			tps, ok := data["tps"].(float64)
			phase, _ := data["phase"].(string)
			if ok && tps < ThrottledTPS {
				if slow == nil {
					slow = &throttle{From: ts, Phases: map[string]bool{}}
				}
				slow.To = ts
				slow.Phases[phase] = true
			} else if ok && slow != nil {
				r.Throttles = append(r.Throttles, *slow)
				slow = nil
			}
		case "open":
			r.Opens++
			lastState = ""
		case "ready":
			r.Readies++
			connected = true
			lastState = "" // a chase seen on connecting happened while no program was talking
			l := link(rec.Prog)
			switch {
			case !l.everReady:
				if !l.since.IsZero() {
					r.StartupWait = max(r.StartupWait, ts.Sub(l.since))
				}
			case !l.downSince.IsZero():
				r.Dropouts++
				r.LongestOutage = max(r.LongestOutage, ts.Sub(l.downSince))
			}
			l.connected, l.everReady, l.downSince = true, true, time.Time{}
		case "disconnect":
			r.Disconnects++
			r.DisconnectReasons[shortReason(rec.Err)]++
			connected = false
			if l := link(rec.Prog); l.connected {
				l.connected, l.downSince = false, ts
			}
		case "close":
			connected = false
		case "replay":
			r.Replays++
		case "start_failed":
			r.StartFails++
		case "start_retry":
			r.StartRetries++
		case "soak":
			if m, ok := rec.Data.(map[string]any); ok {
				if v, ok := m["rss_kb"].(float64); ok {
					kb := int64(v)
					if r.RSSFirstKB == 0 {
						r.RSSFirstKB = kb
					}
					r.RSSLastKB = kb
					r.RSSMaxKB = max(r.RSSMaxKB, kb)
				}
			}
		case "tx":
			if strings.HasPrefix(rec.Line, "test inputs") {
				clear(pinState) // the firmware starts with a snapshot of every pin
			}
			r.TX++
			if rec.Err != "" {
				r.TXErrors++
			}
		case "rx_sync":
			r.RXSync++
		case "rx_bad":
			r.RXBad++
			if len(r.BadSamples) < 8 {
				r.BadSamples = append(r.BadSamples, fmt.Sprintf("%s  %q (%s)", ts.Format("15:04:05.000"), rec.Line, rec.Err))
			}
		case "rx":
			r.RX++
			if connected && !lastRX.IsZero() {
				if gap := ts.Sub(lastRX); gap > HeartbeatGap {
					r.HeartbeatGaps++
					r.WorstHeartbeat = max(r.WorstHeartbeat, gap)
				}
			}
			lastRX = ts
			l, err := arduino.Parse(rec.Line)
			if err != nil {
				continue
			}
			switch l.Kind {
			case arduino.KindHello:
				if l.Hello.Boot != curBoot {
					r.Boots = append(r.Boots, bootInfo{l.Hello.Boot, l.Hello.ResetCause, l.Hello.Version, ts})
					curBoot = l.Hello.Boot
					lastRxErr, lastTxDrop = -1, -1
				} else if n := len(r.Boots); n > 0 && r.Boots[n-1].Cause == "" {
					r.Boots[n-1].Cause = l.Hello.ResetCause
					r.Boots[n-1].Version = l.Hello.Version
				}
			case arduino.KindStatus:
				st := l.Status
				if st.Boot != curBoot {
					r.Boots = append(r.Boots, bootInfo{st.Boot, "", "", ts})
					curBoot = st.Boot
					lastRxErr, lastTxDrop = -1, -1
				}
				r.MaxLoopUs = max(r.MaxLoopUs, st.MaxLoopUs)
				if st.State == arduino.StateWaiting && lastState != arduino.StateWaiting && lastState != "" && st.UptimeMs > 15000 {
					r.HostLostFallbacks++
				}
				lastState = st.State
				if lastRxErr >= 0 && st.RxErrors > lastRxErr {
					r.FirmwareRxErrors += st.RxErrors - lastRxErr
				}
				lastRxErr = st.RxErrors
				if lastTxDrop >= 0 && st.TxDropped > lastTxDrop {
					r.FirmwareTxDropped += st.TxDropped - lastTxDrop
				}
				lastTxDrop = st.TxDropped
				key := fmt.Sprintf("%d/%d", st.Boot, st.Game)
				if st.State == arduino.StateFinished && st.Game > 0 && !gameFinished[key] {
					gameFinished[key] = true
					r.Games++
					r.GameScores = append(r.GameScores, st.Score)
				}
				if st.Game != lastGame {
					lastGame = st.Game
					for i := range lastHitAt {
						lastHitAt[i], lastOutAt[i] = -1, -1
					}
				}
				for i, b := range st.Buttons {
					switch {
					case b.Pressed && pressedSince[i].IsZero():
						pressedSince[i] = ts
					case !b.Pressed:
						pressedSince[i] = time.Time{}
					}
					if !pressedSince[i].IsZero() {
						r.Buttons[i].StuckFor = max(r.Buttons[i].StuckFor, ts.Sub(pressedSince[i]))
					}
				}
			case arduino.KindEvent:
				e := l.Event
				key := fmt.Sprintf("%d/%d", curBoot, e.Seq)
				if seenEvents[key] || e.Button < 1 || e.Button > arduino.ButtonCount {
					continue // replayed or duplicate
				}
				seenEvents[key] = true
				b := &r.Buttons[e.Button-1]
				switch e.Type {
				case arduino.EventHit:
					b.Hits++
					b.ReactionSum += e.ReactionMs
					lastHitAt[e.Button-1] = e.TimeMs
				case arduino.EventMiss:
					b.Misses++
					out := lastOutAt[e.Button-1]
					// The light switch this miss is timed from was its own
					// light going out: a player a moment too late.
					ownOut := out >= 0 && abs64(e.TimeMs-e.ReactionMs-out) <= 2
					if out >= 0 && e.TimeMs-out < DebounceMs {
						b.LitAtPress++
					}
					if !ownOut && e.ReactionMs >= 0 && e.ReactionMs < crosstalkSpan {
						b.MissSince[e.ReactionMs]++
					}
					if h := lastHitAt[e.Button-1]; h >= 0 && e.TimeMs-h < BounceWindow.Milliseconds() {
						b.BounceMisses++
					}
				case arduino.EventTimeout:
					b.Timeouts++
					lastOutAt[e.Button-1] = e.TimeMs
				}
			case arduino.KindAck:
				if !l.Ack.OK && len(r.FirmwareRejects) < 8 {
					r.FirmwareRejects = append(r.FirmwareRejects, ts.Format("15:04:05.000")+"  "+decodeReject(l.Ack.Err))
				}
			case arduino.KindDiag:
				diagPerBoot[curBoot] = l.Diag
			case arduino.KindInput:
				prev, known := pinState[l.Input.Pin]
				pinState[l.Input.Pin] = l.Input.Active
				if !known || prev == l.Input.Active {
					continue
				}
				if ix := arduino.ButtonForPin(l.Input.Pin) - 1; ix >= 0 {
					r.Buttons[ix].InputChanges++
				} else {
					r.OtherPinChanges[l.Input.Pin]++
				}
			}
		}
	}

	for _, l := range links {
		endLink(l)
	}
	if slow != nil {
		r.Throttles = append(r.Throttles, *slow)
	}
	// App runs that never logged stop or quit: crashed, killed or power
	// lost. The last run may still be going, so it is not judged.
	for i, pid := range appPIDs {
		if i < len(appPIDs)-1 && !appStopped[pid] {
			r.UncleanExits++
		}
	}
	for i := range r.Buttons {
		b := &r.Buttons[i]
		b.CrosstalkMisses, b.CrosstalkExpected = crosstalkSpike(b.MissSince[:])
	}

	for _, d := range diagPerBoot {
		for i := range arduino.ButtonCount {
			r.Buttons[i].Edges += d.Edges[i]
			r.Buttons[i].Presses += d.Presses[i]
		}
	}
	r.findings()
	return r
}

// crosstalkSpike counts misses in the spike window and estimates how many
// chance would put there from the rate in the times either side of it
// (0 to DebounceMs, and from a few ms after the window to crosstalkSpan).
func crosstalkSpike(since []int) (inWindow int, expected float64) {
	lo, hi := DebounceMs, DebounceMs+CrosstalkWidth
	gap := 4 // ms either side left out, for loop-time jitter
	var around, ms int
	for t, n := range since {
		switch {
		case t >= lo && t < hi:
			inWindow += n
		case t < lo-gap || t >= hi+gap:
			around += n
			ms++
		}
	}
	if ms > 0 {
		expected = float64(around) / float64(ms) * CrosstalkWidth
	}
	return inWindow, expected
}

// crosstalkSuspect: well above chance (three standard deviations, with a
// small floor for sparse logs).
func crosstalkSuspect(n int, expected float64) bool {
	return n >= 5 && float64(n) > expected+3*math.Sqrt(expected)+3
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func shortReason(err string) string {
	if err == "" {
		return "(none)"
	}
	if i := strings.Index(err, ": "); i > 0 && strings.HasPrefix(err, "open ") {
		return "open: " + err[strings.LastIndex(err, ": ")+2:]
	}
	if len(err) > 60 {
		return err[:60]
	}
	return err
}

// decodeReject turns "unknown command got=68656C6C6F" into readable text.
func decodeReject(s string) string {
	i := strings.Index(s, "got=")
	if i < 0 {
		return s
	}
	hex := s[i+4:]
	var b strings.Builder
	for j := 0; j+1 < len(hex); j += 2 {
		var v byte
		if _, err := fmt.Sscanf(hex[j:j+2], "%02X", &v); err != nil {
			break
		}
		if v >= 0x20 && v < 0x7f {
			b.WriteByte(v)
		} else {
			fmt.Fprintf(&b, `\x%02x`, v)
		}
	}
	return fmt.Sprintf("%s %q", strings.TrimSpace(s[:i]), b.String())
}

func (r *Report) add(sev, format string, args ...any) {
	r.Findings = append(r.Findings, Finding{sev, fmt.Sprintf(format, args...)})
}

func (r *Report) findings() {
	if n := len(r.Boots); n > 1 {
		for _, b := range r.Boots[1:] {
			cause := b.Cause
			if cause == "" {
				cause = "unknown"
			}
			sev := "WARN"
			if cause == "wdt" || cause == "brownout" {
				sev = "FAIL"
			}
			r.add(sev, "controller restarted at %s (boot id %d, reset cause %s)", b.At.Format("15:04:05"), b.Boot, cause)
		}
	}
	if r.Dropouts > 0 {
		text := fmt.Sprintf("%d dropouts after connecting (longest %v)", r.Dropouts, r.LongestOutage.Round(time.Millisecond))
		if r.Unrecovered > 0 {
			text += fmt.Sprintf(", %d not recovered before the program stopped", r.Unrecovered)
		}
		r.add("WARN", "%s", text)
	}
	if r.StartupWait > 3*time.Second {
		r.add("INFO", "waited up to %v for the button box after starting (not plugged in or powered yet)", r.StartupWait.Round(100*time.Millisecond))
	}
	if r.UncleanExits > 0 {
		r.add("FAIL", "the app stopped without logging it %d times (crash, kill -9 or power loss)", r.UncleanExits)
	}
	if r.QuitRefused > 0 {
		r.add("WARN", "%d attempts to close the game window were refused (only ESC on the F1 test screen quits)", r.QuitRefused)
	}
	for _, t := range r.Throttles {
		d := t.To.Sub(t.From) + time.Second
		if d < 3*time.Second {
			continue
		}
		sev, during := "WARN", "while idle"
		if t.Phases["playing"] || t.Phases["countdown"] {
			sev, during = "FAIL", "DURING PLAY"
		}
		r.add(sev, "game loop ran below %d updates/s for %v from %s %s (screen blanked, asleep or hidden?)",
			ThrottledTPS, d.Round(time.Second), t.From.Format("15:04:05"), during)
	}
	if len(r.ScreenSleep) > 0 {
		r.add("FAIL", "the screen will blank, lock or sleep when nobody touches the keyboard (as of %s): %s. Fix with fosmctl check.",
			r.ScreenSleepAt.Format("15:04"), strings.Join(r.ScreenSleep, "; "))
	}
	if r.RXBad > 0 {
		r.add("WARN", "%d damaged lines from the controller (after the first line of each connection)", r.RXBad)
	}
	if r.FirmwareRxErrors > 0 {
		r.add("WARN", "the controller rejected %d command lines (see rejects below)", r.FirmwareRxErrors)
	}
	if r.FirmwareTxDropped > 0 {
		r.add("WARN", "the controller dropped %d outgoing lines (host not reading fast enough)", r.FirmwareTxDropped)
	}
	if r.HeartbeatGaps > 0 {
		r.add("WARN", "%d gaps over %v between controller lines (worst %v)", r.HeartbeatGaps, HeartbeatGap, r.WorstHeartbeat.Round(time.Millisecond))
	}
	if r.HostLostFallbacks > 0 {
		r.add("WARN", "%d times the controller went back to its chase because no command arrived for 10 s (app frozen or not pinging?)", r.HostLostFallbacks)
	}
	if r.StartFails > 0 {
		r.add("FAIL", "%d game starts failed", r.StartFails)
	}
	if r.MaxLoopUs > 20000 {
		r.add("WARN", "firmware loop stalled for %d µs at worst", r.MaxLoopUs)
	}
	for i, b := range r.Buttons {
		n := i + 1
		if crosstalkSuspect(b.CrosstalkMisses, b.CrosstalkExpected) {
			r.add("FAIL", "button %d: %d misses %d-%d ms after a light switched, where chance predicts about %.1f: electrical crosstalk? Confirm with fosmctl crosstalk",
				n, b.CrosstalkMisses, DebounceMs, DebounceMs+CrosstalkWidth, b.CrosstalkExpected)
		}
		if b.BounceMisses > 0 {
			r.add("WARN", "button %d: %d misses within %v of a hit on it (switch bounce or double press)", n, b.BounceMisses, BounceWindow)
		}
		if b.Edges > 0 && b.Presses == 0 {
			r.add("FAIL", "button %d: %d raw input edges but no presses (floating or noisy input)", n, b.Edges)
		} else if b.Presses > 0 && b.Edges > BounceEdgeFactor*2*b.Presses+4 {
			r.add("WARN", "button %d: %d raw edges for %d presses (bouncy or noisy switch)", n, b.Edges, b.Presses)
		}
		if b.StuckFor >= StuckPressed {
			r.add("FAIL", "button %d read as pressed for %v continuously (stuck switch or short)", n, b.StuckFor.Round(100*time.Millisecond))
		}
	}
	lit := 0
	for _, b := range r.Buttons {
		lit += b.LitAtPress
	}
	if lit > 0 {
		r.add("INFO", "%d presses began while the light was lit but registered just after it went out (%d ms debounce), so counted as misses", lit, DebounceMs)
	}
	for pin, n := range r.OtherPinChanges {
		r.add("WARN", "pin D%d (not a button) changed %d times in input test mode", pin, n)
	}
	if r.RSSFirstKB > 0 && r.RSSLastKB > r.RSSFirstKB*3/2+20000 {
		r.add("WARN", "app memory grew from %d MB to %d MB", r.RSSFirstKB/1024, r.RSSLastKB/1024)
	}
	if len(r.Findings) == 0 {
		r.add("INFO", "no problems found")
	}
}

// Write prints the report.
func (r *Report) Write(w io.Writer) {
	p := func(format string, a ...any) { fmt.Fprintf(w, format+"\n", a...) }
	p("FOSM Frenzy log analysis")
	p("========================")
	for _, f := range r.Files {
		p("  %s", f)
	}
	if r.Records == 0 {
		p("no records")
		return
	}
	p("%d records, %s → %s (%v)", r.Records, r.First.Format("2006-01-02 15:04:05"), r.Last.Format("15:04:05"),
		r.Last.Sub(r.First).Round(time.Second))
	p("program starts: %v", r.Starts)
	for _, b := range r.Builds {
		p("app build: %s", b)
	}

	p("\nFindings")
	for _, f := range r.Findings {
		p("  %-4s %s", f.Severity, f.Text)
	}

	p("\nLink")
	p("  opens %d, ready %d, dropouts %d (longest %v), disconnect records %d %v", r.Opens, r.Readies, r.Dropouts,
		r.LongestOutage.Round(time.Millisecond), r.Disconnects, r.DisconnectReasons)
	p("  lines in %d (damaged %d, partial-at-open %d), lines out %d (write errors %d)", r.RX, r.RXBad, r.RXSync, r.TX, r.TXErrors)
	p("  replays %d, start retries %d, failed starts %d", r.Replays, r.StartRetries, r.StartFails)
	for _, s := range r.BadSamples {
		p("    damaged: %s", s)
	}

	p("\nController")
	for _, b := range r.Boots {
		p("  boot %5d first seen %s, reset cause %s, firmware %s", b.Boot, b.At.Format("15:04:05"), orUnknown(b.Cause), orUnknown(b.Version))
	}
	p("  worst loop %d µs, command lines rejected %d, outgoing lines dropped %d", r.MaxLoopUs, r.FirmwareRxErrors, r.FirmwareTxDropped)
	for _, s := range r.FirmwareRejects {
		p("    rejected: %s", s)
	}

	p("\nGames: %d finished, scores %v", r.Games, r.GameScores)
	if len(r.FullGames)+r.StoppedGames+r.MockGames > 0 {
		p("  app results: %d full games%s, %d ended with ESC, %d mock (not real play)",
			len(r.FullGames), scoreSummary(r.FullGames), r.StoppedGames, r.MockGames)
	}
	if len(r.EscActions) > 0 {
		p("  ESC: %v", r.EscActions)
	}
	if len(r.PedalActions) > 0 {
		p("  foot switch: %v", r.PedalActions)
	}
	if len(r.Quits) > 0 {
		p("  app quits: %v; window closes refused: %d", r.Quits, r.QuitRefused)
	}
	if r.SawScreenSlp {
		state := "never blanks, locks or sleeps"
		if len(r.ScreenSleep) > 0 {
			state = strings.Join(r.ScreenSleep, "; ")
		}
		p("  screen sleep (as of %s): %s", r.ScreenSleepAt.Format("15:04"), state)
	}
	p("\nButtons   hits  misses  timeouts  avg-react  crosstalk(30-38ms/chance)  lit-at-press  bounce  edges  presses  stuck   test-changes")
	for i, b := range r.Buttons {
		avg := "-"
		if b.Hits > 0 {
			avg = fmt.Sprintf("%d ms", b.ReactionSum/int64(b.Hits))
		}
		p("  %d     %6d  %6d  %8d  %9s  %11d / %-11.1f  %12d  %6d  %5d  %7d  %5s   %d", i+1, b.Hits, b.Misses, b.Timeouts, avg,
			b.CrosstalkMisses, b.CrosstalkExpected, b.LitAtPress, b.BounceMisses, b.Edges, b.Presses, b.StuckFor.Round(time.Second), b.InputChanges)
	}
	if r.RSSFirstKB > 0 {
		p("\nApp memory: first %d MB, last %d MB, max %d MB", r.RSSFirstKB/1024, r.RSSLastKB/1024, r.RSSMaxKB/1024)
	}
}

// scoreSummary is " (median M, best B)" for a non-empty list.
func scoreSummary(scores []int) string {
	if len(scores) == 0 {
		return ""
	}
	s := append([]int(nil), scores...)
	sort.Ints(s)
	return fmt.Sprintf(" (median %d, best %d)", s[len(s)/2], s[len(s)-1])
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
