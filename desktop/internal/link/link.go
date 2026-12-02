// Package link owns the serial connection to the controller on one
// background goroutine, so the render loop never blocks on I/O.
//
// It is built to run for hours untouched: it reconnects forever (finding
// the board again after a replug), notices silence within a second,
// replays events it missed, retries game starts safely (the firmware
// ignores a repeated start id), and reports controller reboots.
package link

import (
	"context"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"runtime/debug"
	"sync/atomic"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/journal"
)

// Kind says what a Msg carries.
type Kind int

const (
	KindStatus       Kind = iota // Status: periodic controller state
	KindEvents                   // Events: one or more new events, in order
	KindStarted                  // Status: first status of a game we started; its Seq is the last event seq before the game
	KindStartFailed              // Err
	KindConnected                // Hello, Port
	KindDisconnected             // Err
	KindRebooted                 // Hello or Status: the board restarted (new boot id)
	KindAck                      // Ack for a raw command sent with Send
	KindInput                    // Input: raw pin change (input test mode)
	KindDiag                     // Diag: switch health counters
)

// Msg is a result delivered to the game loop.
type Msg struct {
	Kind   Kind
	At     time.Time
	Status arduino.Status
	Events arduino.Events
	Hello  arduino.Hello
	Ack    arduino.Ack
	Input  arduino.Input
	Diag   arduino.Diag
	Port   string
	Cmd    string    // for KindAck: the command that was acknowledged
	Sent   time.Time // for KindAck: when that command was sent
	Err    error
}

// Timing. The firmware sends a line at least every 250 ms.
const (
	SilenceLimit    = time.Second
	startAckTimeout = 500 * time.Millisecond
	startTries      = 3
	replayEvery     = 300 * time.Millisecond
	maxBackoff      = time.Second
	// The link pings every PingEvery. That keeps the controller out of its
	// "host lost" chase, and proves commands are getting through: if no
	// ack of any kind arrives for AckLimit, the host→controller direction
	// is broken even though status lines still arrive, so reconnect.
	PingEvery  = time.Second
	AckLimit   = 4 * time.Second
	helloEvery = 2 * time.Second
)

// Opener opens a port; tests substitute a fake device.
type Opener func(path string) (io.ReadWriteCloser, error)

// Config describes how to reach the controller.
type Config struct {
	Port string // device path, or "auto"
	Open Opener // nil: arduino.Open
	Log  *journal.Journal
}

// BadLines is how many damaged lines have arrived, across all connections.
func (l *Link) BadLines() int64 { return l.bad.Load() }

type command struct {
	start  time.Duration // > 0: start a game of this length
	maxLit int           // with start: most lights lit at once (0: firmware default)
	stop   bool
	raw    string // a raw command, e.g. "test led 1 1"
}

// Link owns the connection goroutine.
type Link struct {
	cfg  Config
	cmds chan command
	msgs chan Msg

	nextID uint32
	boot   uint32 // last boot id seen; survives reconnects
	bad    atomic.Int64
}

// New creates a link; call Run in a goroutine.
func New(cfg Config) *Link {
	if cfg.Open == nil {
		cfg.Open = func(p string) (io.ReadWriteCloser, error) { return arduino.Open(p) }
	}
	return &Link{
		cfg:  cfg,
		cmds: make(chan command, 16),
		msgs: make(chan Msg, 256),
		// The firmware remembers the last start id until it reboots, and
		// it now survives app restarts, so ids must not restart at 1.
		nextID: rand.Uint32N(1<<30) + 1,
	}
}

// Start asks the controller to begin a game of length d with at most
// maxLit lights lit at once (0 leaves the firmware default).
func (l *Link) Start(d time.Duration, maxLit int) { l.queue(command{start: d, maxLit: maxLit}) }

// Stop asks the controller to end the current game.
func (l *Link) Stop() { l.queue(command{stop: true}) }

// Send queues a raw command (test mode); its ack arrives as KindAck.
func (l *Link) Send(cmd string) { l.queue(command{raw: cmd}) }

