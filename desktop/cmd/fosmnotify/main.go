// Command fosmnotify sends Telegram notifications about the game: a summary
// every 15 minutes (games, scores, per-button activity, link health) and
// instant alerts for faults someone on site can fix quickly (app not
// running or frozen, button box unplugged, a stuck button, laptop on
// battery, the test screen left open).
//
// It is deliberately separate from the game: it only reads the app's log
// (~/.local/state/fosmfrenzy/app.jsonl) and /proc, never the serial port,
// so a fault here can't affect play. Messages go through a persistent
// outbox with retries, so a flaky venue network delays them but doesn't
// lose them.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"fosmfrenzy/internal/hostinfo"
	"fosmfrenzy/internal/journal"
	"fosmfrenzy/internal/notify"
)

func main() {
	dryRun := flag.Bool("dry-run", false, "print notifications instead of sending them")
	test := flag.Bool("test", false, "queue a test notification, wait until it is delivered, then exit")
	summaryNow := flag.Bool("summary-now", false, "send a summary straight away (then carry on as normal)")
	every := flag.Duration("every", 0, "summary interval (overrides summary_minutes in notify.json)")
	flag.Parse()

	cfg, warning, err := notify.LoadConfig(notify.ConfigPath())
	if err != nil {
		log.Fatal(err)
	}
	if warning != "" {
		log.Print("warning: ", warning)
	}
	if *every > 0 {
		cfg.SummaryMinutes = int(every.Minutes())
	}

	jl, err := journal.Open("notify")
	if err != nil {
		log.Printf("debug log disabled: %v", err)
	}
	defer jl.Close()

	var senders []notify.Sender
	if *dryRun {
		senders = []notify.Sender{notify.Stdout{W: os.Stdout}}
	} else {
		client := notify.NewHTTPClient()
		for _, u := range cfg.URLs {
			s, err := notify.NewSenders(u, client)
			if err != nil {
				log.Fatalf("notification URL: %v", err)
			}
			senders = append(senders, s...)
		}
		if len(senders) == 0 {
			log.Fatalf("no notification URLs: put {\"urls\": [\"tgram://<bot-token>/<chat-id>\"]} in %s (chmod 600), or set FOSM_NOTIFY_URLS", notify.ConfigPath())
		}
	}
	for _, s := range senders {
		log.Printf("sending to %s", s.Name())
	}

	// A dry run keeps its own outbox and state, so it can never make the
	// real notifier think an alert was already sent.
	stateDir, suffix := journal.Dir(), ""
	if *dryRun {
		suffix = "-dryrun"
	}
	outbox, err := notify.NewOutbox(filepath.Join(stateDir, "notify"+suffix+"-outbox"), senders, jl)
	if err != nil {
		log.Fatal(err)
	}
	outbox.Prefix = cfg.Prefix
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go outbox.Run(ctx)

	if *test {
		host, _ := os.Hostname()
		_ = outbox.Add(notify.Message{Created: time.Now(), Kind: "test", Title: cfg.Prefix + " 🔔 test notification",
			Body: fmt.Sprintf("fosmnotify on %s can reach you. Summaries every %d minutes; alerts as they happen.", host, cfg.SummaryMinutes)})
		for ctx.Err() == nil && outbox.Pending() > 0 {
			time.Sleep(200 * time.Millisecond)
		}
		switch {
		case outbox.Rejected.Load() > 0:
			log.Fatalf("test notification REJECTED: %s\n(for \"chat not found\": add the bot to that group or channel, as an admin for a channel, and check the chat id)", outbox.LastReject())
		case outbox.Pending() == 0:
			log.Print("test notification delivered")
		}
		return
	}

	statePath := filepath.Join(stateDir, "notify"+suffix+"-state.json")
	mon := notify.NewMonitor(cfg.Prefix, cfg.SummaryEvery(), notify.LoadState(statePath), time.Now())
	if *summaryNow {
		mon.SummaryNow()
	}
	jl.Event("notify_start", map[string]any{"senders": len(senders), "summary_minutes": cfg.SummaryMinutes})
	run(ctx, mon, outbox, jl, statePath)
}

// run is the main loop: read the app's log, check the host, queue
// messages. A panic is logged and the loop carries on.
func run(ctx context.Context, mon *notify.Monitor, outbox *notify.Outbox, jl *journal.Journal, statePath string) {
	tail := journal.NewTailer(journal.Path("app"))
	defer tail.Close()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var host notify.Host
	var hostAt, savedAt time.Time
	for {
		func() {
			defer func() {
				if p := recover(); p != nil {
					jl.Event("panic", map[string]any{"panic": fmt.Sprint(p), "stack": string(debug.Stack())})
					log.Printf("panic: %v", p)
				}
			}()
			now := time.Now()
			for _, rec := range tail.Records("app") {
				mon.Feed(rec)
			}
			if now.Sub(hostAt) >= 2*time.Second {
				hostAt = now
				host = notify.Host{AppPIDs: hostinfo.FindApp(), Power: hostinfo.PowerState(), FreeBytes: hostinfo.FreeBytes(journal.Dir())}
			}
			for _, m := range mon.Tick(now, host) {
				if err := outbox.Add(m); err != nil {
					log.Printf("queue: %v", err)
				}
			}
			if now.Sub(savedAt) >= 5*time.Second {
				savedAt = now
				if err := notify.SaveState(statePath, mon.State()); err != nil {
					log.Printf("save state: %v", err)
				}
			}
		}()
		select {
		case <-ctx.Done():
			_ = notify.SaveState(statePath, mon.State())
			return
		case <-tick.C:
		}
	}
}
