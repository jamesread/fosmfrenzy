package link

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/session"
)

// fakeDevice simulates the firmware's serial protocol over pipes. Games
// run for gameMs and produce one event every eventEvery.
type fakeDevice struct {
	t *testing.T

	mu         sync.Mutex
	boot       uint32
	state      string
	game       uint32
	score      int
	seq        uint32
	events     []string // all event lines (without checksum), by seq-1
	lastStart  uint32
	starts     int // games actually started
	startedAt  time.Time
	gameMs     int64
	uptime     time.Time
	silent     bool
	dropSeq    uint32 // event line with this seq is "lost" the first time
	dropAckFor string // first ack for a command starting with this is lost
	garbage    bool   // emit a junk line between statuses
	deaf       bool   // ignore every command (statuses keep flowing)

	toHost   *io.PipeWriter
	fromHost *io.PipeReader
	host     *hostEnd
	closed   chan struct{}
}

// hostEnd is the ReadWriteCloser the link sees.
type hostEnd struct {
	r    *io.PipeReader
	w    *io.PipeWriter
	once sync.Once
	dev  *fakeDevice
}

func (h *hostEnd) Read(p []byte) (int, error)  { return h.r.Read(p) }
func (h *hostEnd) Write(p []byte) (int, error) { return h.w.Write(p) }
func (h *hostEnd) Close() error {
	h.once.Do(func() {
		h.r.Close()
		h.w.Close()
		close(h.dev.closed)
	})
	return nil
}

func newFake(t *testing.T) *fakeDevice {
	return &fakeDevice{t: t, boot: 1234, state: "i", gameMs: 300, uptime: time.Now()}
}

// open is the link's Opener: each call is a fresh "connection" to the same
// running device (as with HUPCL cleared, no reset).
func (d *fakeDevice) open(string) (io.ReadWriteCloser, error) {
	hr, dw := io.Pipe()
	dr, hw := io.Pipe()
	d.mu.Lock()
	d.toHost, d.fromHost = dw, dr
	d.closed = make(chan struct{})
	d.host = &hostEnd{r: hr, w: hw, dev: d}
	h := d.host
	closed := d.closed
	d.mu.Unlock()
	go d.readCommands(dr)
	go d.run(dw, closed)
	return h, nil
}

func (d *fakeDevice) emit(w *io.PipeWriter, body string) {
	_, _ = w.Write(arduino.Command(body, 0)) // same framing as device lines
}

func (d *fakeDevice) statusLine() string {
	now := time.Now()
	el := int64(0)
	if d.state == "p" || d.state == "f" {
		el = min(now.Sub(d.startedAt).Milliseconds(), d.gameMs)
	}
	return fmt.Sprintf("S %s %d %d 0 0 %d %d %d 0 0 0 %d 100 %d %d 0 0",
		d.state, d.game, d.score, d.gameMs, el, d.gameMs-el, d.seq, now.Sub(d.uptime).Milliseconds(), d.boot)
}

func (d *fakeDevice) run(w *io.PipeWriter, closed chan struct{}) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var lastEvent time.Time
	for {
		select {
		case <-closed:
			return
		case <-tick.C:
		}
		d.mu.Lock()
		if d.silent {
			d.mu.Unlock()
			continue
		}
		var out []string
		if d.state == "p" {
			if time.Since(d.startedAt).Milliseconds() >= d.gameMs {
				d.state = "f"
			} else if time.Since(lastEvent) > 60*time.Millisecond {
				lastEvent = time.Now()
				d.seq++
				d.score++
				e := fmt.Sprintf("E %d h 1 %d 250", d.seq, time.Since(d.startedAt).Milliseconds())
				d.events = append(d.events, e)
				if d.seq != d.dropSeq {
					out = append(out, e)
				} else {
					d.dropSeq = 0 // lost once; a replay resends it
				}
			}
		}
		if d.garbage {
			out = append(out, "\x00\xffjunk*00")
		}
		out = append(out, d.statusLine())
		d.mu.Unlock()
		for _, l := range out {
			if strings.HasSuffix(l, "*00") {
				_, _ = w.Write([]byte(l + "\n"))
				continue
			}
			d.emit(w, l)
		}
	}
}

