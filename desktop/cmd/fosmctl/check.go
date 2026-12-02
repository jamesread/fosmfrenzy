package main

// "fosmctl check": a live, init-style status board for working on the
// hardware. It redraws a few times a second. Each line is OK, WARN, FAIL,
// or HUMAN (waiting for someone to press a button or look at the lights),
// so a fault shows up at a glance while cables are being moved. It runs
// on the same self-reconnecting link as the game, so it carries on through
// unplugging, rewiring and controller reboots.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/cvar"
	"fosmfrenzy/internal/hostinfo"
	"fosmfrenzy/internal/journal"
	"fosmfrenzy/internal/link"
	"fosmfrenzy/internal/pedal"
)

// Check thresholds.
const (
	refreshEvery   = 250 * time.Millisecond
	heartbeatWarn  = 400 * time.Millisecond
	heartbeatFail  = time.Second
	rttWarn        = 50 * time.Millisecond
	rttFail        = 250 * time.Millisecond
	bounceWindowMs = 20 // edges closer than this are switch bounce
	stuckAfter     = 10 * time.Second
	loopWarnUs     = 15000
	loopFailUs     = 100000
	hostEvery      = 2 * time.Second // host checks are cached this long
)

// sparePins are watched inputs with no button: any activity is a fault.
var sparePins = []int{40, 41, 48, 49}

type level int

const (
	lvPending level = iota
	lvOK
	lvWarn
	lvFail
	lvHuman
)

func (v level) tag(color bool) string {
	text := map[level]string{lvPending: " .... ", lvOK: "  OK  ", lvWarn: " WARN ", lvFail: " FAIL ", lvHuman: "HUMAN "}[v]
	if !color {
		return "[" + text + "]"
	}
	code := map[level]string{lvPending: "2", lvOK: "1;32", lvWarn: "1;33", lvFail: "1;31", lvHuman: "1;36"}[v]
	return "[\x1b[" + code + "m" + text + "\x1b[0m]"
}

type checkLine struct {
	lv     level
	name   string
	detail string
}

type pinState struct {
	known      bool
	active     bool // LOW (closed)
	since      time.Time
	lastEdgeMs int64
	edges      int
	bounces    int
	presses    int
	releases   int
}

type checker struct {
	l    *link.Link // direct mode only
	port string
	log  *journal.Journal

	// Mode: direct (check owns the port) or follow (the game app owns it
	// and check reads its log). See check_follow.go.
	mode         checkMode
	followOnly   bool
	directCancel context.CancelFunc
	appGoneAt    time.Time
	appCheckAt   time.Time
	appPIDs      []int
	tail         *journal.Tailer
	app          appState

	color bool
	start time.Time

	connected   bool
	connPort    string
	lastErr     error
	disconnects int

	hello      arduino.Hello
	status     arduino.Status
	statusAt   time.Time
	haveStatus bool
	reboots    int
	lastCause  string
	base       *arduino.Status // first status of this boot: counters are measured from it
	lastSetup  time.Time

	lastPing time.Time
	rtt      time.Duration
	lastAck  time.Time

	badSeen   int64
	badLastAt time.Time

	lightMode      string // chase, all, off, led N
	lightMode0     time.Time
	lightConfirmed bool

	pins map[int]*pinState

	host   []checkLine
	hostAt time.Time
	notify notifyWatch // see check_notify.go
	note   string      // a transient message under the key help
	noteAt time.Time
}

