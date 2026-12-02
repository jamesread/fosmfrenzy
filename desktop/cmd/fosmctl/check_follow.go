package main

// Follow mode for "fosmctl check". At the event, the game runs on the
// external monitor and owns the serial port, and check runs on the laptop
// screen. Check then never touches the port: it tails the app's JSONL log
// (every serial line plus the app's own heartbeat), so it can't interfere
// with the game. With no app running, check opens the port itself
// (direct mode). It hands the port back as soon as the app starts again.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/hostinfo"
	"fosmfrenzy/internal/journal"
	"fosmfrenzy/internal/link"
)

type checkMode int

const (
	modeNone checkMode = iota
	modeDirect
	modeFollow
)

const (
	appScanEvery = 500 * time.Millisecond
	// After the app exits, wait this long before taking the port, so a
	// quick restart of the app gets it back without a fight.
	takePortAfter = 5 * time.Second
	aliveFail     = 2500 * time.Millisecond
)

// appState is what follow mode learns about the game app from its log.
type appState struct {
	pid        int
	aliveAt    time.Time
	alive      map[string]any
	display    map[string]any
	lastResult map[string]any
	lostEvents int
	bad        int64
	badAt      time.Time
	pings      map[uint32]time.Time
	stopped    bool
}

func (c *checker) modeText() string {
	switch c.mode {
	case modeDirect:
		return "direct: check owns the port"
	case modeFollow:
		return "following the game app (read-only)"
	}
	return ""
}

// update picks the mode and takes in new data.
func (c *checker) update() {
	now := time.Now()
	if now.Sub(c.appCheckAt) >= appScanEvery {
		c.appCheckAt = now
		c.appPIDs = hostinfo.FindApp()
	}
	running := len(c.appPIDs) > 0
	switch {
	case c.followOnly || running:
		c.appGoneAt = time.Time{}
		if c.mode != modeFollow {
			c.stopDirect()
			c.startFollow()
		}
	case c.mode == modeFollow:
		if c.appGoneAt.IsZero() {
			c.appGoneAt = now
		}
		if now.Sub(c.appGoneAt) >= takePortAfter {
			c.stopFollow()
			c.startDirect()
		}
	case c.mode == modeNone:
		c.startDirect()
	}

	switch c.mode {
	case modeDirect:
		c.drain()
	case modeFollow:
		c.followRead()
	}
}

// resetLink forgets everything learned about the current connection.
func (c *checker) resetLink() {
	c.connected, c.haveStatus, c.lastErr = false, false, nil
	c.hello, c.base = arduino.Hello{}, nil
	c.lastAck, c.rtt = time.Time{}, 0
	c.badSeen, c.badLastAt = 0, time.Time{}
	for _, p := range c.pins {
		p.known = false
	}
}

func (c *checker) startDirect() {
	c.resetLink()
	ctx, cancel := context.WithCancel(context.Background())
	c.directCancel = cancel
	c.l = link.New(link.Config{Port: c.port, Log: c.log})
	go c.l.Run(ctx)
	c.mode = modeDirect
	c.log.Event("check_mode", "direct")
}

func (c *checker) stopDirect() {
	if c.directCancel != nil {
		// Closing the link closes the port at once, freeing it for the app.
		// The app clears any test mode left behind.
		c.directCancel()
		c.directCancel = nil
	}
}

func (c *checker) startFollow() {
	c.resetLink()
	c.app = appState{pings: map[uint32]time.Time{}}
	c.tail = journal.NewTailer(journal.Path("app"))
	c.mode = modeFollow
	c.log.Event("check_mode", "follow")
}

func (c *checker) stopFollow() {
	if c.tail != nil {
		c.tail.Close()
		c.tail = nil
	}
}

func (c *checker) badTotal() int64 {
	if c.mode == modeDirect && c.l != nil {
		return c.l.BadLines()
	}
	return c.app.bad
}

