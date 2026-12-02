// Package mock pretends to be the button box and a player, for trying the
// app's sounds and screens without the hardware or anyone pressing
// buttons. It follows the firmware's game rules (lights ramp from 1 to
// maxLit over thirds of the game, lit windows shrink) and plays like a
// fairly good five-year-old: most lights hit, some too slow, the odd
// press on a dark button.
//
// It is driven entirely from the game loop: Start, Stop and Send queue
// replies, and Drain advances the simulation to now and returns them, so
// there are no goroutines or locks.
package mock

import (
	"math/rand"
	"strconv"
	"strings"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/link"
)

// Port is what the footer shows as the "device".
const Port = "mock"

// Controller is a pretend button box. Its method set matches what the
// game uses of *link.Link.
type Controller struct {
	now  func() time.Time
	rng  *rand.Rand
	boot uint32
	born time.Time

	out        []link.Msg
	lastStatus time.Time

	state   string
	game    uint32
	seq     uint32
	start   time.Time
	dur     time.Duration
	maxLit  int
	score   int
	misses  int
	expired int

	lights      [arduino.ButtonCount]light
	testLEDs    [arduino.ButtonCount]bool
	lastOff     int // button (0-based) that last went out, or -1
	lastSwitch  time.Time
	nextLightAt time.Time
	nextMissAt  time.Time
}

type light struct {
	on           bool
	litAt, offAt time.Time
	pressAt      time.Time // zero: the pretend player misses this one
	pressedUntil time.Time // shows the button held down briefly
}

// New makes a connected pretend button box.
func New() *Controller { return newAt(time.Now, time.Now().UnixNano()) }

func newAt(now func() time.Time, seed int64) *Controller {
	c := &Controller{now: now, rng: rand.New(rand.NewSource(seed)), state: arduino.StateIdle, lastOff: -1}
	c.boot = c.rng.Uint32()
	c.born = now()
	c.emit(link.Msg{Kind: link.KindConnected, Port: Port, Hello: arduino.Hello{
		Proto: 2, Board: "mock", Buttons: arduino.ButtonCount, Boot: c.boot, ResetCause: "unknown", Version: "mock",
	}})
	return c
}

func (c *Controller) emit(m link.Msg) {
	if m.At.IsZero() {
		m.At = c.now()
	}
	c.out = append(c.out, m)
}

// Start begins a game, like the firmware's start command.
func (c *Controller) Start(d time.Duration, maxLit int) {
	now := c.now()
	c.game++
	c.state = arduino.StatePlaying
	c.start, c.dur, c.maxLit = now, d, max(1, maxLit)
	c.score, c.misses, c.expired = 0, 0, 0
	c.lights = [arduino.ButtonCount]light{}
	c.lastOff, c.lastSwitch = -1, now
	c.nextLightAt = now.Add(300 * time.Millisecond)
	c.nextMissAt = now.Add(c.between(3*time.Second, 7*time.Second))
	// The first status of a game carries the last seq before it.
	c.emit(link.Msg{Kind: link.KindStarted, Status: c.status(now)})
}

// Stop ends a game early.
func (c *Controller) Stop() {
	if c.state == arduino.StatePlaying {
		c.finish(c.now())
	}
}

// Send acknowledges a raw command and acts on the test ones.
func (c *Controller) Send(cmd string) {
	f := strings.Fields(cmd)
	if len(f) > 0 && f[0] == "test" {
		c.test(f[1:])
	}
	c.emit(link.Msg{Kind: link.KindAck, Ack: arduino.Ack{OK: true}, Cmd: cmd, Sent: c.now()})
}

func (c *Controller) test(args []string) {
	if c.state == arduino.StatePlaying {
		return
	}
	c.state = arduino.StateTest
	switch {
	case len(args) == 1 && args[0] == "off":
		c.state = arduino.StateIdle
		c.testLEDs = [arduino.ButtonCount]bool{}
	case len(args) == 3 && args[0] == "led":
		n, _ := strconv.Atoi(args[1])
		if n >= 1 && n <= arduino.ButtonCount {
			c.testLEDs[n-1] = args[2] == "1"
		}
	case len(args) == 2 && args[0] == "leds":
		for i := range c.testLEDs {
			c.testLEDs[i] = args[1] == "1"
		}
	}
}

// Drain advances the pretend game to now and returns what the box "sent".
func (c *Controller) Drain() []link.Msg {
	now := c.now()
	if c.state == arduino.StatePlaying {
		c.play(now)
	}
	every := 250 * time.Millisecond
	if c.state == arduino.StatePlaying {
		every = 100 * time.Millisecond
	}
	if now.Sub(c.lastStatus) >= every {
		c.lastStatus = now
		c.emit(link.Msg{Kind: link.KindStatus, Status: c.status(now)})
	}
	out := c.out
	c.out = nil
	return out
}