func runCheck(port string, args []string, log *journal.Journal) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	once := fs.Duration("once", 0, "print one report after this long (e.g. 3s) and exit; status 1 if anything FAILs")
	follow := fs.Bool("follow", false, "never open the serial port; only follow the game app's log (use this at the event)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tty := isTerminal(os.Stdout.Fd())
	c := &checker{
		color:      tty && os.Getenv("NO_COLOR") == "",
		start:      time.Now(),
		lightMode:  "chase",
		pins:       map[int]*pinState{},
		port:       port,
		log:        log,
		followOnly: *follow,
	}
	defer c.stopDirect()
	defer c.stopFollow()
	log.Event("check_start", map[string]any{"follow_only": *follow})

	if *once > 0 {
		deadline := time.Now().Add(*once)
		for time.Now().Before(deadline) {
			c.update()
			time.Sleep(20 * time.Millisecond)
		}
		lines := c.render(false)
		fmt.Print(strings.Join(lines, "\n") + "\n")
		c.finish()
		if c.worst() == lvFail {
			return errors.New("checks failed")
		}
		return nil
	}

	keys := make(chan byte, 16)
	if restore, err := rawStdin(); err == nil {
		defer restore()
		go func() {
			b := make([]byte, 1)
			for {
				if n, err := os.Stdin.Read(b); err != nil || n == 0 {
					return
				}
				keys <- b[0]
			}
		}()
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	fmt.Print("\x1b[?25l\x1b[2J") // hide cursor, clear
	defer fmt.Print("\x1b[?25h\n")
	tick := time.NewTicker(refreshEvery)
	defer tick.Stop()
	for {
		c.update()
		fmt.Print("\x1b[H" + strings.Join(c.render(true), "\x1b[K\n") + "\x1b[K\n\x1b[J")
		select {
		case <-sig:
			c.finish()
			return nil
		case k := <-keys:
			if c.key(k) {
				c.finish()
				return nil
			}
		case <-tick.C:
		}
	}
}

// finish takes the controller out of test mode before exiting.
func (c *checker) finish() {
	if c.mode == modeDirect && c.connected {
		c.l.Send("test off")
		time.Sleep(150 * time.Millisecond) // let the link write it
	}
}

// key handles one keypress; it returns true to quit.
func (c *checker) key(k byte) bool {
	switch k {
	case 'q', 'Q', 3, 27: // q, Ctrl-C, Esc
		return true
	case 'c', 'C', 'a', 'A', 'o', 'O', '1', '2', '3', '4', '5', '6':
		if c.mode != modeDirect {
			c.note = "lights can't be driven while the game app owns the port (use F1 in the app)"
			c.noteAt = time.Now()
			return false
		}
	}
	switch k {
	case 'c', 'C':
		c.setLights("chase")
	case 'a', 'A':
		c.setLights("all")
	case 'o', 'O':
		c.setLights("off")
	case '1', '2', '3', '4', '5', '6':
		c.setLights("led " + string(k))
	case 'y', 'Y':
		c.lightConfirmed = true
	case 'r', 'R':
		c.lightConfirmed = false
		c.pins = map[int]*pinState{}
		c.reboots, c.disconnects, c.base = 0, 0, nil
		c.badSeen, c.badLastAt = c.badTotal(), time.Time{}
		c.app.lostEvents = 0
		if c.mode == modeDirect && c.connected {
			c.l.Send("test inputs") // fresh snapshot of every pin
		}
	}
	return false
}

func (c *checker) setLights(mode string) {
	c.lightMode, c.lightMode0 = mode, time.Now()
	if c.connected {
		if strings.HasPrefix(mode, "led ") {
			c.l.Send("test leds 0") // only that one light
		}
		c.l.Send(lightCommand(mode))
	}
}

func lightCommand(mode string) string {
	switch {
	case mode == "chase":
		return "test chase"
	case mode == "all":
		return "test leds 1"
	case mode == "off":
		return "test leds 0"
	default: // "led N": that light only
		return "test led " + strings.TrimPrefix(mode, "led ") + " 1"
	}
}

// setup puts the controller in input test mode with the chosen lights.
func (c *checker) setup() {
	c.lastSetup = time.Now()
	if c.lightMode != "chase" && c.lightMode != "all" && c.lightMode != "off" {
		c.l.Send("test leds 0")
	}
	c.l.Send("test inputs")
	c.l.Send(lightCommand(c.lightMode))
	c.lightMode0 = time.Now()
	for _, p := range c.pins {
		p.known = false // a new snapshot follows
	}
}

func (c *checker) drain() {
	now := time.Now()
	for _, m := range c.l.Drain() {
		switch m.Kind {
		case link.KindConnected:
			c.connected, c.lastErr, c.connPort = true, nil, m.Port
			if m.Hello.Board != "" {
				c.hello = m.Hello
			}
			c.setup()
		case link.KindDisconnected:
			if c.connected {
				c.disconnects++
			}
			c.connected, c.lastErr = false, m.Err
			c.haveStatus = false
		case link.KindRebooted:
			c.reboots++
			c.base = nil
			if m.Hello.Boot != 0 {
				c.hello = m.Hello
				c.lastCause = m.Hello.ResetCause
			}
		case link.KindStatus, link.KindStarted:
			c.status, c.statusAt, c.haveStatus = m.Status, m.At, true
			if c.base == nil || c.base.Boot != m.Status.Boot {
				b := m.Status
				c.base = &b
			}
			// Back in test mode after a reboot or another program's changes.
			if c.connected && m.Status.State != arduino.StateTest && now.Sub(c.lastSetup) > time.Second {
				c.setup()
			}
		case link.KindAck:
			// Matched by id, so a lost ping can't skew later ones.
			if m.Cmd == "ping" && m.Ack.OK && !m.Sent.IsZero() {
				c.rtt, c.lastAck = m.At.Sub(m.Sent), m.At
			}
		case link.KindInput:
			c.input(m.Input, m.At)
		}
	}
	if c.connected && now.Sub(c.lastPing) >= 500*time.Millisecond {
		c.lastPing = now
		c.l.Send("ping")
	}
	if bad := c.badTotal(); bad != c.badSeen {
		c.badSeen, c.badLastAt = bad, now
	}
}

func (c *checker) input(in arduino.Input, at time.Time) {
	p := c.pins[in.Pin]
	if p == nil {
		p = &pinState{}
		c.pins[in.Pin] = p
	}
	if !p.known {
		*p = pinState{known: true, active: in.Active, since: at, lastEdgeMs: -1,
			edges: p.edges, bounces: p.bounces, presses: p.presses, releases: p.releases}
		return
	}
	if p.active == in.Active {
		return
	}
	if p.lastEdgeMs >= 0 && in.UptimeMs-p.lastEdgeMs < bounceWindowMs {
		p.bounces++
	}
	p.lastEdgeMs = in.UptimeMs
	p.edges++
	if in.Active {
		p.presses++
	} else {
		p.releases++
	}
	p.active, p.since = in.Active, at
}

func (c *checker) render(live bool) []string {
	now := time.Now()
	sections := []struct {
		title string
		lines []checkLine
	}{
		{"Game app", c.appChecks(now)},
		{"Host", c.hostChecks(now)},
		{"Link", c.linkChecks(now)},
		{"Controller", c.controllerChecks(now)},
		{"Buttons (press each one)", c.buttonChecks(now)},
		{"Wiring", c.wiringChecks(now)},
		{"Notifications", c.notifyChecks(now)},
	}
	counts := map[level]int{}
	var body []string
	for _, s := range sections {
		body = append(body, "", c.bold(s.title))
		for _, l := range s.lines {
			counts[l.lv]++
			body = append(body, fmt.Sprintf("%s %-22s %s", l.lv.tag(c.color), l.name, l.detail))
		}
	}
	head := fmt.Sprintf("fosmctl check   %s   %s %d   %s %d   %s %d   %s %d   %s",
		now.Format("15:04:05"),
		lvOK.tag(c.color), counts[lvOK], lvWarn.tag(c.color), counts[lvWarn],
		lvFail.tag(c.color), counts[lvFail], lvHuman.tag(c.color), counts[lvHuman], c.dim(c.modeText()))
	out := append([]string{head}, body...)
	if live {
		help := "keys: c chase · a all on · o off · 1-6 one light · y lights look right · r reset counts · q quit"
		if c.mode != modeDirect {
			help = "keys: y lights look right · r reset counts · q quit   (read-only: the game app owns the port)"
		}
		out = append(out, "", c.dim(help))
		if c.note != "" && now.Sub(c.noteAt) < 4*time.Second {
			out = append(out, c.note)
		}
	}
	return out
}

// worst is the most severe level in a fresh render (for -once).
func (c *checker) worst() level {
	now := time.Now()
	w := lvOK
	for _, ls := range [][]checkLine{c.appChecks(now), c.hostChecks(now), c.linkChecks(now), c.controllerChecks(now), c.wiringChecks(now), c.notifyChecks(now)} {
		for _, l := range ls {
			if l.lv == lvFail {
				return lvFail
			}
			if l.lv == lvWarn {
				w = lvWarn
			}
		}
	}
	return w
}

func (c *checker) bold(s string) string {
	if !c.color {
		return s
	}
	return "\x1b[1m" + s + "\x1b[0m"
}

func (c *checker) dim(s string) string {
	if !c.color {
		return s
	}
	return "\x1b[2m" + s + "\x1b[0m"
}

// ---- Host ------------------------------------------------------------------

func (c *checker) hostChecks(now time.Time) []checkLine {
	if c.host != nil && now.Sub(c.hostAt) < hostEvery {
		return c.host
	}
	var out []checkLine
	dev := checkLine{name: "USB device", lv: lvFail, detail: "no Arduino under /dev/serial/by-id (cable unplugged?)"}
	byID, _ := filepath.Glob("/dev/serial/by-id/*Arduino*")
	if len(byID) > 0 {
		dev = checkLine{name: "USB device", lv: lvOK, detail: filepath.Base(byID[0])}
	}
	out = append(out, dev)

	if len(byID) > 0 {
		out = append(out, autosuspendCheck(byID[0]))
	}
	out = append(out, mainsCheck())
	mm := checkLine{name: "ModemManager", lv: lvOK, detail: "not running"}
	if exec.Command("systemctl", "is-active", "--quiet", "ModemManager").Run() == nil {
		mm = checkLine{name: "ModemManager", lv: lvWarn, detail: "running; it may probe the port (see AGENTS.md for the udev ignore rule)"}
	}
	out = append(out, mm)
	out = append(out, screenSleepChecks(hostinfo.ScreenSleepState())...)
	out = append(out, footSwitchCheck())
	c.host, c.hostAt = out, now
	return out
}

// screenSleepChecks turns screen blanking, energy saving, lockers and
// idle/lid sleep into check lines. Nobody touches the keyboard during
// play (the buttons talk to the Arduino), so any of these hides the game.
func screenSleepChecks(s hostinfo.ScreenSleep) []checkLine {
	var out []checkLine
	for _, is := range s.Issues {
		out = append(out, checkLine{lvFail, is.Name, is.Detail + " · fix: " + is.Fix})
	}
	for _, u := range s.Unchecked {
		out = append(out, checkLine{lvWarn, "Screen sleep", "can't check " + u})
	}
	if len(out) == 0 {
		out = append(out, checkLine{lvOK, "Screen sleep", "never blanks, locks or sleeps when idle"})
	}
	return out
}

// footSwitchCheck: the USB foot switch staff press to start games. Not
// having one is only a warning: SPACE on the laptop also starts a game.
func footSwitchCheck() checkLine {
	l := checkLine{name: "Foot switch"}
	cfg := "auto"
	if s, err := cvar.Load(cvar.Path()); err == nil {
		cfg = s.FootSwitch
	}
	if cfg == "off" {
		l.lv, l.detail = lvOK, "off (foot_switch setting); games start with SPACE"
		return l
	}
	dev, err := pedal.Probe(cfg)
	switch {
	case dev == "":
		l.lv, l.detail = lvWarn, "not plugged in; games start with SPACE on the laptop"
	case err != nil:
		l.lv, l.detail = lvFail, fmt.Sprintf("%s: can't read it (%v); add the user to the input group and log in again", filepath.Base(dev), err)
	default:
		l.lv, l.detail = lvOK, filepath.Base(dev)+" (press it on the F1 test screen to try it)"
	}
	return l
}

func autosuspendCheck(devPath string) checkLine {
	l := checkLine{name: "USB autosuspend"}
	tty, err := filepath.EvalSymlinks(devPath)
	if err != nil {
		l.lv, l.detail = lvWarn, "can't resolve "+devPath
		return l
	}
	iface, err := filepath.EvalSymlinks(filepath.Join("/sys/class/tty", filepath.Base(tty), "device"))
	if err != nil {
		l.lv, l.detail = lvWarn, "can't find the USB device in /sys"
		return l
	}
	ctl := filepath.Join(filepath.Dir(iface), "power", "control")
	b, err := os.ReadFile(ctl)
	switch v := strings.TrimSpace(string(b)); {
	case err != nil:
		l.lv, l.detail = lvWarn, "can't read "+ctl
	case v == "on":
		l.lv, l.detail = lvOK, "off (power/control=on)"
	default:
		l.lv, l.detail = lvWarn, fmt.Sprintf("power/control=%s; set it to on for the event (udev rule in TESTPLAN.md)", v)
	}
	return l
}

func mainsCheck() checkLine {
	l := checkLine{name: "Laptop power", lv: lvOK, detail: "no battery (desktop)"}
	supplies, _ := filepath.Glob("/sys/class/power_supply/*")
	sawMains := false
	for _, s := range supplies {
		typ, _ := os.ReadFile(filepath.Join(s, "type"))
		if strings.TrimSpace(string(typ)) != "Mains" {
			continue
		}
		sawMains = true
		online, _ := os.ReadFile(filepath.Join(s, "online"))
		if strings.TrimSpace(string(online)) == "1" {
			return checkLine{name: "Laptop power", lv: lvOK, detail: "on mains"}
		}
	}
	if sawMains {
		l.lv, l.detail = lvWarn, "ON BATTERY: plug the laptop in"
	}
	return l
}

// ---- Link ------------------------------------------------------------------

func (c *checker) linkChecks(now time.Time) []checkLine {
	var out []checkLine
	switch {
	case c.connected && c.mode == modeFollow:
		out = append(out, checkLine{lvOK, "Serial port", c.connPort + " (owned by the game app)"})
	case c.connected:
		out = append(out, checkLine{lvOK, "Serial port", c.connPort})
	case c.mode == modeFollow && c.lastErr == nil:
		out = append(out, checkLine{lvPending, "Serial port", "waiting for the game app to connect…"})
	case c.lastErr == nil:
		out = append(out, checkLine{lvPending, "Serial port", "connecting…"})
	case errors.Is(c.lastErr, syscall.EBUSY):
		out = append(out, checkLine{lvFail, "Serial port", "in use by another program (is the game app running?)"})
	default:
		out = append(out, checkLine{lvFail, "Serial port", shortErr(c.lastErr)})
	}

	hb := checkLine{name: "Heartbeat", lv: lvPending, detail: "no status yet"}
	// Following the app's log adds up to its 200 ms flush delay.
	warnAt, failAt := heartbeatWarn, heartbeatFail
	if c.mode == modeFollow {
		warnAt, failAt = warnAt+300*time.Millisecond, failAt+500*time.Millisecond
	}
	if c.haveStatus {
		age := now.Sub(c.statusAt)
		hb.detail = fmt.Sprintf("last status %s ago", age.Round(10*time.Millisecond))
		switch {
		case age < warnAt:
			hb.lv = lvOK
		case age < failAt:
			hb.lv = lvWarn
		default:
			hb.lv = lvFail
		}
	} else if !c.connected && c.lastErr != nil {
		hb.lv, hb.detail = lvFail, "nothing from the controller"
	}
	out = append(out, hb)

	rt := checkLine{name: "Command round trip", lv: lvPending, detail: "measuring…"}
	if !c.lastAck.IsZero() {
		rt.detail = fmt.Sprintf("%v", c.rtt.Round(100*time.Microsecond))
		switch {
		case now.Sub(c.lastAck) > 3*time.Second:
			rt.lv, rt.detail = lvFail, fmt.Sprintf("no reply to commands for %v", now.Sub(c.lastAck).Round(time.Second))
		case c.rtt < rttWarn:
			rt.lv = lvOK
		case c.rtt < rttFail:
			rt.lv = lvWarn
		default:
			rt.lv = lvFail
		}
	}
	out = append(out, rt)

	bad := checkLine{name: "Damaged lines", lv: lvOK, detail: "none"}
	if c.badSeen > 0 {
		ago := now.Sub(c.badLastAt)
		bad.detail = fmt.Sprintf("%d since start, last %v ago", c.badSeen, ago.Round(time.Second))
		bad.lv = lvWarn
		if ago < 10*time.Second {
			bad.lv = lvFail
		}
	}
	out = append(out, bad)

	rc := checkLine{name: "Disconnects", lv: lvOK, detail: "none"}
	if c.disconnects > 0 {
		rc.lv, rc.detail = lvWarn, fmt.Sprintf("%d since start (r resets)", c.disconnects)
	}
	return append(out, rc)
}

func shortErr(err error) string {
	s := err.Error()
	if len(s) > 80 {
		s = s[:79] + "…"
	}
	return s
}

// ---- Controller --------------------------------------------------------------

func (c *checker) controllerChecks(now time.Time) []checkLine {
	if !c.haveStatus {
		return []checkLine{{lvPending, "Controller", "waiting for the controller…"}}
	}
	st := c.status
	var out []checkLine

	fw := checkLine{name: "Firmware", lv: lvOK}
	switch {
	case c.hello.Board == "":
		fw.lv, fw.detail = lvPending, "no hello yet"
	case c.hello.Board != "mega2560" || c.hello.Buttons != arduino.ButtonCount:
		fw.lv, fw.detail = lvFail, fmt.Sprintf("unexpected board %s with %d buttons", c.hello.Board, c.hello.Buttons)
	case c.hello.Version == "":
		fw.lv, fw.detail = lvWarn, "old firmware with no version (reflash)"
	default:
		fw.detail = fmt.Sprintf("%s on %s", c.hello.Version, c.hello.Board)
	}
	out = append(out, fw)

	up := checkLine{name: "Uptime", lv: lvOK,
		detail: fmt.Sprintf("%v, boot id %d", (time.Duration(st.UptimeMs) * time.Millisecond).Round(time.Second), st.Boot)}
	if c.reboots > 0 {
		up.lv = lvWarn
		cause := c.lastCause
		if cause == "" {
			cause = "unknown"
		}
		if cause == "wdt" || cause == "brownout" {
			up.lv = lvFail
		}
		up.detail += fmt.Sprintf(" · %d RESTARTS seen, last cause %s", c.reboots, cause)
	}
	out = append(out, up)

	base := c.base
	if base == nil {
		base = &st
	}
	rx := checkLine{name: "Rejected commands", lv: lvOK, detail: "none"}
	if n := st.RxErrors - base.RxErrors; n > 0 {
		rx.lv, rx.detail = lvWarn, fmt.Sprintf("%d this boot (garbled commands; see fosmctl analyze)", n)
	}
	out = append(out, rx)
	tx := checkLine{name: "Dropped output", lv: lvOK, detail: "none"}
	if n := st.TxDropped - base.TxDropped; n > 0 {
		tx.lv, tx.detail = lvWarn, fmt.Sprintf("%d lines this boot", n)
	}
	out = append(out, tx)

	lp := checkLine{name: "Loop time", lv: lvOK, detail: fmt.Sprintf("worst %.1f ms", float64(st.MaxLoopUs)/1000)}
	switch {
	case st.MaxLoopUs >= loopFailUs:
		lp.lv = lvFail
	case st.MaxLoopUs >= loopWarnUs:
		lp.lv = lvWarn
	}
	out = append(out, lp)

	// The status says which light outputs the firmware is driving; check
	// they match what was asked for (allowing a moment to take effect).
	lit := 0
	var on []string
	for i, b := range st.Buttons {
		if b.LED {
			lit++
			on = append(on, fmt.Sprint(i+1))
		}
	}
	want := map[string]bool{
		"chase": lit == 1,
		"all":   lit == arduino.ButtonCount,
		"off":   lit == 0,
	}
	match, ok := want[c.lightMode]
	if !ok {
		n := strings.TrimPrefix(c.lightMode, "led ")
		match = lit == 1 && len(on) == 1 && on[0] == n
	}
	lo := checkLine{name: "Light outputs", lv: lvOK, detail: fmt.Sprintf("%s (driving %s)", c.lightMode, orNone(on))}
	switch {
	case c.mode == modeFollow:
		lo = checkLine{lvOK, "Light outputs", fmt.Sprintf("controlled by the game (%s, driving %s)", st.State, orNone(on))}
	case st.State != arduino.StateTest:
		lo.lv, lo.detail = lvPending, "controller in state "+st.State+", entering test mode…"
	case !match && now.Sub(c.lightMode0) > time.Second:
		lo.lv, lo.detail = lvFail, fmt.Sprintf("asked for %s but driving %s", c.lightMode, orNone(on))
	case !match:
		lo.lv, lo.detail = lvPending, "switching to "+c.lightMode+"…"
	}
	out = append(out, lo)
	return out
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ",")
}

