package notify

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/hostinfo"
	"fosmfrenzy/internal/journal"
)

// flaky fails a fraction of sends, like a bad venue network.
type flaky struct {
	mu       sync.Mutex
	failRate float64
	got      []string
	attempts int
	down     bool
}

func (f *flaky) Name() string { return "flaky" }
func (f *flaky) Send(_ context.Context, title, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts++
	if f.down || rand.Float64() < f.failRate {
		return errors.New("network unreachable")
	}
	f.got = append(f.got, title+"\n"+body)
	return nil
}

func fastOutbox(t *testing.T, dir string, s Sender) *Outbox {
	o, err := NewOutbox(dir, []Sender{s}, nil)
	if err != nil {
		t.Fatal(err)
	}
	o.sleep = func(ctx context.Context, d time.Duration) bool { return sleepCtx(ctx, time.Millisecond) }
	return o
}

func TestOutboxDeliversEverythingOverALossyNetwork(t *testing.T) {
	f := &flaky{failRate: 0.6}
	o := fastOutbox(t, t.TempDir(), f)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go o.Run(ctx)
	for i := range 3 {
		_ = o.Add(Message{Created: time.Now(), Kind: "alert", Title: fmt.Sprintf("m%d", i), Body: "b"})
		time.Sleep(30 * time.Millisecond)
	}
	for ctx.Err() == nil && o.Pending() > 0 {
		time.Sleep(5 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	joined := strings.Join(f.got, "|")
	for i := range 3 {
		if !strings.Contains(joined, fmt.Sprintf("m%d", i)) {
			t.Errorf("m%d not delivered (attempts %d): %q", i, f.attempts, joined)
		}
	}
}

func TestOutboxSurvivesRestartAndCatchesUp(t *testing.T) {
	dir := t.TempDir()
	f := &flaky{down: true}
	o := fastOutbox(t, dir, f)
	ctx, cancel := context.WithCancel(context.Background())
	go o.Run(ctx)
	for i := range 6 {
		_ = o.Add(Message{Created: time.Now().Add(-time.Duration(10-i) * time.Minute), Kind: "summary", Title: fmt.Sprintf("s%d", i), Body: "x"})
	}
	time.Sleep(50 * time.Millisecond)
	cancel() // "crash" while the network is down

	f2 := &flaky{}
	o2 := fastOutbox(t, dir, f2)
	if o2.Pending() != 6 {
		t.Fatalf("pending after restart = %d", o2.Pending())
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	go o2.Run(ctx2)
	for ctx2.Err() == nil && o2.Pending() > 0 {
		time.Sleep(5 * time.Millisecond)
	}
	f2.mu.Lock()
	defer f2.mu.Unlock()
	if len(f2.got) != 1 || !strings.Contains(f2.got[0], "Catching up: 6") || !strings.Contains(f2.got[0], "s5") {
		t.Errorf("want one catch-up digest, got %q", f2.got)
	}
}

func TestTelegramErrors(t *testing.T) {
	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/botSECRET/sendMessage") || r.FormValue("chat_id") != "42" {
			t.Errorf("bad request %s chat %q", r.URL.Path, r.FormValue("chat_id"))
		}
		switch mode {
		case "ok":
			fmt.Fprint(w, `{"ok":true}`)
		case "slow":
			w.WriteHeader(429)
			fmt.Fprint(w, `{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":7}}`)
		case "bad":
			w.WriteHeader(400)
			fmt.Fprint(w, `{"ok":false,"description":"Bad Request: chat not found"}`)
		}
	}))
	defer srv.Close()
	ss, err := NewSenders("tgram://SECRET/42", nil)
	if err != nil {
		t.Fatal(err)
	}
	tg := ss[0].(*Telegram)
	tg.APIBase = srv.URL
	if strings.Contains(tg.Name(), "SECRET") {
		t.Error("name leaks the token")
	}
	mode = "ok"
	if err := tg.Send(context.Background(), "t", "b"); err != nil {
		t.Errorf("ok: %v", err)
	}
	mode = "slow"
	var ra RetryAfterError
	if err := tg.Send(context.Background(), "t", "b"); !errors.As(err, &ra) || ra.After != 7*time.Second {
		t.Errorf("429: %v", err)
	}
	mode = "bad"
	var pe PermanentError
	if err := tg.Send(context.Background(), "t", "b"); !errors.As(err, &pe) {
		t.Errorf("400: %v", err)
	}
	tg.APIBase = "http://127.0.0.1:1" // nothing listening
	if err := tg.Send(context.Background(), "t", "b"); err == nil || errors.As(err, &pe) || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("network error should be retryable and redacted: %v", err)
	}
}

