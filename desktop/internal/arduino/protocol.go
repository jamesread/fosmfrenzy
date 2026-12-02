// Package arduino speaks the FOSM Frenzy controller's serial line protocol.
//
// Every line is ASCII, ends in "*XX\n" (XOR of the bytes before '*', as two
// hex digits) and starts with a letter that says what it is:
//
//	H fosm <proto> <board> <buttons> <boot> <reset-cause> <reset-flags-hex> [<fw-version>]
//	S <st> <game> <score> <miss> <exp> <dur> <elapsed> <remain> <target>
//	  <ledmask> <pressmask> <seq> <maxloop_us> <uptime> <boot> <rxerr> <txdrop>
//	E <seq> <h|m|t> <button> <time_ms> <reaction_ms>
//	A <id> ok | A <id> err <reason...>
//	I <pin> <0|1> <uptime>
//	D <uptime> <raw edges ×6> <stable presses ×6>
//
// Commands go the other way as "<words> #<id>*XX\n"; see Command.
package arduino

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Game states reported by the firmware.
const (
	StateIdle     = "idle"
	StatePlaying  = "playing"
	StateFinished = "finished"
	StateTest     = "test"
	// StateWaiting: lights chasing, waiting for the app (at boot, or after
	// 10 s without any command from the host while no game is running).
	StateWaiting = "waiting"
)

// Event types reported by the firmware.
const (
	EventHit     = "hit"
	EventMiss    = "miss"
	EventTimeout = "timeout"
)

// ButtonCount is the number of buttons this app expects. The status line
// carries LED and press bitmasks for this many buttons.
const ButtonCount = 6

// ButtonPins are the switch input pins for buttons 1..6 (the numbers
// written on the box). They mirror BUTTON_PINS in fosmfrenzy.ino: change
// both together. Mapped by pressing each button (TESTPLAN T3, 2026-11-29);
// buttons 2 and 5 swapped places on the production board (p2-20261129e).
var ButtonPins = [ButtonCount]int{43, 45, 44, 42, 46, 47}

// ButtonForPin is the button number (1..6) wired to pin, or 0.
func ButtonForPin(pin int) int {
	for i, p := range ButtonPins {
		if p == pin {
			return i + 1
		}
	}
	return 0
}

// Button is the live state of one arcade button.
type Button struct {
	LED     bool
	Pressed bool
}

// Hello is the controller's identification, sent at boot and on request.
type Hello struct {
	Proto      int
	Board      string
	Buttons    int
	Boot       uint32 // random per boot; a change means the board restarted
	ResetCause string // wdt, brownout, ext, power or unknown
	ResetFlags string
	Version    string // firmware build, e.g. p2-20261129c ("" if older)
}

// Status is the controller's periodic state report (the link heartbeat).
type Status struct {
	State       string
	Game        uint32
	Score       int
	Misses      int
	Expired     int
	DurationMs  int64
	ElapsedMs   int64
	RemainingMs int64
	Target      int // 1-based; 0 when nothing is lit
	Buttons     []Button
	Seq         uint32 // latest event sequence number
	MaxLoopUs   int64
	UptimeMs    int64
	Boot        uint32
	RxErrors    int
	TxDropped   int
}

// Event is one hit, miss or timeout.
type Event struct {
	Seq    uint32
	Type   string
	Button int // 1-based
	TimeMs int64
	// ReactionMs is the reaction time for a hit. For a miss it is the time
	// since any light last switched: a few ms suggests electrical crosstalk.
	ReactionMs int64
}

// Events is a batch of events for the session (the link delivers them one
// at a time, but the session API takes a batch).
type Events struct {
	Game   uint32 // the game these events belong to
	Latest uint32
	Events []Event
}

// Ack answers a command.
type Ack struct {
	ID  uint32
	OK  bool
	Err string
}

// Input is a raw pin change reported in input test mode. Active means the
// pin reads LOW (a closed switch to GND).
type Input struct {
	Pin      int
	Active   bool
	UptimeMs int64
}

// Diag is the firmware's periodic switch health report: counters since
// boot, per button (index 0 = button 1).
type Diag struct {
	UptimeMs int64
	Edges    []int64 // raw input transitions, including bounce and noise
	Presses  []int64 // debounced presses
}

// Kind identifies a parsed line.
type Kind byte

const (
	KindHello  Kind = 'H'
	KindStatus Kind = 'S'
	KindEvent  Kind = 'E'
	KindAck    Kind = 'A'
	KindInput  Kind = 'I'
	KindDiag   Kind = 'D'
)

// Line is one parsed controller line; only the field for Kind is set.
type Line struct {
	Kind   Kind
	Hello  Hello
	Status Status
	Event  Event
	Ack    Ack
	Input  Input
	Diag   Diag
}

// ErrChecksum means the line was damaged or truncated.
var ErrChecksum = errors.New("bad checksum")

// Checksum is the XOR of all bytes in s.
func Checksum(s string) byte {
	var x byte
	for i := 0; i < len(s); i++ {
		x ^= s[i]
	}
	return x
}