func (l *Link) queue(c command) {
	select {
	case l.cmds <- c:
	default:
		l.cfg.Log.Event("command_dropped", fmt.Sprintf("%+v", c))
	}
}

// Drain returns all messages received since the last call without blocking.
func (l *Link) Drain() []Msg {
	var out []Msg
	for {
		select {
		case m := <-l.msgs:
			out = append(out, m)
		default:
			return out
		}
	}
}

// send drops the message if the game loop has stalled, rather than
// blocking I/O behind rendering.
func (l *Link) send(m Msg) {
	if m.At.IsZero() {
		m.At = time.Now()
	}
	select {
	case l.msgs <- m:
	default:
		l.cfg.Log.Event("msg_dropped", m.Kind)
	}
}

func (l *Link) id() uint32 {
	l.nextID++
	if l.nextID == 0 {
		l.nextID = 1
	}
	return l.nextID
}

// Run connects and reconnects until ctx is cancelled.
func (l *Link) Run(ctx context.Context) {
	backoff := 100 * time.Millisecond
	for ctx.Err() == nil {
		began := time.Now()
		err := l.connectOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		up := time.Since(began)
		l.cfg.Log.Error("disconnect", err, map[string]any{"connected_ms": up.Milliseconds()})
		l.send(Msg{Kind: KindDisconnected, Err: err})
		if up > 5*time.Second {
			backoff = 100 * time.Millisecond
		}
		l.idle(ctx, backoff)
		backoff = min(backoff*2, maxBackoff)
	}
}

// idle waits between attempts, failing any start requested meanwhile.
func (l *Link) idle(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			return
		case c := <-l.cmds:
			if c.start > 0 {
				l.send(Msg{Kind: KindStartFailed, Err: fmt.Errorf("not connected to the controller")})
			}
		}
	}
}

// conn is the state of one connection.
type conn struct {
	*arduino.Conn
	l *Link

	lastLine time.Time
	game     uint32 // from the latest status
	haveSeq  bool
	lastSeq  uint32 // newest event delivered

	replayID       uint32 // replay sent, ack awaited (events dropped meanwhile)
	replayAccepted bool   // replay acked: take the next event whatever its seq
	lastReplay     time.Time

	start     *pendingStart
	rawAcks   map[uint32]rawCmd
	connected bool
	port      string
	lastPing  time.Time
	lastAck   time.Time
	lastHello time.Time
}

// rawCmd is a command sent with Send, awaiting its ack.
type rawCmd struct {
	cmd string
	at  time.Time
}

type pendingStart struct {
	id       uint32
	dur      time.Duration
	maxLit   int
	tries    int
	deadline time.Time
	acked    bool
	gameAt   uint32          // game number when the start was first sent
	seqAt    uint32          // newest event seq when the start was first sent
	held     []arduino.Event // events that arrive before the game is confirmed
}

func (l *Link) connectOnce(ctx context.Context) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("link panic: %v", p)
			l.cfg.Log.Event("panic", map[string]any{"panic": fmt.Sprint(p), "stack": string(debug.Stack())})
			log.Printf("link: %v\n%s", p, debug.Stack())
		}
	}()

	path := l.cfg.Port
	if path == "" || path == "auto" {
		if path, err = arduino.FindPort(); err != nil {
			return err
		}
	}
	l.cfg.Log.Event("open", map[string]any{"port": path})
	rwc, err := l.cfg.Open(path)
	if err != nil {
		return err
	}
	c := &conn{Conn: arduino.NewConnCounting(rwc, l.cfg.Log, &l.bad), l: l, rawAcks: map[uint32]rawCmd{}, port: path}
	defer c.Close()
	defer func() {
		if c.start != nil {
			l.send(Msg{Kind: KindStartFailed, Err: fmt.Errorf("connection lost while starting the game")})
		}
	}()

	if err := c.WaitReady(ctx); err != nil {
		return err
	}
	if err := c.Send("hello", 0); err != nil {
		return err
	}
	c.lastLine, c.lastAck, c.lastPing, c.lastHello = time.Now(), time.Now(), time.Now(), time.Now()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.Done:
			return fmt.Errorf("port closed: %w", c.Err())
		case line := <-c.Lines:
			c.lastLine = time.Now()
			if err := c.handle(line); err != nil {
				return err
			}
		case cmd := <-l.cmds:
			if err := c.command(cmd); err != nil {
				return err
			}
		case now := <-tick.C:
			if now.Sub(c.lastLine) > SilenceLimit {
				return fmt.Errorf("controller silent for %v", now.Sub(c.lastLine).Round(time.Millisecond))
			}
			if err := c.checkStart(now); err != nil {
				return err
			}
			if now.Sub(c.lastAck) > AckLimit {
				return fmt.Errorf("controller stopped acknowledging commands for %v", now.Sub(c.lastAck).Round(time.Millisecond))
			}
			if now.Sub(c.lastPing) >= PingEvery {
				c.lastPing = now
				if err := c.Send("ping", c.l.id()); err != nil {
					return err
				}
			}
		}
	}
}

