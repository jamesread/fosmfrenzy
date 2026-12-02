package pedal

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fosmfrenzy/internal/journal"
)

func rawEvent(typ, code uint16, value int32) []byte {
	b := make([]byte, eventSize)
	e := b[2*longSize:]
	binary.LittleEndian.PutUint16(e[0:], typ)
	binary.LittleEndian.PutUint16(e[2:], code)
	binary.LittleEndian.PutUint32(e[4:], uint32(value))
	return b
}

// press is what the PCsensor FootSwitch sends for one F8 press, held
// long enough to auto-repeat.
func press() []byte {
	var b []byte
	for _, v := range []int32{1, 2, 2, 0} {
		b = append(b, rawEvent(4, 4, 458817)...) // MSC_SCAN
		b = append(b, rawEvent(evKey, 66, v)...)
		b = append(b, rawEvent(0, 0, 0)...) // SYN
	}
	return b
}

func TestParseEvents(t *testing.T) {
	ev := parseEvents(append(press(), 1, 2, 3)) // trailing partial event ignored
	if len(ev) != 12 || ev[1] != (event{evKey, 66, 1}) || ev[10] != (event{evKey, 66, 0}) {
		t.Fatalf("events %+v", ev)
	}
}

func TestFindAndName(t *testing.T) {
	dir := t.TempDir()
	old := ByIDDir
	ByIDDir = dir
	defer func() { ByIDDir = old }()
	for _, n := range []string{"usb-Logitech_USB_Keyboard-event-kbd", "usb-PCsensor_FootSwitch-event-mouse"} {
		os.WriteFile(filepath.Join(dir, n), nil, 0o600)
	}
	if got := Find("auto"); got != "" {
		t.Errorf("found %q without a foot switch", got)
	}
	sw := filepath.Join(dir, "usb-PCsensor_FootSwitch-event-kbd")
	os.WriteFile(sw, nil, 0o600)
	if got := Find("auto"); got != sw {
		t.Errorf("auto found %q", got)
	}
	if Find("off") != "" || Find(filepath.Join(dir, "nope")) != "" {
		t.Error("off or a missing path found something")
	}
	if KeyName(66) != "F8" || KeyName(88) != "F12" || KeyName(30) != "key 30" {
		t.Error("key names")
	}
}

func TestRunDeliversPressesOnly(t *testing.T) {
	dev := filepath.Join(t.TempDir(), "pedal")
	if err := os.WriteFile(dev, append(press(), press()...), 0o600); err != nil {
		t.Fatal(err)
	}
	jl, _ := journal.OpenPath("test", filepath.Join(t.TempDir(), "log.jsonl"))
	p := New(dev, jl)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)
	for i := range 2 {
		select {
		case pr := <-p.Presses():
			if pr.Code != 66 {
				t.Errorf("press %d code %d", i, pr.Code)
			}
		case <-time.After(time.Second):
			t.Fatalf("press %d not delivered", i)
		}
	}
	select {
	case pr := <-p.Presses():
		t.Errorf("repeat or release delivered as a press: %+v", pr)
	case <-time.After(100 * time.Millisecond):
	}
	// The file ends (as an unplug does): not connected, but seen once.
	deadline := time.Now().Add(time.Second)
	for p.Connected() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := p.State(); st.Connected || !st.Ever {
		t.Errorf("state after unplug %+v", st)
	}
	var nilP *Pedal
	if nilP.Connected() || nilP.Presses() != nil {
		t.Error("nil pedal")
	}
}