func (d *fakeDevice) readCommands(r *io.PipeReader) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if i := strings.LastIndexByte(line, '*'); i >= 0 {
			line = line[:i]
		}
		var id uint32
		if i := strings.Index(line, " #"); i >= 0 {
			n, _ := strconv.ParseUint(line[i+2:], 10, 32)
			id, line = uint32(n), line[:i]
		}
		f := strings.Fields(line)
		d.mu.Lock()
		if d.deaf {
			d.mu.Unlock()
			continue
		}
		w := d.toHost
		var out []string
		ack := fmt.Sprintf("A %d ok", id)
		switch f[0] {
		case "hello":
			out = append(out, ack, fmt.Sprintf("H fosm 2 fake 6 %d power 1", d.boot))
		case "start":
			if id == 0 || id != d.lastStart {
				d.lastStart = id
				d.starts++
				d.state, d.game, d.score = "p", d.game+1, 0
				d.startedAt = time.Now()
				if len(f) > 1 {
					d.gameMs, _ = strconv.ParseInt(f[1], 10, 64)
				}
			}
			out = append(out, ack)
		case "replay":
			from, _ := strconv.ParseUint(f[1], 10, 32)
			out = append(out, ack)
			for _, e := range d.events[from:] {
				out = append(out, e)
			}
		default:
			out = append(out, ack)
		}
		if d.dropAckFor != "" && strings.HasPrefix(line, d.dropAckFor) {
			d.dropAckFor = ""
			out = out[1:]
		}
		silent := d.silent
		d.mu.Unlock()
		if silent {
			continue // a hung controller answers nothing
		}
		for _, l := range out {
			d.emit(w, l)
		}
	}
}

// harness runs a Link against a fake device and collects messages.
type harness struct {
	t      *testing.T
	dev    *fakeDevice
	l      *Link
	cancel context.CancelFunc
	opens  int
	mu     sync.Mutex
}

func newHarness(t *testing.T, dev *fakeDevice) *harness {
	h := &harness{t: t, dev: dev}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.l = New(Config{Port: "/dev/fake", Open: func(p string) (io.ReadWriteCloser, error) {
		h.mu.Lock()
		h.opens++
		h.mu.Unlock()
		return dev.open(p)
	}})
	go h.l.Run(ctx)
	t.Cleanup(cancel)
	return h
}