func (c *conn) command(cmd command) error {
	switch {
	case cmd.start > 0:
		if c.start != nil {
			return nil // one at a time; the pending one will report
		}
		c.start = &pendingStart{id: c.l.id(), dur: cmd.start, maxLit: cmd.maxLit, gameAt: c.game, seqAt: c.lastSeq}
		return c.sendStart()
	case cmd.stop:
		return c.Send("stop", c.l.id())
	default:
		id := c.l.id()
		if len(c.rawAcks) > 64 {
			clear(c.rawAcks) // acks lost; don't grow forever
		}
		c.rawAcks[id] = rawCmd{cmd.raw, time.Now()}
		return c.Send(cmd.raw, id)
	}
}

func (c *conn) sendStart() error {
	p := c.start
	p.tries++
	p.deadline = time.Now().Add(startAckTimeout)
	if p.tries > 1 {
		c.l.cfg.Log.Event("start_retry", map[string]any{"id": p.id, "try": p.tries})
	}
	cmd := fmt.Sprintf("start %d", p.dur.Milliseconds())
	if p.maxLit > 0 {
		cmd += fmt.Sprintf(" %d", p.maxLit)
	}
	return c.Send(cmd, p.id)
}

func (c *conn) checkStart(now time.Time) error {
	p := c.start
	if p == nil || now.Before(p.deadline) {
		return nil
	}
	if !p.acked && p.tries < startTries {
		return c.sendStart() // same id: the firmware won't restart twice
	}
	c.start = nil
	err := fmt.Errorf("controller did not confirm the game start")
	c.l.cfg.Log.Error("start_failed", err, nil)
	c.l.send(Msg{Kind: KindStartFailed, Err: err})
	return nil
}

func (c *conn) checkBoot(boot uint32, m Msg) {
	l := c.l
	if l.boot != 0 && boot != l.boot {
		l.cfg.Log.Event("reboot", map[string]any{"old_boot": l.boot, "new_boot": boot, "cause": m.Hello.ResetCause})
		m.Kind = KindRebooted
		l.send(m)
		c.haveSeq = false
		c.replayID, c.replayAccepted = 0, false
	}
	l.boot = boot
}

