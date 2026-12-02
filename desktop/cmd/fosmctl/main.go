// Command fosmctl tests and debugs the FOSM Frenzy controller over USB
// serial: drive the button lights, watch the switches, run a game, or
// watch the raw protocol. It cannot run while the game app holds the port;
// use the app's F1 test screen then.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"fosmfrenzy/internal/analyze"
	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/journal"
)

const usage = `usage: fosmctl [-port PATH] <command>

Lights (puts the controller in test mode until "off"):
  chase              light buttons 1→6 in turn until Ctrl-C
  led <1-6> <on|off> one light
  leds <on|off>      all six lights
  off                leave test mode (all lights off, idle)

Switches:
  inputs             report every change on pins D40-D49 until Ctrl-C

Live status board (start here):
  check [-once 3s]   refreshing OK/WARN/FAIL/HUMAN checks of the laptop, link,
                     controller, every switch and the spare pins; press each
                     button and confirm the lights by eye. Keeps going through
                     unplugging and rewiring. q quits.

Wiring checks:
  crosstalk [s]      flash the lights for s seconds (default 20) with nobody
                     touching the buttons; any input change is a fault

Game and diagnostics:
  hello              board, firmware, boot id, last reset cause (stops the boot chase)
  status             one status line, decoded
  game [ms]          play a game (default 10000) and print its events
  watch              print every line from the controller until Ctrl-C
  send <words...>    send a raw command and print the reply
  wdt                hang the firmware to prove the watchdog reboots it
  analyze [-since 90m|2026-11-29T10:00] [files]
                     report on JSONL logs (default: the app and fosmctl logs)

Every line sent and received is logged to ` + "`~/.local/state/fosmfrenzy/fosmctl.jsonl`" + `.
`

func main() {
	port := flag.String("port", "auto", "serial device, or auto")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if flag.Arg(0) == "analyze" {
		if err := analyze.Main(os.Stdout, flag.Args()[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "fosmctl:", err)
			os.Exit(1)
		}
		return
	}
	log, err := journal.Open("fosmctl")
	if err != nil {
		fmt.Fprintln(os.Stderr, "fosmctl: log disabled:", err)
	}
	if flag.Arg(0) == "check" {
		err = runCheck(*port, flag.Args()[1:], log)
	} else {
		err = run(*port, flag.Args(), log)
	}
	if err != nil {
		log.Error("error", err, nil)
	}
	log.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fosmctl:", err)
		os.Exit(1)
	}
}

type ctl struct {
	conn  *arduino.Conn
	lines chan arduino.Line
	id    uint32
	stop  chan os.Signal
	// interrupted is set once Ctrl-C has been seen.
	interrupted bool
}