func TestMultipleChatsAreSeparateSenders(t *testing.T) {
	ss, err := NewSenders("tgram://tok/1/2", nil)
	if err != nil || len(ss) != 2 || ss[0].Name() == ss[1].Name() {
		t.Fatalf("%v %v", ss, err)
	}
}

// ---- Monitor ----

type feeder struct {
	m *Monitor
	t time.Time
}

func (f *feeder) rec(after time.Duration, ev, line string, data any, errText string) {
	f.t = f.t.Add(after)
	f.m.Feed(journal.Record{TS: f.t.Format(time.RFC3339Nano), Ev: ev, Line: line, Data: data, Err: errText, Prog: "app"})
}

func (f *feeder) rx(after time.Duration, body string) {
	f.rec(after, "rx", strings.TrimRight(string(arduino.Command(body, 0)), "\n"), nil, "")
}

func roundtrip(v any) any { // what Data looks like after JSON decoding
	switch d := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, x := range d {
			switch n := x.(type) {
			case int:
				out[k] = float64(n)
			default:
				out[k] = n
			}
		}
		return out
	}
	return v
}

func titles(ms []Message) string {
	var s []string
	for _, m := range ms {
		s = append(s, m.Title)
	}
	return strings.Join(s, " | ")
}

func TestAlertsRaiseAndResolve(t *testing.T) {
	start := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	m := NewMonitor("[FF]", 15*time.Minute, State{}, start)
	f := &feeder{m: m, t: start}
	up := Host{AppPIDs: []int{100}, Power: hostinfo.OnMains, FreeBytes: 10 << 30}

	f.rec(0, "start", "", nil, "")
	f.rec(time.Second, "connect", "", nil, "")
	f.rec(0, "app_alive", "", roundtrip(map[string]any{"test_screen": false}), "")
	f.rec(0, "display", "", map[string]any{"external": true, "fullscreen": true}, "")
	if got := m.Tick(f.t, up); len(got) != 0 {
		t.Fatalf("healthy start alerted: %s", titles(got))
	}

	// Unplugged: alert only after boxDownAfter.
	f.rec(time.Second, "disconnect", "", nil, "port closed: EOF")
	f.rec(0, "app_alive", "", map[string]any{}, "")
	if got := m.Tick(f.t.Add(5*time.Second), up); len(got) != 0 {
		t.Fatalf("alerted too soon: %s", titles(got))
	}
	f.rec(10*time.Second, "app_alive", "", map[string]any{}, "")
	got := m.Tick(f.t.Add(6*time.Second), up)
	if !strings.Contains(titles(got), "Button box not connected") || !strings.Contains(got[0].Body, "port closed: EOF") {
		t.Fatalf("no box alert: %s", titles(got))
	}
	if again := m.Tick(f.t.Add(7*time.Second), up); len(again) != 0 {
		t.Fatalf("alert repeated: %s", titles(again))
	}
	f.rec(10*time.Second, "connect", "", nil, "")
	if got := m.Tick(f.t, up); !strings.Contains(titles(got), "✅ Button box connected again") {
		t.Fatalf("no resolve: %s", titles(got))
	}

	// App dies.
	down := Host{Power: hostinfo.OnMains, FreeBytes: 10 << 30}
	m.Tick(f.t.Add(time.Second), down)
	if got := m.Tick(f.t.Add(25*time.Second), down); !strings.Contains(titles(got), "Game app is not running") || !strings.Contains(got[0].Body, "make run") {
		t.Fatalf("no app-down alert: %s", titles(got))
	}

	// A stuck button.
	f.rec(30*time.Second, "start", "", nil, "")
	f.rec(time.Second, "connect", "", nil, "")
	f.rx(0, "S i 0 0 0 0 30000 0 0 0 0 8 0 900 5000 77 0 0") // button 4 down
	m.Tick(f.t, up)
	f.rx(0, "S i 0 0 0 0 30000 0 0 0 0 8 0 900 40000 77 0 0")
	if got := m.Tick(f.t.Add(35*time.Second), up); !strings.Contains(titles(got), "Button 4 is stuck down") {
		t.Fatalf("no stuck alert: %s", titles(got))
	}
}

