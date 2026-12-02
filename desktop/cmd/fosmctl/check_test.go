package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/journal"
)

func rxLine(body string) string { return strings.TrimRight(string(arduino.Command(body, 0)), "\n") }

// Follow mode must build the whole picture from the app's log alone.
func TestFollowModeReadsAppLog(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	path := journal.Path("app")
	j, err := journal.OpenPath("app", path)
	if err != nil {
		t.Fatal(err)
	}
	c := &checker{pins: map[int]*pinState{}, followOnly: true, lightMode: "chase"}
	c.update() // starts following an empty log

	j.Event("open", map[string]any{"port": "/dev/ttyACM0"})
	j.Event("connect", arduino.Hello{Proto: 2, Board: "mega2560", Buttons: 6, Boot: 77, Version: "p2-test"})
	j.TX(strings.TrimRight(string(arduino.Command("ping", 41)), "\n"), nil)
	j.RX(rxLine("A 41 ok"), nil)
	j.RX(rxLine("S i 0 0 0 0 30000 0 0 0 0 0 0 900 4750 77 0 0"), nil) // all released
	j.RX(rxLine("S i 0 0 0 0 30000 0 0 0 0 4 0 900 5000 77 0 0"), nil) // button 3 pressed
	j.RX(rxLine("S i 0 0 0 0 30000 0 0 0 0 0 0 900 5250 77 0 0"), nil) // released
	j.Event("app_alive", map[string]any{"phase": "title", "game": 0, "score": 0, "tps": 60, "fps": 60})
	j.Event("display", map[string]any{"monitor": "HDMI-1", "size": "1920x1080", "external": true, "fullscreen": true})
	j.RX("garbage*00", os.ErrInvalid)
	j.Flush()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !c.haveStatus {
		c.update()
		time.Sleep(10 * time.Millisecond)
	}
	text := strings.Join(c.render(false), "\n")
	for _, want := range []string{
		"[  OK  ] Serial port            /dev/ttyACM0 (owned by the game app)",
		"[  OK  ] Firmware               p2-test on mega2560",
		"[  OK  ] Game loop",
		"[  OK  ] Game display           fullscreen on HDMI-1",
		"[  OK  ] Button 3 (D44)         1 clean presses",
		"[HUMAN ] Button 1 (D43)",
		"[ FAIL ] Damaged lines",
		"following the game app",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if c.lastAck.IsZero() {
		t.Errorf("round trip not measured")
	}

	// Rotation: the app renames the log and starts a new one.
	j.Close()
	if err := os.Rename(path, filepath.Join(filepath.Dir(path), "app.1.jsonl")); err != nil {
		t.Fatal(err)
	}
	j2, _ := journal.OpenPath("app", path)
	defer j2.Close()
	j2.Event("reboot", map[string]any{"cause": "wdt"})
	j2.Flush()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && c.reboots == 0 {
		c.update()
		time.Sleep(20 * time.Millisecond)
	}
	if c.reboots != 1 || c.lastCause != "wdt" {
		t.Errorf("reboot after rotation not seen: reboots=%d cause=%q", c.reboots, c.lastCause)
	}
}