// followRead applies new app log records to the checker.
func (c *checker) followRead() {
	if c.tail == nil {
		return
	}
	for _, rec := range c.tail.Records("app") {
		ts, err := time.Parse(time.RFC3339Nano, rec.TS)
		if err != nil {
			continue
		}
		data, _ := rec.Data.(map[string]any)
		switch rec.Ev {
		case "start":
			c.resetLink()
			c.app.pid, c.app.stopped = rec.PID, false
		case "stop":
			c.app.stopped = true
			c.connected = false
		case "open":
			if p, ok := data["port"].(string); ok {
				c.connPort = p
			}
		case "connect":
			c.connected, c.lastErr = true, nil
			if b, err := json.Marshal(rec.Data); err == nil {
				var h arduino.Hello
				if json.Unmarshal(b, &h) == nil && h.Board != "" {
					c.hello = h
				}
			}
		case "disconnect":
			if c.connected {
				c.disconnects++
			}
			c.connected = false
			c.lastErr = errors.New(rec.Err)
			if rec.Err == "" {
				c.lastErr = errors.New("disconnected")
			}
		case "reboot":
			c.reboots++
			if cause, ok := data["cause"].(string); ok {
				c.lastCause = cause
			}
		case "rx_bad":
			c.app.bad++
			c.app.badAt = ts
			c.badSeen, c.badLastAt = c.app.bad, ts
		case "tx":
			if rest, ok := strings.CutPrefix(rec.Line, "ping #"); ok {
				if id, err := strconv.ParseUint(strings.SplitN(rest, "*", 2)[0], 10, 32); err == nil {
					if len(c.app.pings) > 32 {
						clear(c.app.pings)
					}
					c.app.pings[uint32(id)] = ts
				}
			}
		case "rx":
			c.followLine(rec.Line, ts)
		case "app_alive":
			c.app.aliveAt, c.app.alive = ts, data
		case "display":
			c.app.display = data
		case "session":
			if mock, _ := data["mock"].(bool); data["phase"] == "results" && !mock {
				c.app.lastResult = data
				if n, ok := data["lost_events"].(float64); ok {
					c.app.lostEvents += int(n)
				}
			}
		}
	}
}

func (c *checker) followLine(line string, ts time.Time) {
	l, err := arduino.Parse(line)
	if err != nil {
		return
	}
	switch l.Kind {
	case arduino.KindHello:
		c.hello = l.Hello
	case arduino.KindStatus:
		st := l.Status
		if c.base == nil || c.base.Boot != st.Boot {
			b := st
			c.base = &b
		}
		c.status, c.statusAt, c.haveStatus = st, ts, true
		// Debounced button states from the status line (raw edges and
		// bounce need direct mode or the app's F1 screen).
		for i, b := range st.Buttons {
			if i < len(buttonPinList) {
				c.buttonLevel(buttonPinList[i], b.Pressed, ts)
			}
		}
	case arduino.KindAck:
		if sent, ok := c.app.pings[l.Ack.ID]; ok {
			delete(c.app.pings, l.Ack.ID)
			c.rtt, c.lastAck = ts.Sub(sent), ts
		}
	case arduino.KindInput:
		c.input(l.Input, ts) // only while the app's F1 test screen is open
	}
}

// buttonLevel records a debounced button state from a status line.
func (c *checker) buttonLevel(pin int, active bool, at time.Time) {
	p := c.pins[pin]
	if p == nil {
		p = &pinState{}
		c.pins[pin] = p
	}
	if !p.known {
		p.known, p.active, p.since = true, active, at
		return
	}
	if p.active == active {
		return
	}
	p.edges++
	if active {
		p.presses++
	} else {
		p.releases++
	}
	p.active, p.since = active, at
}

// ---- Game app checks -----------------------------------------------------------