func (c *conn) handle(line arduino.Line) error {
	switch line.Kind {
	case arduino.KindHello:
		c.checkBoot(line.Hello.Boot, Msg{Hello: line.Hello})
		if !c.connected {
			c.connected = true
			c.l.cfg.Log.Event("connect", line.Hello)
			c.l.send(Msg{Kind: KindConnected, Hello: line.Hello, Port: c.port})
		}

	case arduino.KindStatus:
		st := line.Status
		c.checkBoot(st.Boot, Msg{Status: st})
		if !c.connected && time.Since(c.OpenedAt()) > 2*time.Second {
			// The hello reply was lost; the status stream is proof enough.
			c.connected = true
			c.l.cfg.Log.Event("connect", nil)
			c.l.send(Msg{Kind: KindConnected, Port: c.port})
		}
		c.game = st.Game
		if st.State == arduino.StateWaiting && time.Since(c.lastHello) > helloEvery {
			// Booted, or fell back after a host silence: hello stops the
			// chase and re-announces the board.
			c.lastHello = time.Now()
			if err := c.Send("hello", 0); err != nil {
				return err
			}
		}
		switch {
		case !c.haveSeq:
			c.lastSeq, c.haveSeq = st.Seq, true
		case st.Seq < c.lastSeq:
			c.lastSeq = st.Seq // can't happen without a reboot; resync anyway
		case st.Seq > c.lastSeq:
			// The firmware sends events before the status that counts
			// them, so a status ahead of us means an event line was lost.
			if err := c.replay("status_ahead", st.Seq); err != nil {
				return err
			}
		}
		// The game is confirmed by the ack, or (if every ack was lost) by
		// the status showing a new game running.
		if p := c.start; p != nil && (p.acked || (st.Game != p.gameAt && (st.State == arduino.StatePlaying || st.State == arduino.StateFinished))) {
			c.start = nil
			c.l.cfg.Log.Event("game_started", map[string]any{"game": st.Game, "id": p.id})
			started := st
			started.Seq = p.seqAt
			c.l.send(Msg{Kind: KindStarted, Status: started})
			if len(p.held) > 0 {
				c.l.send(Msg{Kind: KindEvents, Events: arduino.Events{Game: st.Game, Latest: c.lastSeq, Events: p.held}})
			}
		} else {
			c.l.send(Msg{Kind: KindStatus, Status: st})
		}

	case arduino.KindEvent:
		e := line.Event
		switch {
		case !c.haveSeq:
			return nil
		case c.replayID != 0:
			return nil // the replay will resend it in order
		case e.Seq <= c.lastSeq:
			return nil // duplicate
		case e.Seq == c.lastSeq+1 || c.replayAccepted:
			if e.Seq != c.lastSeq+1 {
				// Replayed from the oldest event the controller still had.
				c.l.cfg.Log.Event("events_lost", map[string]any{"from": c.lastSeq + 1, "to": e.Seq - 1})
			}
			c.replayAccepted = false
			c.lastSeq = e.Seq
			if p := c.start; p != nil {
				// The new game isn't confirmed yet; keep its events until
				// it is, so the session doesn't drop them.
				p.held = append(p.held, e)
				return nil
			}
			c.l.send(Msg{Kind: KindEvents, Events: arduino.Events{Game: c.game, Latest: e.Seq, Events: []arduino.Event{e}}})
		default:
			return c.replay("gap", e.Seq)
		}

	case arduino.KindAck:
		a := line.Ack
		c.lastAck = time.Now()
		switch {
		case a.ID != 0 && a.ID == c.replayID:
			c.replayID, c.replayAccepted = 0, true
		case c.start != nil && a.ID == c.start.id:
			if a.OK {
				c.start.acked = true
				c.start.deadline = time.Now().Add(startAckTimeout)
			} else {
				err := fmt.Errorf("controller refused the game start: %s", a.Err)
				c.start = nil
				c.l.cfg.Log.Error("start_failed", err, nil)
				c.l.send(Msg{Kind: KindStartFailed, Err: err})
			}
		default:
			raw, ok := c.rawAcks[a.ID]
			delete(c.rawAcks, a.ID)
			if ok || !a.OK {
				c.l.send(Msg{Kind: KindAck, Ack: a, Cmd: raw.cmd, Sent: raw.at})
			}
		}

	case arduino.KindInput:
		c.l.send(Msg{Kind: KindInput, Input: line.Input})
	case arduino.KindDiag:
		c.l.send(Msg{Kind: KindDiag, Diag: line.Diag})
	}
	return nil
}

func (c *conn) replay(reason string, seen uint32) error {
	now := time.Now()
	// At most one replay in flight per interval; if its ack is lost, the
	// next status still shows the gap and the replay is sent again.
	if now.Sub(c.lastReplay) < replayEvery {
		return nil
	}
	c.lastReplay = now
	c.replayID = c.l.id()
	c.l.cfg.Log.Event("replay", map[string]any{"reason": reason, "from": c.lastSeq, "seen": seen})
	return c.Send(fmt.Sprintf("replay %d", c.lastSeq), c.replayID)
}
