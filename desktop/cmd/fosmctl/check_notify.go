package main

// The "Notifications" section of fosmctl check: is fosmnotify running, is
// it configured, is it getting messages out. Notifications never affect the
// game, so nothing here is worse than WARN.
//
// Everything comes from files fosmnotify already writes (its JSONL log and
// its outbox directory); check sends nothing to the network and never shows
// the bot token.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"fosmfrenzy/internal/hostinfo"
	"fosmfrenzy/internal/journal"
	"fosmfrenzy/internal/notify"
)

const (
	// A summary goes out every summary_minutes, so a healthy notifier
	// delivers at least that often; allow this much slack on top.
	deliverySlack = 5 * time.Minute
	// Messages waiting longer than this mean delivery is stuck.
	outboxStuck = time.Minute
	// Messages refused in the last this long are reported.
	failedRecent = 24 * time.Hour
)

// notifyWatch is what check learns from fosmnotify's log.
type notifyWatch struct {
	tail       *journal.Tailer
	lastSent   time.Time
	sentTitle  string
	lastRetry  time.Time
	retryErr   string
	retryQueue int
	lines      []checkLine
	at         time.Time
}

func (c *checker) notifyChecks(now time.Time) []checkLine {
	w := &c.notify
	if w.lines != nil && now.Sub(w.at) < hostEvery {
		return w.lines
	}
	w.read()
	cfg, cfgLine := notifyConfigCheck()
	pids := hostinfo.FindProcess(hostinfo.NotifierName)
	w.lines = []checkLine{
		notifierProcessCheck(pids),
		cfgLine,
		w.deliveryCheck(now, len(pids) > 0, cfg.SummaryEvery()),
		outboxCheck(now),
	}
	w.at = now
	return w.lines
}

// read takes in new records from fosmnotify's log.
func (w *notifyWatch) read() {
	if w.tail == nil {
		w.tail = journal.NewTailer(journal.Path("notify"))
	}
	for _, rec := range w.tail.Records("notify") {
		data, _ := rec.Data.(map[string]any)
		if to, _ := data["to"].(string); to == "stdout" {
			continue // a -dry-run
		}
		ts, err := time.Parse(time.RFC3339Nano, rec.TS)
		if err != nil {
			continue
		}
		switch rec.Ev {
		case "notify_sent":
			w.lastSent = ts
			w.sentTitle, _ = data["title"].(string)
		case "notify_retry":
			w.lastRetry, w.retryErr = ts, rec.Err
			q, _ := data["queued"].(float64)
			w.retryQueue = int(q)
		}
	}
}

func notifierProcessCheck(pids []int) checkLine {
	l := checkLine{name: "Notifier", lv: lvWarn}
	switch {
	case len(pids) == 0:
		l.detail = "NOT RUNNING: no Telegram alerts (start it in tmux: make notify)"
	case len(pids) > 1:
		l.detail = fmt.Sprintf("%d copies running %v: messages will be sent twice", len(pids), pids)
	case slices.Contains(hostinfo.Args(pids[0]), "-dry-run"):
		l.detail = fmt.Sprintf("pid %d is a -dry-run: nothing is sent", pids[0])
	default:
		l.lv, l.detail = lvOK, fmt.Sprintf("running (pid %d)", pids[0])
	}
	return l
}

// notifyConfigCheck validates notify.json the way fosmnotify reads it.
// Destinations are shown by name only (never the token).
func notifyConfigCheck() (notify.Config, checkLine) {
	l := checkLine{name: "Notify config", lv: lvWarn}
	path := notify.ConfigPath()
	cfg, warning, err := notify.LoadConfig(path)
	if err != nil {
		l.detail = shortText(err.Error())
		return cfg, l
	}
	if len(cfg.URLs) == 0 {
		l.detail = "no destinations: add a tgram:// URL to " + path
		return cfg, l
	}
	var names []string
	for _, u := range cfg.URLs {
		s, err := notify.NewSenders(u, nil)
		if err != nil {
			l.detail = "bad URL: " + shortText(err.Error())
			return cfg, l
		}
		for _, x := range s {
			names = append(names, x.Name())
		}
	}
	if warning != "" {
		l.detail = "readable by other users: chmod 600 " + path
		return cfg, l
	}
	l.lv = lvOK
	l.detail = fmt.Sprintf("%s · prefix %q · summary every %d min", strings.Join(names, ", "), cfg.Prefix, cfg.SummaryMinutes)
	return cfg, l
}

func (w *notifyWatch) deliveryCheck(now time.Time, running bool, every time.Duration) checkLine {
	l := checkLine{name: "Notify delivery", lv: lvOK}
	ago := func(t time.Time) string {
		return fmt.Sprintf("%s (%v ago)", t.Local().Format("15:04"), now.Sub(t).Round(time.Second))
	}
	switch {
	case w.lastRetry.After(w.lastSent):
		l.lv = lvWarn
		l.detail = fmt.Sprintf("RETRYING at %s, %d queued: %s", ago(w.lastRetry), w.retryQueue, shortText(w.retryErr))
		if !w.lastSent.IsZero() {
			l.detail += " · last delivered " + ago(w.lastSent)
		}
	case w.lastSent.IsZero():
		l.lv, l.detail = lvWarn, "nothing delivered yet (make notify-test checks the bot and chat)"
	case running && now.Sub(w.lastSent) > every+deliverySlack:
		l.lv = lvWarn
		l.detail = fmt.Sprintf("nothing delivered since %s; a summary was due every %v (network down? notifier stuck?)", ago(w.lastSent), every)
	default:
		l.detail = "last delivered " + ago(w.lastSent) + ": " + w.sentTitle
	}
	return l
}

// outboxCheck counts what is waiting in fosmnotify's outbox, and what a
// destination refused for good (moved to failed/).
func outboxCheck(now time.Time) checkLine {
	l := checkLine{name: "Notify outbox", lv: lvOK, detail: "empty"}
	dir := filepath.Join(journal.Dir(), "notify-outbox")
	queued, _ := filepath.Glob(filepath.Join(dir, "*", "*.json"))
	waiting, oldest := 0, time.Time{}
	for _, q := range queued {
		if filepath.Base(filepath.Dir(q)) == "failed" {
			continue
		}
		waiting++
		// Names start with the message's creation time in Unix nanoseconds.
		if ns, err := strconv.ParseInt(strings.SplitN(filepath.Base(q), "-", 2)[0], 10, 64); err == nil {
			if t := time.Unix(0, ns); oldest.IsZero() || t.Before(oldest) {
				oldest = t
			}
		}
	}
	var parts []string
	if waiting > 0 {
		age := now.Sub(oldest)
		parts = append(parts, fmt.Sprintf("%d waiting, oldest %v", waiting, age.Round(time.Second)))
		if age > outboxStuck {
			l.lv = lvWarn
		}
	}
	failed, _ := filepath.Glob(filepath.Join(dir, "failed", "*.json"))
	recent := 0
	for _, f := range failed {
		if info, err := os.Stat(f); err == nil && now.Sub(info.ModTime()) < failedRecent {
			recent++
		}
	}
	if recent > 0 {
		l.lv = lvWarn
		parts = append(parts, fmt.Sprintf("%d refused by Telegram in the last day (see notify.jsonl; delete %s/failed/* to clear)", recent, dir))
	}
	if len(parts) > 0 {
		l.detail = strings.Join(parts, " · ")
	}
	return l
}

func shortText(s string) string {
	if len(s) > 90 {
		return s[:87] + "…"
	}
	return s
}