func TestBacklogDoesNotReplayOldEvents(t *testing.T) {
	start := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	m := NewMonitor("[FF]", time.Hour, State{}, start)
	f := &feeder{m: m, t: start.Add(-time.Hour)} // records from before the notifier started
	f.rec(0, "reboot", "", map[string]any{"cause": "wdt"}, "")
	if got := m.Tick(start, Host{AppPIDs: []int{1}}); strings.Contains(titles(got), "restarted") {
		t.Fatalf("old reboot re-announced: %s", titles(got))
	}
	f.t = start.Add(time.Second)
	f.rec(0, "reboot", "", map[string]any{"cause": "wdt"}, "")
	if got := m.Tick(f.t, Host{AppPIDs: []int{1}}); !strings.Contains(titles(got), "Button box restarted") || !strings.Contains(got[0].Body, "wdt") {
		t.Fatalf("new reboot not announced: %s", titles(got))
	}
}

func TestSummaryFlagsADeadButton(t *testing.T) {
	start := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	m := NewMonitor("[FF]", 15*time.Minute, State{}, start)
	f := &feeder{m: m, t: start}
	f.rec(time.Second, "start", "", nil, "")
	f.rec(time.Second, "connect", "", nil, "")
	f.rx(0, "S i 0 0 0 0 30000 0 0 0 0 0 0 900 5000 77 0 0")
	seq := 0
	for g := range 3 {
		for b := 1; b <= 5; b++ { // buttons 1-5 score
			seq++
			f.rx(time.Second, fmt.Sprintf("E %d h %d 1000 300", seq, b))
		}
		seq++
		f.rx(time.Second, fmt.Sprintf("E %d t 6 2000 0", seq)) // button 6 only ever times out
		f.rec(time.Second, "session", "", map[string]any{"phase": "results", "score": float64(5 + g), "lost_events": float64(0)}, "")
	}
	got := m.Tick(start.Add(15*time.Minute), Host{AppPIDs: []int{1}, FreeBytes: -1})
	if len(got) != 1 || got[0].Kind != "summary" {
		t.Fatalf("want one summary, got %s", titles(got))
	}
	body := got[0].Body
	for _, want := range []string{"Games: 3", "best 7", "Today: 3 games", "Hits 15", "Button 6 lit 3 times but never scored", "box connected", "Next summary about 10:30"} {
		if !strings.Contains(body, want) {
			t.Errorf("summary missing %q:\n%s", want, body)
		}
	}
	// The next window starts empty, and the day total carries on.
	got = m.Tick(start.Add(30*time.Minute), Host{AppPIDs: []int{1}, FreeBytes: -1})
	if !strings.Contains(got[0].Body, "No games in this period") || !strings.Contains(got[0].Body, "Today: 3 games") {
		t.Errorf("second summary:\n%s", got[0].Body)
	}
}

// Mock mode games are not real play: they stay out of the summary, and
// mock mode left on raises an alert (the real buttons do nothing).
func TestMockModeGamesAndAlert(t *testing.T) {
	start := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	m := NewMonitor("[FF]", 15*time.Minute, State{}, start)
	f := &feeder{m: m, t: start}
	up := Host{AppPIDs: []int{100}, Power: hostinfo.OnMains, FreeBytes: 10 << 30}

	f.rec(0, "start", "", nil, "")
	f.rec(time.Second, "connect", "", nil, "")
	f.rec(0, "display", "", map[string]any{"external": true, "fullscreen": true}, "")
	f.rec(0, "app_alive", "", map[string]any{"mock": true}, "")
	f.rec(time.Second, "session", "", map[string]any{"phase": "results", "score": float64(40), "lost_events": float64(0), "mock": true}, "")
	f.rec(time.Second, "session", "", map[string]any{"phase": "results", "score": float64(9), "lost_events": float64(0)}, "")
	if got := m.Tick(f.t, up); len(got) != 0 {
		t.Fatalf("alerted at once: %s", titles(got))
	}
	for range 7 {
		f.rec(10*time.Second, "app_alive", "", map[string]any{"mock": true}, "")
	}
	got := m.Tick(f.t, up)
	if !strings.Contains(titles(got), "Mock mode is on") || !strings.Contains(got[0].Body, "F2") {
		t.Fatalf("no mock alert: %s", titles(got))
	}
	f.rec(time.Second, "app_alive", "", map[string]any{"mock": false}, "")
	if got := m.Tick(f.t, up); !strings.Contains(titles(got), "Mock mode is off") {
		t.Fatalf("no resolve: %s", titles(got))
	}

	got = m.Tick(start.Add(15*time.Minute), up)
	var body string
	for _, msg := range got {
		if msg.Kind == "summary" {
			body = msg.Body
		}
	}
	if !strings.Contains(body, "Games: 1") || !strings.Contains(body, "Today: 1 games") || strings.Contains(body, "40") {
		t.Errorf("summary counted the mock game:\n%s", body)
	}
}