// waitFor drains messages through fn until it returns true.
func (h *harness) waitFor(d time.Duration, what string, fn func(Msg) bool) {
	h.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		for _, m := range h.l.Drain() {
			if fn(m) {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %s", what)
}

// play runs one game through a Session the way the Ebiten loop does.
func (h *harness) play(d time.Duration) *session.Session {
	h.t.Helper()
	s := session.New(d)
	h.waitFor(2*time.Second, "connected", func(m Msg) bool { return m.Kind == KindConnected })
	s.RequestStart()
	h.l.Start(d, 0)
	h.waitFor(d+5*time.Second, "game end", func(m Msg) bool {
		switch m.Kind {
		case KindStarted:
			s.Started(m.At, m.Status)
		case KindStartFailed:
			h.t.Fatalf("start failed: %v", m.Err)
		case KindStatus:
			s.ApplyStatus(m.At, m.Status)
		case KindEvents:
			s.ApplyEvents(m.Events)
		}
		return s.Phase == session.Results && len(s.Events) >= s.Status.Score
	})
	return s
}

func TestFullGame(t *testing.T) {
	dev := newFake(t)
	s := newHarness(t, dev).play(300 * time.Millisecond)
	if s.Status.Score == 0 || len(s.Events) != s.Status.Score || s.LostEvents != 0 {
		t.Errorf("score=%d events=%d lost=%d", s.Status.Score, len(s.Events), s.LostEvents)
	}
}

func TestLostEventIsReplayed(t *testing.T) {
	dev := newFake(t)
	dev.dropSeq = 2
	s := newHarness(t, dev).play(400 * time.Millisecond)
	if s.LostEvents != 0 || len(s.Events) != s.Status.Score {
		t.Fatalf("lost=%d events=%d score=%d", s.LostEvents, len(s.Events), s.Status.Score)
	}
	for i, e := range s.Events {
		if e.Seq != s.Events[0].Seq+uint32(i) {
			t.Fatalf("events out of order: %+v", s.Events)
		}
	}
}

func TestStartRetryDoesNotRestartGame(t *testing.T) {
	dev := newFake(t)
	dev.dropAckFor = "start"
	newHarness(t, dev).play(300 * time.Millisecond)
	dev.mu.Lock()
	defer dev.mu.Unlock()
	if dev.starts != 1 {
		t.Errorf("game started %d times, want 1", dev.starts)
	}
}

func TestGarbageLinesAreHarmless(t *testing.T) {
	dev := newFake(t)
	dev.garbage = true
	s := newHarness(t, dev).play(300 * time.Millisecond)
	if s.Status.Score == 0 {
		t.Error("no score with garbage on the line")
	}
}

func TestSilenceReconnects(t *testing.T) {
	dev := newFake(t)
	h := newHarness(t, dev)
	h.waitFor(2*time.Second, "connected", func(m Msg) bool { return m.Kind == KindConnected })
	dev.mu.Lock()
	dev.silent = true
	dev.mu.Unlock()
	h.waitFor(3*time.Second, "disconnect", func(m Msg) bool { return m.Kind == KindDisconnected })
	dev.mu.Lock()
	dev.silent = false
	dev.mu.Unlock()
	h.waitFor(5*time.Second, "reconnect", func(m Msg) bool { return m.Kind == KindConnected })
	if h.opens < 2 {
		t.Errorf("opens = %d", h.opens)
	}
}

// A controller that still sends status lines but no longer hears commands
// (broken host→controller path) must be detected by the missing acks.
func TestMissingAcksReconnect(t *testing.T) {
	dev := newFake(t)
	h := newHarness(t, dev)
	h.waitFor(2*time.Second, "connected", func(m Msg) bool { return m.Kind == KindConnected })
	dev.mu.Lock()
	dev.dropAckFor = "ping"
	dev.deaf = true
	dev.mu.Unlock()
	h.waitFor(AckLimit+2*time.Second, "disconnect", func(m Msg) bool {
		return m.Kind == KindDisconnected && strings.Contains(m.Err.Error(), "acknowledging")
	})
}

func TestRebootIsReported(t *testing.T) {
	dev := newFake(t)
	h := newHarness(t, dev)
	h.waitFor(2*time.Second, "connected", func(m Msg) bool { return m.Kind == KindConnected })
	dev.mu.Lock()
	dev.boot = 999
	dev.mu.Unlock()
	h.waitFor(2*time.Second, "reboot", func(m Msg) bool { return m.Kind == KindRebooted })
}

// Set FOSM_SERIAL_PORT=auto (or a device path) to run against the real
// controller. Nobody needs to press anything; unpressed lights time out.
func TestFullGameAgainstHardware(t *testing.T) {
	port := os.Getenv("FOSM_SERIAL_PORT")
	if port == "" {
		t.Skip("FOSM_SERIAL_PORT not set")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := New(Config{Port: port})
	go l.Run(ctx)
	h := &harness{t: t, l: l}
	s := h.play(5 * time.Second)
	st := s.Status
	t.Logf("game %d: score=%d misses=%d expired=%d events=%d lost=%d max_loop_us=%d rx_errors=%d",
		st.Game, st.Score, st.Misses, st.Expired, len(s.Events), s.LostEvents, st.MaxLoopUs, st.RxErrors)
	if st.State != arduino.StateFinished || st.ElapsedMs != 5000 {
		t.Errorf("unexpected final status %+v", st)
	}
	if st.Expired == 0 {
		t.Error("expected at least one light to be shown in 5 s")
	}
	if s.LostEvents != 0 {
		t.Errorf("lost %d events", s.LostEvents)
	}
}
