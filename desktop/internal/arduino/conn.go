package arduino

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fosmfrenzy/internal/journal"
)

// MaxLineBytes caps one incoming line; longer input is discarded as noise.
const MaxLineBytes = 512

// ReadyTimeout is how long to wait for the first good line after opening.
// Opening the port can reset the board (only the first time after power
// up), and the Mega's bootloader then needs about two seconds.
const ReadyTimeout = 4 * time.Second

// staleWindow: lines arriving this soon after opening may be stale (left in
// USB buffers from before) and don't prove the board is running now.
const staleWindow = 50 * time.Millisecond

// writeTimeout bounds a write so a wedged USB device can't hang the caller.
const writeTimeout = 500 * time.Millisecond

// Conn is an open, journalled connection to the controller. One goroutine
// reads and parses lines into Lines; Send may be called from any goroutine.
type Conn struct {
	rwc    io.ReadWriteCloser
	log    *journal.Journal
	wmu    sync.Mutex
	once   sync.Once
	closed chan struct{}

	// Lines delivers every good line in order.
	Lines chan Line
	// Done is closed when the reader stops; Err then says why.
	Done chan struct{}
	err  error

	openedAt  time.Time
	ready     chan struct{}
	readyOnce sync.Once
	// BadLines counts lines that failed to parse, after the first.
	badMu    sync.Mutex
	badLines int
	bad      *atomic.Int64
}

// NewConn starts reading from rwc. The caller must call Close.
func NewConn(rwc io.ReadWriteCloser, log *journal.Journal) *Conn {
	return NewConnCounting(rwc, log, nil)
}

// NewConnCounting is NewConn that also adds each damaged line to bad,
// which may be shared across connections (nil for none).
func NewConnCounting(rwc io.ReadWriteCloser, log *journal.Journal, bad *atomic.Int64) *Conn {
	c := &Conn{
		rwc:    rwc,
		log:    log,
		Lines:  make(chan Line, 256),
		Done:   make(chan struct{}),
		ready:  make(chan struct{}),
		closed: make(chan struct{}),

		openedAt: time.Now(),
		bad:      bad,
	}
	go c.read()
	return c
}

func (c *Conn) read() {
	defer close(c.Done)
	r := bufio.NewReaderSize(c.rwc, MaxLineBytes)
	first := true
	for {
		raw, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			c.log.RX(string(raw), errors.New("line too long; discarded"))
			c.countBad()
			// Skip to the end of this overlong line.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			if err == nil {
				continue
			}
		}
		if err != nil {
			c.err = err
			return
		}
		s := string(bytes.TrimRight(raw, "\r\n"))
		l, perr := Parse(s)
		switch {
		case perr == nil:
			first = false
			c.log.RX(s, nil)
			if time.Since(c.openedAt) >= staleWindow {
				c.readyOnce.Do(func() { close(c.ready) })
			}
			select {
			case c.Lines <- l:
			case <-c.closed:
				return
			}
		case first || time.Since(c.openedAt) < staleWindow:
			// The board talks continuously, so the first bytes after an
			// open are usually the tail of a line. Expected; not an error.
			first = false
			c.log.RXSync(s)
		default:
			c.log.RX(s, perr)
			c.countBad()
		}
	}
}

func (c *Conn) countBad() {
	c.badMu.Lock()
	c.badLines++
	if c.bad != nil {
		c.bad.Add(1)
	}
	c.badMu.Unlock()
}

// BadLines is how many damaged lines have been received (not counting the
// partial line right after opening).
func (c *Conn) BadLines() int {
	c.badMu.Lock()
	defer c.badMu.Unlock()
	return c.badLines
}

// OpenedAt is when the connection was created.
func (c *Conn) OpenedAt() time.Time { return c.openedAt }

// Err is why the reader stopped (valid after Done is closed).
func (c *Conn) Err() error { return c.err }

// WaitReady waits for the first good line, then sends a bare newline.
//
// Nothing is written before the board has been heard from: bytes sent
// while the Mega's bootloader runs keep it in the bootloader, and bytes
// sent within a few ms of opening are sometimes garbled by the USB serial
// chip (it injects fragments of the board's own output). The newline ends
// any such fragment as a line of its own, so it can't corrupt the next
// real command.
func (c *Conn) WaitReady(ctx context.Context) error {
	t := time.NewTimer(ReadyTimeout)
	defer t.Stop()
	select {
	case <-c.ready:
	case <-c.Done:
		return c.stoppedErr()
	case <-t.C:
		return errors.New("controller silent after opening the port (wrong firmware, or stuck in the bootloader?)")
	case <-ctx.Done():
		return ctx.Err()
	}
	c.log.Event("ready", nil)
	return c.writeRaw([]byte("\n"), "")
}

func (c *Conn) stoppedErr() error {
	if c.err != nil {
		return c.err
	}
	return io.EOF
}

// Send writes one command, with an id (0 for none) and checksum.
func (c *Conn) Send(cmd string, id uint32) error {
	b := Command(cmd, id)
	return c.writeRaw(b, strings.TrimRight(string(b), "\n"))
}

func (c *Conn) writeRaw(b []byte, logLine string) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if d, ok := c.rwc.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = d.SetWriteDeadline(time.Now().Add(writeTimeout))
	}
	_, err := c.rwc.Write(b)
	if logLine == "" {
		logLine = strings.TrimRight(string(b), "\n")
		if logLine == "" {
			logLine = `\n`
		}
	}
	c.log.TX(logLine, err)
	return err
}

// Close closes the port, which also stops the reader.
func (c *Conn) Close() error {
	var err error
	c.once.Do(func() {
		c.log.Event("close", nil)
		close(c.closed)
		err = c.rwc.Close()
	})
	return err
}