// Command formats a command line with an optional id (0 for none) and a
// checksum, ready to write.
func Command(cmd string, id uint32) []byte {
	if id != 0 {
		cmd = fmt.Sprintf("%s #%d", cmd, id)
	}
	return fmt.Appendf(nil, "%s*%02X\n", cmd, Checksum(cmd))
}

// Parse verifies and decodes one line (with or without its trailing
// newline).
func Parse(raw string) (Line, error) {
	raw = strings.TrimRight(raw, "\r\n")
	star := strings.LastIndexByte(raw, '*')
	if star < 0 || len(raw)-star != 3 {
		return Line{}, ErrChecksum
	}
	want, err := strconv.ParseUint(raw[star+1:], 16, 8)
	if err != nil {
		return Line{}, ErrChecksum
	}
	body := raw[:star]
	// Bytes before a reset or reconnect can leave junk ahead of the line.
	if Checksum(body) != byte(want) {
		return Line{}, ErrChecksum
	}

	f := strings.Fields(body)
	if len(f) == 0 {
		return Line{}, errors.New("empty line")
	}
	p := fieldParser{f: f}
	var l Line
	switch f[0] {
	case "H":
		l.Kind = KindHello
		if len(f) < 8 || f[1] != "fosm" {
			return l, fmt.Errorf("bad hello %q", body)
		}
		l.Hello = Hello{
			Proto: p.int(2), Board: f[3], Buttons: p.int(4), Boot: p.u32(5),
			ResetCause: f[6], ResetFlags: f[7],
		}
		if len(f) > 8 {
			l.Hello.Version = f[8]
		}
	case "S":
		l.Kind = KindStatus
		// Newer firmware may append fields; older ones must all be there.
		if len(f) < 18 {
			return l, fmt.Errorf("bad status %q", body)
		}
		state, ok := stateNames[f[1]]
		if !ok {
			return l, fmt.Errorf("bad state %q", f[1])
		}
		leds, presses := p.int(10), p.int(11)
		buttons := make([]Button, ButtonCount)
		for i := range buttons {
			buttons[i] = Button{LED: leds&(1<<i) != 0, Pressed: presses&(1<<i) != 0}
		}
		l.Status = Status{
			State: state, Game: p.u32(2), Score: p.int(3), Misses: p.int(4),
			Expired: p.int(5), DurationMs: p.i64(6), ElapsedMs: p.i64(7),
			RemainingMs: p.i64(8), Target: p.int(9), Buttons: buttons,
			Seq: p.u32(12), MaxLoopUs: p.i64(13), UptimeMs: p.i64(14),
			Boot: p.u32(15), RxErrors: p.int(16), TxDropped: p.int(17),
		}
	case "E":
		l.Kind = KindEvent
		if len(f) != 6 {
			return l, fmt.Errorf("bad event %q", body)
		}
		typ, ok := eventNames[f[2]]
		if !ok {
			return l, fmt.Errorf("bad event type %q", f[2])
		}
		l.Event = Event{Seq: p.u32(1), Type: typ, Button: p.int(3),
			TimeMs: p.i64(4), ReactionMs: p.i64(5)}
	case "A":
		l.Kind = KindAck
		if len(f) < 3 {
			return l, fmt.Errorf("bad ack %q", body)
		}
		l.Ack = Ack{ID: p.u32(1), OK: f[2] == "ok"}
		if !l.Ack.OK {
			l.Ack.Err = strings.Join(f[3:], " ")
		}
	case "I":
		l.Kind = KindInput
		if len(f) != 4 {
			return l, fmt.Errorf("bad input %q", body)
		}
		l.Input = Input{Pin: p.int(1), Active: f[2] == "1", UptimeMs: p.i64(3)}
	case "D":
		l.Kind = KindDiag
		if len(f) < 2+2*ButtonCount {
			return l, fmt.Errorf("bad diag %q", body)
		}
		l.Diag = Diag{UptimeMs: p.i64(1), Edges: make([]int64, ButtonCount), Presses: make([]int64, ButtonCount)}
		for i := range ButtonCount {
			l.Diag.Edges[i] = p.i64(2 + i)
			l.Diag.Presses[i] = p.i64(2 + ButtonCount + i)
		}
	default:
		return l, fmt.Errorf("unknown line %q", body)
	}
	return l, p.err
}

var stateNames = map[string]string{
	"i": StateIdle, "p": StatePlaying, "f": StateFinished, "t": StateTest, "w": StateWaiting,
}

var eventNames = map[string]string{
	"h": EventHit, "m": EventMiss, "t": EventTimeout,
}

// fieldParser converts numeric fields, remembering the first error.
type fieldParser struct {
	f   []string
	err error
}

func (p *fieldParser) u64(i int) uint64 {
	v, err := strconv.ParseUint(p.f[i], 10, 32)
	if err != nil && p.err == nil {
		p.err = fmt.Errorf("field %d %q: %w", i, p.f[i], err)
	}
	return v
}

func (p *fieldParser) u32(i int) uint32 { return uint32(p.u64(i)) }
func (p *fieldParser) i64(i int) int64  { return int64(p.u64(i)) }
func (p *fieldParser) int(i int) int    { return int(p.u64(i)) }
