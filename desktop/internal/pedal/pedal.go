// Package pedal reads a USB foot switch, so staff can start games without
// touching the laptop.
//
// Foot switches such as the PCsensor FootSwitch are USB keyboards that
// send one key (F8 out of the box). The app reads the switch's Linux
// input device directly rather than waiting for the key in the game
// window: that works whatever window has keyboard focus, and tells the
// switch apart from the laptop's keyboard. The user needs read access to
// /dev/input/event* (the input group).
package pedal

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"fosmfrenzy/internal/journal"
)

// Press is one foot switch press (the key going down).
type Press struct {
	At   time.Time
	Code uint16 // Linux key code (66 = F8)
}

// State is what the app shows and logs about the switch.
type State struct {
	Connected bool
	Device    string // /dev/input/by-id name
	Err       error  // why it isn't connected (nil = not found)
	Ever      bool   // connected at some point since the app started
}

// Retry is how often a missing or unplugged switch is looked for.
const Retry = 2 * time.Second

// Pedal watches for a foot switch and reports its presses.
type Pedal struct {
	cfg     string // "auto", "off" or a device path
	log     *journal.Journal
	presses chan Press

	mu sync.Mutex
	st State
}

// New returns a Pedal for cfg: "auto" finds a foot switch under
// /dev/input/by-id, "off" disables it, anything else is a device path.
// Nothing is read until Run.
func New(cfg string, jl *journal.Journal) *Pedal {
	return &Pedal{cfg: cfg, log: jl, presses: make(chan Press, 8)}
}

// Presses delivers presses. Nil-safe: a nil Pedal has no presses.
func (p *Pedal) Presses() <-chan Press {
	if p == nil {
		return nil
	}
	return p.presses
}

// State is the switch's current state. Nil-safe.
func (p *Pedal) State() State {
	if p == nil {
		return State{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st
}

// Connected reports whether the switch is being read now. Nil-safe.
func (p *Pedal) Connected() bool { return p.State().Connected }

// ByIDDir is where udev names input devices after their USB device.
var ByIDDir = "/dev/input/by-id"

// Find returns the foot switch's input device for cfg, or "" if none is
// plugged in.
func Find(cfg string) string {
	switch cfg {
	case "off":
		return ""
	case "", "auto":
	default:
		if _, err := os.Stat(cfg); err != nil {
			return ""
		}
		return cfg
	}
	paths, _ := filepath.Glob(filepath.Join(ByIDDir, "*-event-kbd"))
	for _, p := range paths {
		if IsFootSwitch(filepath.Base(p)) {
			return p
		}
	}
	return ""
}

// IsFootSwitch reports whether an input device name looks like a foot
// switch or pedal (not a keyboard).
func IsFootSwitch(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "footswitch") || strings.Contains(n, "foot_switch") ||
		strings.Contains(n, "foot-switch") || strings.Contains(n, "pedal")
}

// Probe opens the switch once, as `fosmctl check` does: the device found
// and whether this user can read it.
func Probe(cfg string) (string, error) {
	dev := Find(cfg)
	if dev == "" {
		return "", nil
	}
	f, err := os.Open(dev)
	if err != nil {
		return dev, err
	}
	f.Close()
	return dev, nil
}

// Run reads the switch until ctx ends, finding it again if it is
// unplugged.
func (p *Pedal) Run(ctx context.Context) {
	if p.cfg == "off" {
		return
	}
	lastErr := "-"
	for ctx.Err() == nil {
		dev := Find(p.cfg)
		var err error
		if dev != "" {
			err = p.read(ctx, dev)
		}
		if ctx.Err() != nil {
			return
		}
		p.set(func(s *State) { s.Connected, s.Err = false, err })
		if msg := errText(err, dev); msg != lastErr { // log changes only
			lastErr = msg
			p.log.Event("foot_switch", map[string]any{"state": "not_connected", "device": dev, "why": msg})
		}
		select {
		case <-ctx.Done():
		case <-time.After(Retry):
		}
	}
}

func errText(err error, dev string) string {
	switch {
	case dev == "":
		return "not plugged in"
	case errors.Is(err, os.ErrPermission):
		return "permission denied: add the user to the input group"
	case errors.Is(err, io.EOF) || err == nil:
		return "unplugged"
	}
	return err.Error()
}

// read reads one device until it fails or ctx ends.
func (p *Pedal) read(ctx context.Context, dev string) error {
	f, err := os.Open(dev)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { f.Close() })
	defer func() {
		if stop() {
			f.Close()
		}
	}()
	name := filepath.Base(dev)
	p.set(func(s *State) { *s = State{Connected: true, Device: name, Ever: true} })
	p.log.Event("foot_switch", map[string]any{"state": "connected", "device": name})

	buf := make([]byte, eventSize*16)
	for {
		n, err := f.Read(buf)
		for _, e := range parseEvents(buf[:n]) {
			if e.typ == evKey && e.value == 1 { // down; 2 is auto-repeat, 0 up
				select {
				case p.presses <- Press{At: time.Now(), Code: e.code}:
				default: // nobody reading: drop rather than block
				}
			}
		}
		if err != nil {
			return err
		}
	}
}

func (p *Pedal) set(f func(*State)) {
	p.mu.Lock()
	f(&p.st)
	p.mu.Unlock()
}

// Linux input_event: struct timeval (two longs), u16 type, u16 code,
// s32 value.
const (
	evKey     = 1
	longSize  = strconv.IntSize / 8
	eventSize = 2*longSize + 8
)

type event struct {
	typ, code uint16
	value     int32
}

func parseEvents(b []byte) []event {
	var out []event
	for len(b) >= eventSize {
		e := b[2*longSize:]
		out = append(out, event{
			typ:   binary.LittleEndian.Uint16(e[0:]),
			code:  binary.LittleEndian.Uint16(e[2:]),
			value: int32(binary.LittleEndian.Uint32(e[4:])),
		})
		b = b[eventSize:]
	}
	return out
}

// KeyName names common foot switch keys for the log and screens.
func KeyName(code uint16) string {
	switch {
	case code >= 59 && code <= 68: // F1-F10
		return fmt.Sprintf("F%d", code-58)
	case code == 87 || code == 88:
		return fmt.Sprintf("F%d", code-76)
	case code == 57:
		return "space"
	case code == 28:
		return "enter"
	}
	return fmt.Sprintf("key %d", code)
}