// ---- Buttons and wiring ----------------------------------------------------

var buttonPinList = arduino.ButtonPins

func (c *checker) buttonChecks(now time.Time) []checkLine {
	var out []checkLine
	for i, pin := range buttonPinList {
		name := fmt.Sprintf("Button %d (D%d)", i+1, pin)
		p := c.pins[pin]
		l := checkLine{name: name}
		switch {
		case !c.connected || p == nil || !p.known:
			l.lv, l.detail = lvPending, "no reading yet"
		case p.active && now.Sub(p.since) > stuckAfter:
			l.lv, l.detail = lvFail, fmt.Sprintf("LOW for %v: stuck, shorted to GND, or wired to NC?", now.Sub(p.since).Round(time.Second))
		case p.active:
			l.lv, l.detail = lvHuman, "PRESSED… now release it"
		case p.bounces > 0:
			l.lv, l.detail = lvWarn, fmt.Sprintf("%d presses, %d BOUNCES (noisy switch or loose wire)", p.presses, p.bounces)
		case p.presses > 0 && p.releases > 0:
			l.lv, l.detail = lvOK, fmt.Sprintf("%d clean presses", p.presses)
		default:
			l.lv, l.detail = lvHuman, fmt.Sprintf("press button %d (the line that turns OK must be the one you pressed)", i+1)
		}
		out = append(out, l)
	}
	lights := checkLine{name: "Lights look right", lv: lvHuman,
		detail: "watch the lights (c chase 1→6, a all, 1-6 one), then press y"}
	if c.lightConfirmed {
		lights = checkLine{lvOK, "Lights look right", "confirmed by eye (r to re-check)"}
	}
	return append(out, lights)
}

