package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fosmfrenzy/internal/journal"
)

// The notification checks warn, and never fail, whatever state they find.
func TestNotifyChecksWarnNeverFail(t *testing.T) {
	state, conf := t.TempDir(), t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", conf)
	t.Setenv("FOSM_NOTIFY_URLS", "")
	now := time.Now()

	c := &checker{}
	lines := c.notifyChecks(now)
	want := map[string]level{"Notify config": lvWarn, "Notify delivery": lvWarn, "Notify outbox": lvOK}
	for _, l := range lines {
		if l.lv == lvFail {
			t.Fatalf("%s FAILs: %s", l.name, l.detail)
		}
		if w, ok := want[l.name]; ok && l.lv != w {
			t.Errorf("no config, no log: %s = %v (%s), want %v", l.name, l.lv, l.detail, w)
		}
	}

	// A delivery, then a retry: RETRYING.
	jl, err := journal.Open("notify")
	if err != nil {
		t.Fatal(err)
	}
	jl.Event("notify_sent", map[string]any{"to": "telegram:-1", "title": "[FF] 📊", "count": 1})
	jl.Error("notify_retry", errors.New("dial tcp: no route to host"), map[string]any{"to": "telegram:-1", "queued": 4})
	jl.Close()
	// Four messages waiting, the oldest 3 minutes old; one refused.
	dir := filepath.Join(state, "fosmfrenzy", "notify-outbox")
	for _, sub := range []string{"telegram_-1", "failed"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 4 {
		name := fmt.Sprintf("%020d-%04d.json", now.Add(-3*time.Minute).UnixNano()+int64(i), i)
		_ = os.WriteFile(filepath.Join(dir, "telegram_-1", name), []byte("{}"), 0o600)
	}
	_ = os.WriteFile(filepath.Join(dir, "failed", "1-0001.json"), []byte("{}"), 0o600)

	c.notify = notifyWatch{} // a fresh tailer finds the new log at once
	got := map[string]checkLine{}
	for _, l := range c.notifyChecks(now) {
		if l.lv == lvFail {
			t.Fatalf("%s FAILs: %s", l.name, l.detail)
		}
		got[l.name] = l
	}
	if d := got["Notify delivery"]; d.lv != lvWarn || !strings.Contains(d.detail, "RETRYING") || !strings.Contains(d.detail, "no route") {
		t.Errorf("delivery = %v %q", d.lv, d.detail)
	}
	if o := got["Notify outbox"]; o.lv != lvWarn || !strings.Contains(o.detail, "4 waiting") || !strings.Contains(o.detail, "1 refused") {
		t.Errorf("outbox = %v %q", o.lv, o.detail)
	}

	// Delivered again: delivery is OK.
	jl, _ = journal.Open("notify")
	jl.Event("notify_sent", map[string]any{"to": "telegram:-1", "title": "[FF] 📬 catch-up", "count": 4})
	jl.Close()
	c.notify = notifyWatch{} // a fresh tailer finds the new log at once
	for _, l := range c.notifyChecks(now.Add(time.Second)) {
		if l.name == "Notify delivery" && (l.lv != lvOK || !strings.Contains(l.detail, "catch-up")) {
			t.Errorf("after delivery: %v %q", l.lv, l.detail)
		}
	}
}