func run(port string, args []string, log *journal.Journal) error {
	if port == "auto" {
		p, err := arduino.FindPort()
		if err != nil {
			return err
		}
		port = p
	}
	f, err := arduino.Open(port)
	if errors.Is(err, syscall.EBUSY) {
		return fmt.Errorf("%s is in use (is the game app running? use its F1 test screen)", port)
	}
	if err != nil {
		return err
	}
	log.Event("open", map[string]any{"port": port, "cmd": args})
	conn := arduino.NewConn(f, log)
	defer conn.Close()

	c := &ctl{conn: conn, lines: conn.Lines,
		id: uint32(time.Now().UnixNano()%1000000) + 1, stop: make(chan os.Signal, 1)}
	signal.Notify(c.stop, os.Interrupt, syscall.SIGTERM)

	// Never write before the board has been heard from (see WaitReady).
	if err := conn.WaitReady(context.Background()); err != nil {
		return err
	}
	// Only "hello" and "wdt" send hello: it also ends the boot-up chase,
	// which "status" and "watch" should be able to observe untouched.
	var h arduino.Hello
	if args[0] == "hello" || args[0] == "wdt" {
		if h, err = c.hello(); err != nil {
			return err
		}
	}

	switch cmd, rest := args[0], args[1:]; cmd {
	case "hello":
		fmt.Printf("board %s, %d buttons, protocol %d, firmware %s, boot id %d, last reset: %s (MCUSR %s)\n",
			h.Board, h.Buttons, h.Proto, h.Version, h.Boot, h.ResetCause, h.ResetFlags)
		fmt.Println("(hello also stops the boot-up light chase)")
		return nil
	case "status":
		if _, err := c.do("status"); err != nil {
			return err
		}
		st, err := c.nextStatus(time.Second)
		if err != nil {
			return err
		}
		printStatus(st)
		return nil
	case "chase":
		if _, err := c.do("test chase"); err != nil {
			return err
		}
		fmt.Println("chasing lights 1→6; Ctrl-C to stop")
		c.follow(func(l arduino.Line) {
			if l.Kind == arduino.KindStatus {
				fmt.Printf("\r%s", ledString(l.Status))
			}
		})
		fmt.Println()
		_, err := c.do("test off")
		return err
	case "led":
		if len(rest) != 2 {
			return errors.New("usage: led <1-6> <on|off>")
		}
		return c.lights("test led " + rest[0] + " " + rest[1])
	case "leds":
		if len(rest) != 1 {
			return errors.New("usage: leds <on|off>")
		}
		return c.lights("test leds " + rest[0])
	case "off":
		_, err := c.do("test off")
		return err
	case "inputs":
		if _, err := c.do("test inputs"); err != nil {
			return err
		}
		fmt.Println("watching D40-D49 (1 = LOW/closed); Ctrl-C to stop")
		c.follow(func(l arduino.Line) {
			if l.Kind != arduino.KindInput {
				return
			}
			in := l.Input
			label := "not a button pin"
			if b := arduino.ButtonForPin(in.Pin); b > 0 {
				label = fmt.Sprintf("button %d", b)
			}
			state := "released (HIGH)"
			if in.Active {
				state = "PRESSED (LOW)"
			}
			fmt.Printf("%9.3fs  D%d  %-16s  %s\n", float64(in.UptimeMs)/1000, in.Pin, label, state)
		})
		_, err := c.do("test off")
		return err
	case "crosstalk":
		secs := 20
		if len(rest) == 1 {
			if secs, err = strconv.Atoi(rest[0]); err != nil {
				return err
			}
		}
		return c.crosstalk(time.Duration(secs) * time.Second)
	case "game":
		ms := 10000
		if len(rest) == 1 {
			if ms, err = strconv.Atoi(rest[0]); err != nil {
				return err
			}
		}
		return c.game(ms)
	case "watch":
		c.follow(func(l arduino.Line) { fmt.Printf("%+v\n", pick(l)) })
		return nil
	case "send":
		a, err := c.do(strings.Join(rest, " "))
		fmt.Printf("ack %+v\n", a)
		if err != nil {
			return err
		}
		c.wait(500*time.Millisecond, func(l arduino.Line) bool {
			if l.Kind != arduino.KindStatus {
				fmt.Printf("%+v\n", pick(l))
			}
			return false
		})
		return nil
	case "wdt":
		boot := h.Boot
		if _, err := c.do("test wdt"); err != nil {
			return err
		}
		fmt.Println("firmware hung on purpose; waiting for the watchdog…")
		start := time.Now()
		var nh arduino.Hello
		ok := c.wait(8*time.Second, func(l arduino.Line) bool {
			nh = l.Hello
			return l.Kind == arduino.KindHello && l.Hello.Boot != boot
		})
		if !ok {
			return errors.New("no reboot seen within 8 s")
		}
		fmt.Printf("rebooted after %v: boot id %d, reset cause %s (MCUSR %s)\n",
			time.Since(start).Round(10*time.Millisecond), nh.Boot, nh.ResetCause, nh.ResetFlags)
		return nil
	default:
		flag.Usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

// wait feeds lines to fn until it returns true (→ true) or d passes.
func (c *ctl) wait(d time.Duration, fn func(arduino.Line) bool) bool {
	timeout := time.After(d)
	for {
		select {
		case l := <-c.lines:
			if fn(l) {
				return true
			}
		case <-timeout:
			return false
		case <-c.stop:
			c.interrupted = true
			return false
		}
	}
}

// follow feeds lines to fn until Ctrl-C or the port fails.
func (c *ctl) follow(fn func(arduino.Line)) {
	for {
		select {
		case l := <-c.lines:
			fn(l)
		case <-c.conn.Done:
			fmt.Fprintln(os.Stderr, "port closed:", c.conn.Err())
			return
		case <-c.stop:
			c.interrupted = true
			return
		}
	}
}

func (c *ctl) hello() (arduino.Hello, error) {
	var h arduino.Hello
	for try := 0; try < 3; try++ {
		if err := c.conn.Send("hello", 0); err != nil {
			return h, err
		}
		if c.wait(1500*time.Millisecond, func(l arduino.Line) bool {
			h = l.Hello
			return l.Kind == arduino.KindHello
		}) {
			return h, nil
		}
	}
	return h, errors.New("controller is not answering (wrong firmware, or wrong port?)")
}

// do sends a command with a fresh id and waits for its ack.
func (c *ctl) do(cmd string) (arduino.Ack, error) {
	c.id++
	id := c.id
	var a arduino.Ack
	if err := c.conn.Send(cmd, id); err != nil {
		return a, err
	}
	if !c.wait(time.Second, func(l arduino.Line) bool {
		a = l.Ack
		return l.Kind == arduino.KindAck && l.Ack.ID == id
	}) {
		return a, fmt.Errorf("%q: no reply", cmd)
	}
	if !a.OK {
		return a, fmt.Errorf("%q: %s", cmd, a.Err)
	}
	return a, nil
}

func (c *ctl) nextStatus(d time.Duration) (arduino.Status, error) {
	var st arduino.Status
	if !c.wait(d, func(l arduino.Line) bool {
		st = l.Status
		return l.Kind == arduino.KindStatus
	}) {
		return st, errors.New("no status received")
	}
	return st, nil
}

func (c *ctl) lights(cmd string) error {
	if _, err := c.do(cmd); err != nil {
		return err
	}
	// The status after the ack shows the new pattern.
	st, err := c.nextStatus(time.Second)
	if err != nil {
		return err
	}
	fmt.Println(ledString(st))
	fmt.Println(`(test mode stays on; run "fosmctl off" when done)`)
	return nil
}

func (c *ctl) game(ms int) error {
	if _, err := c.do(fmt.Sprintf("start %d", ms)); err != nil {
		return err
	}
	fmt.Printf("game of %d ms started; press the lit buttons\n", ms)
	var last arduino.Status
	done := c.wait(time.Duration(ms)*time.Millisecond+3*time.Second, func(l arduino.Line) bool {
		switch l.Kind {
		case arduino.KindEvent:
			e := l.Event
			extra := ""
			if e.Type == arduino.EventHit {
				extra = fmt.Sprintf("  reaction %d ms", e.ReactionMs)
			}
			fmt.Printf("%6.2fs  #%d %-7s button %d%s\n", float64(e.TimeMs)/1000, e.Seq, e.Type, e.Button, extra)
		case arduino.KindStatus:
			last = l.Status
			return l.Status.State == arduino.StateFinished
		}
		return false
	})
	if !done {
		_, _ = c.do("stop")
		return errors.New("game did not finish (stopped)")
	}
	printStatus(last)
	return nil
}

// crosstalk switches the lights in several patterns while watching every
// input. With nobody touching the buttons, any input change means the
// MOSFET board or LED wiring is coupling into the switch wiring (or an
// input is floating).
func (c *ctl) crosstalk(d time.Duration) error {
	if _, err := c.do("test inputs"); err != nil {
		return err
	}
	defer c.do("test off")
	fmt.Printf("crosstalk check for %v: DON'T touch the buttons\n", d)

	// Collect input changes, skipping the initial snapshot of every pin.
	snapshot := map[int]bool{}
	c.wait(300*time.Millisecond, func(l arduino.Line) bool {
		if l.Kind == arduino.KindInput {
			snapshot[l.Input.Pin] = l.Input.Active
		}
		return false
	})
	for pin, active := range snapshot {
		if active {
			fmt.Printf("  warning: D%d already reads LOW (closed or shorted)\n", pin)
		}
	}

	type step struct {
		name string
		cmds []string
	}
	var steps []step
	steps = append(steps, step{"all on", []string{"test leds 1"}}, step{"all off", []string{"test leds 0"}})
	for i := 1; i <= arduino.ButtonCount; i++ {
		steps = append(steps,
			step{fmt.Sprintf("light %d on", i), []string{fmt.Sprintf("test led %d 1", i)}},
			step{fmt.Sprintf("light %d off", i), []string{fmt.Sprintf("test led %d 0", i)}})
	}

	changes := 0
	deadline := time.Now().Add(d)
	rounds := 0
	for time.Now().Before(deadline) {
		rounds++
		for _, st := range steps {
			for _, cmd := range st.cmds {
				if _, err := c.do(cmd); err != nil {
					return err
				}
			}
			// Watch for 60 ms after each switch.
			c.wait(60*time.Millisecond, func(l arduino.Line) bool {
				if l.Kind == arduino.KindInput {
					changes++
					label := "not a button pin"
					if b := arduino.ButtonForPin(l.Input.Pin); b > 0 {
						label = fmt.Sprintf("button %d", b)
					}
					fmt.Printf("  FAULT: D%d (%s) went %v right after %q\n", l.Input.Pin, label,
						map[bool]string{true: "LOW", false: "HIGH"}[l.Input.Active], st.name)
				}
				return false
			})
			if c.interrupted {
				deadline = time.Now()
				break
			}
		}
	}
	if changes == 0 {
		fmt.Printf("PASS: %d rounds of %d light switches, no input changes\n", rounds, len(steps))
		return nil
	}
	return fmt.Errorf("FAIL: %d input changes during %d rounds", changes, rounds)
}

func ledString(st arduino.Status) string {
	var b strings.Builder
	b.WriteString("lights ")
	for i, btn := range st.Buttons {
		mark := "○"
		if btn.LED {
			mark = "●"
		}
		fmt.Fprintf(&b, "%d%s ", i+1, mark)
	}
	return b.String()
}

func printStatus(st arduino.Status) {
	fmt.Printf("state %s, game %d: score %d, misses %d, timeouts %d (%d/%d ms)\n",
		st.State, st.Game, st.Score, st.Misses, st.Expired, st.ElapsedMs, st.DurationMs)
	pressed := []string{}
	for i, b := range st.Buttons {
		if b.Pressed {
			pressed = append(pressed, strconv.Itoa(i+1))
		}
	}
	fmt.Printf("%s  pressed [%s]  target %d\n", ledString(st), strings.Join(pressed, " "), st.Target)
	fmt.Printf("seq %d, max loop %d µs, uptime %.1f s, boot %d, rx errors %d, tx dropped %d\n",
		st.Seq, st.MaxLoopUs, float64(st.UptimeMs)/1000, st.Boot, st.RxErrors, st.TxDropped)
}

func pick(l arduino.Line) any {
	switch l.Kind {
	case arduino.KindHello:
		return l.Hello
	case arduino.KindStatus:
		return l.Status
	case arduino.KindEvent:
		return l.Event
	case arduino.KindAck:
		return l.Ack
	default:
		return l.Input
	}
}