func (c *Controller) between(lo, hi time.Duration) time.Duration {
	return lo + time.Duration(c.rng.Int63n(int64(hi-lo)+1))
}

func (c *Controller) play(now time.Time) {
	el := now.Sub(c.start)
	if el >= c.dur {
		c.finish(now)
		return
	}
	frac := float64(el) / float64(c.dur)
	allow := min(c.maxLit, 1+int(frac*float64(c.maxLit)))

	lit := 0
	for i := range c.lights {
		l := &c.lights[i]
		if !l.on {
			continue
		}
		switch {
		case !l.pressAt.IsZero() && !now.Before(l.pressAt):
			c.score++
			c.event(now, arduino.EventHit, i, l.pressAt.Sub(l.litAt))
			l.pressedUntil = now.Add(150 * time.Millisecond)
			c.lightOff(now, i)
		case !now.Before(l.offAt):
			c.expired++
			c.event(now, arduino.EventTimeout, i, 0)
			c.lightOff(now, i)
		default:
			lit++
		}
	}

	if lit < allow && !now.Before(c.nextLightAt) {
		if i := c.pickDark(); i >= 0 {
			// Lit window shrinks from 900-1600 ms to 450-900 ms.
			lo := time.Duration(900-450*frac) * time.Millisecond
			hi := time.Duration(1600-700*frac) * time.Millisecond
			l := &c.lights[i]
			*l = light{on: true, litAt: now, offAt: now.Add(c.between(lo, hi)), pressedUntil: l.pressedUntil}
			if c.rng.Intn(100) < 80 { // the player goes for it
				if at := now.Add(c.between(280*time.Millisecond, 800*time.Millisecond)); at.Before(l.offAt) {
					l.pressAt = at
				}
			}
			c.lastSwitch = now
		}
		gap := c.between(250*time.Millisecond, 1400*time.Millisecond) / time.Duration(allow)
		c.nextLightAt = now.Add(gap)
	}

	if !now.Before(c.nextMissAt) {
		if i := c.pickDark(); i >= 0 {
			c.misses++
			c.event(now, arduino.EventMiss, i, now.Sub(c.lastSwitch))
			c.lights[i].pressedUntil = now.Add(150 * time.Millisecond)
		}
		c.nextMissAt = now.Add(c.between(3*time.Second, 7*time.Second))
	}
}

// pickDark is a random dark button other than the one that just went out,
// or -1.
func (c *Controller) pickDark() int {
	var dark []int
	for i, l := range c.lights {
		if !l.on && i != c.lastOff {
			dark = append(dark, i)
		}
	}
	if len(dark) == 0 {
		return -1
	}
	return dark[c.rng.Intn(len(dark))]
}

func (c *Controller) lightOff(now time.Time, i int) {
	c.lights[i].on = false
	c.lastOff, c.lastSwitch = i, now
}

func (c *Controller) event(now time.Time, typ string, i int, reaction time.Duration) {
	c.seq++
	e := arduino.Event{Seq: c.seq, Type: typ, Button: i + 1, TimeMs: now.Sub(c.start).Milliseconds(),
		ReactionMs: reaction.Milliseconds()}
	c.emit(link.Msg{Kind: link.KindEvents, Events: arduino.Events{Game: c.game, Latest: c.seq, Events: []arduino.Event{e}}})
}

func (c *Controller) finish(now time.Time) {
	for i := range c.lights {
		c.lights[i].on = false
	}
	c.state = arduino.StateFinished
	c.emit(link.Msg{Kind: link.KindStatus, Status: c.status(now)})
	c.lastStatus = now
}

func (c *Controller) status(now time.Time) arduino.Status {
	st := arduino.Status{
		State: c.state, Game: c.game, Score: c.score, Misses: c.misses, Expired: c.expired,
		DurationMs: c.dur.Milliseconds(), Seq: c.seq, Boot: c.boot,
		UptimeMs: now.Sub(c.born).Milliseconds(),
		Buttons:  make([]arduino.Button, arduino.ButtonCount),
	}
	switch c.state {
	case arduino.StatePlaying:
		el := min(now.Sub(c.start), c.dur)
		st.ElapsedMs, st.RemainingMs = el.Milliseconds(), (c.dur - el).Milliseconds()
	case arduino.StateFinished:
		st.ElapsedMs = c.dur.Milliseconds()
	}
	for i, l := range c.lights {
		st.Buttons[i] = arduino.Button{LED: l.on || (c.state == arduino.StateTest && c.testLEDs[i]),
			Pressed: now.Before(l.pressedUntil)}
		if l.on && st.Target == 0 {
			st.Target = i + 1
		}
	}
	return st
}