func (c *checker) appChecks(now time.Time) []checkLine {
	if c.mode != modeFollow {
		return []checkLine{{lvPending, "Game app", "not running: check is using the port directly (start the game and check follows it)"}}
	}
	var out []checkLine
	proc := checkLine{name: "App process", lv: lvOK}
	switch {
	case len(c.appPIDs) == 1:
		proc.detail = fmt.Sprintf("running (pid %d)", c.appPIDs[0])
	case len(c.appPIDs) > 1:
		proc.lv, proc.detail = lvFail, fmt.Sprintf("%d copies running %v: only one can own the port", len(c.appPIDs), c.appPIDs)
	case !c.appGoneAt.IsZero() && !c.followOnly:
		proc.lv, proc.detail = lvFail, fmt.Sprintf("NOT RUNNING (stopped %v ago); check takes the port in %v",
			now.Sub(c.appGoneAt).Round(time.Second), (takePortAfter-now.Sub(c.appGoneAt)).Round(time.Second))
	default:
		proc.lv, proc.detail = lvFail, "NOT RUNNING: start it with make run"
	}
	out = append(out, proc)

	loop := checkLine{name: "Game loop", lv: lvPending, detail: "waiting for the app's heartbeat…"}
	if !c.app.aliveAt.IsZero() {
		age := now.Sub(c.app.aliveAt)
		tps, _ := c.app.alive["tps"].(float64)
		fps, _ := c.app.alive["fps"].(float64)
		loop.detail = fmt.Sprintf("heartbeat %v ago · %d updates/s · %d frames/s", age.Round(100*time.Millisecond), int(tps), int(fps))
		switch {
		case age >= aliveFail:
			loop.lv, loop.detail = lvFail, fmt.Sprintf("no heartbeat for %v: app frozen or stopped?", age.Round(time.Second))
		case tps > 0 && tps < 45:
			loop.lv = lvWarn
		default:
			loop.lv = lvOK
		}
	}
	out = append(out, loop)

	disp := checkLine{name: "Game display", lv: lvPending, detail: "unknown"}
	if c.app.display != nil {
		mon, _ := c.app.display["monitor"].(string)
		size, _ := c.app.display["size"].(string)
		external, _ := c.app.display["external"].(bool)
		full, _ := c.app.display["fullscreen"].(bool)
		mode := "windowed"
		if full {
			mode = "fullscreen"
		}
		disp.detail = fmt.Sprintf("%s on %s %s", mode, mon, size)
		switch {
		case !external:
			disp.lv, disp.detail = lvWarn, disp.detail+": NOT on an external monitor (plug it in; the app moves within 3 s)"
		case !full:
			disp.lv = lvWarn
		default:
			disp.lv = lvOK
		}
	}
	out = append(out, disp)

	if c.app.alive != nil {
		phase, _ := c.app.alive["phase"].(string)
		game, _ := c.app.alive["game"].(float64)
		score, _ := c.app.alive["score"].(float64)
		scr := checkLine{lvOK, "Screen", fmt.Sprintf("%s · game %d · score %d", phase, int(game), int(score))}
		if ts, _ := c.app.alive["test_screen"].(bool); ts {
			scr = checkLine{lvWarn, "Screen", "F1 TEST SCREEN OPEN: players can't start a game (press F1 to close)"}
		}
		if mock, _ := c.app.alive["mock"].(bool); mock {
			scr = checkLine{lvWarn, "Screen", "MOCK MODE ON: the real buttons do nothing (press F1, then F2)"}
		}
		out = append(out, scr)
	}
	if r := c.app.lastResult; r != nil {
		score, _ := r["score"].(float64)
		misses, _ := r["misses"].(float64)
		expired, _ := r["expired"].(float64)
		last := checkLine{lvOK, "Last game", fmt.Sprintf("score %d · misses %d · lights missed %d", int(score), int(misses), int(expired))}
		if c.app.lostEvents > 0 {
			last.lv = lvWarn
			last.detail += fmt.Sprintf(" · %d events lost since check started", c.app.lostEvents)
		}
		out = append(out, last)
	}
	return out
}