func (c *checker) wiringChecks(now time.Time) []checkLine {
	if !c.connected {
		return []checkLine{{lvPending, "Spare inputs", "not connected"}}
	}
	var bad []string
	unknown := 0
	for _, pin := range sparePins {
		p := c.pins[pin]
		switch {
		case p == nil || !p.known:
			unknown++
		case p.active:
			bad = append(bad, fmt.Sprintf("D%d reads LOW", pin))
		case p.edges > 0:
			bad = append(bad, fmt.Sprintf("D%d changed %d×", pin, p.edges))
		}
	}
	spare := checkLine{lvOK, "Spare inputs", "D40 D41 D48 D49 steady HIGH (no stray wiring or noise)"}
	switch {
	case len(bad) > 0:
		spare = checkLine{lvFail, "Spare inputs", strings.Join(bad, ", ") + ": miswired, shorted or picking up noise"}
	case unknown > 0 && c.mode == modeFollow:
		spare = checkLine{lvPending, "Spare inputs", "only visible with the app's F1 screen open, or with the app closed"}
	case unknown > 0:
		spare = checkLine{lvPending, "Spare inputs", "no reading yet"}
	}
	return []checkLine{spare}
}

// ---- Terminal helpers --------------------------------------------------------

func isTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
	return err == nil
}

// rawStdin turns off line buffering and echo so single keys work; it keeps
// signals, so Ctrl-C still interrupts.
func rawStdin() (func(), error) {
	fd := int(os.Stdin.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, err
	}
	t := *old
	t.Lflag &^= unix.ICANON | unix.ECHO
	t.Cc[unix.VMIN], t.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &t); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, unix.TCSETS, old) }, nil
}
