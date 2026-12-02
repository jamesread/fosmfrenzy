package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fosmfrenzy/internal/journal"
)

// Message is one notification.
type Message struct {
	Created time.Time `json:"created"`
	Kind    string    `json:"kind"` // alert, resolved, event, summary, test
	Title   string    `json:"title"`
	Body    string    `json:"body"`
}

// Delivery limits.
const (
	backoffMin   = 5 * time.Second
	backoffMax   = 5 * time.Minute
	batchOver    = 3              // more queued than this for a target: send them as one catch-up message
	batchMax     = 15             // at most this many in one catch-up message
	maxQueued    = 300            // per target; the oldest summaries are dropped first
	maxAge       = 24 * time.Hour // older messages are dropped
	delayNoteAge = 2 * time.Minute
	attemptLimit = 30 * time.Second
)

// Outbox is a persistent queue: one JSON file per message per destination,
// written atomically, deleted only after a confirmed send. A restart, a
// crash or a long network outage loses nothing.
type Outbox struct {
	// Prefix starts the title of catch-up digests (other messages already
	// carry it).
	Prefix  string
	dir     string
	senders []Sender
	log     *journal.Journal
	wake    chan struct{}
	mu      sync.Mutex
	seq     int
	now     func() time.Time
	// Rejected counts messages a destination refused for good, and
	// LastReject is the latest reason (for -test and the log).
	Rejected   atomic.Int64
	lastReject atomic.Value
	sleep      func(context.Context, time.Duration) bool
}

// NewOutbox stores queued messages under dir.
func NewOutbox(dir string, senders []Sender, log *journal.Journal) (*Outbox, error) {
	o := &Outbox{dir: dir, senders: senders, log: log, wake: make(chan struct{}, 1), now: time.Now, sleep: sleepCtx}
	for _, s := range senders {
		if err := os.MkdirAll(o.targetDir(s), 0o700); err != nil {
			return nil, err
		}
	}
	return o, os.MkdirAll(filepath.Join(dir, "failed"), 0o700)
}

func (o *Outbox) targetDir(s Sender) string {
	name := strings.NewReplacer(":", "_", "/", "_").Replace(s.Name())
	return filepath.Join(o.dir, name)
}

// Add queues m for every destination.
func (o *Outbox) Add(m Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	var firstErr error
	for _, s := range o.senders {
		o.seq++
		name := fmt.Sprintf("%020d-%04d.json", m.Created.UnixNano(), o.seq%10000)
		dir := o.targetDir(s)
		tmp := filepath.Join(dir, "."+name+".tmp")
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			firstErr = errors.Join(firstErr, err)
			continue
		}
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
			firstErr = errors.Join(firstErr, err)
		}
	}
	o.log.Event("notify_queued", map[string]any{"kind": m.Kind, "title": m.Title})
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return firstErr
}

type queued struct {
	path string
	msg  Message
}

// pending lists a destination's queue, oldest first, pruning what is too
// old or too much.
func (o *Outbox) pending(s Sender) []queued {
	dir := o.targetDir(s)
	names, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	sort.Strings(names) // names start with the creation time
	var out []queued
	now := o.now()
	for _, n := range names {
		b, err := os.ReadFile(n)
		var m Message
		if err != nil || json.Unmarshal(b, &m) != nil {
			_ = os.Rename(n, filepath.Join(o.dir, "failed", filepath.Base(n)))
			continue
		}
		if now.Sub(m.Created) > maxAge {
			o.log.Event("notify_expired", map[string]any{"title": m.Title, "to": s.Name()})
			_ = os.Remove(n)
			continue
		}
		out = append(out, queued{n, m})
	}
	for len(out) > maxQueued {
		drop := 0 // the oldest summary, else the oldest message
		for i, q := range out {
			if q.msg.Kind == "summary" {
				drop = i
				break
			}
		}
		_ = os.Remove(out[drop].path)
		out = append(out[:drop], out[drop+1:]...)
	}
	return out
}

// Pending is the number of undelivered messages across destinations.
func (o *Outbox) Pending() int {
	n := 0
	for _, s := range o.senders {
		n += len(o.pending(s))
	}
	return n
}

// Run delivers until ctx ends: one worker per destination.
func (o *Outbox) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wakes := make([]chan struct{}, len(o.senders))
	for i, s := range o.senders {
		wakes[i] = make(chan struct{}, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			o.worker(ctx, s, wakes[i])
		}()
	}
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-o.wake:
			for _, w := range wakes {
				select {
				case w <- struct{}{}:
				default:
				}
			}
		}
	}
}

func (o *Outbox) worker(ctx context.Context, s Sender, wake chan struct{}) {
	backoff := backoffMin
	for ctx.Err() == nil {
		q := o.pending(s)
		if len(q) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(10 * time.Second):
			}
			continue
		}
		title, body, batch := o.compose(q)
		actx, cancel := context.WithTimeout(ctx, attemptLimit)
		err := s.Send(actx, title, body)
		cancel()
		if err == nil {
			for _, item := range batch {
				_ = os.Remove(item.path)
			}
			o.log.Event("notify_sent", map[string]any{"to": s.Name(), "title": title, "count": len(batch)})
			backoff = backoffMin
			// Telegram allows about one message per second per chat.
			o.sleep(ctx, 1100*time.Millisecond)
			continue
		}
		var perm PermanentError
		if errors.As(err, &perm) {
			o.log.Error("notify_rejected", err, map[string]any{"to": s.Name(), "title": title})
			o.Rejected.Add(int64(len(batch)))
			o.lastReject.Store(fmt.Sprintf("%s: %v", s.Name(), err))
			for _, item := range batch {
				_ = os.Rename(item.path, filepath.Join(o.dir, "failed", filepath.Base(item.path)))
			}
			continue
		}
		wait := backoff + time.Duration(rand.Int64N(int64(backoff)/5+1)) // jitter
		var ra RetryAfterError
		if errors.As(err, &ra) {
			wait = ra.After
		} else {
			backoff = min(backoff*2, backoffMax)
		}
		o.log.Error("notify_retry", err, map[string]any{"to": s.Name(), "queued": len(q), "wait_s": wait.Seconds()})
		o.sleep(ctx, wait)
	}
}

// compose turns the queue head into one message: the oldest message alone,
// or, after an outage, a catch-up digest of up to batchMax messages.
func (o *Outbox) compose(q []queued) (title, body string, batch []queued) {
	now := o.now()
	stamp := func(m Message) string {
		s := m.Created.Format("15:04")
		if d := now.Sub(m.Created); d > delayNoteAge {
			s += fmt.Sprintf(" (delayed %v)", d.Round(time.Minute))
		}
		return s
	}
	if len(q) <= batchOver {
		m := q[0].msg
		return m.Title, m.Body + "\n🕒 " + stamp(m), q[:1]
	}
	batch = q[:min(len(q), batchMax)]
	var b strings.Builder
	fmt.Fprintf(&b, "📬 Catching up: %d notifications held back by the network", len(q))
	if len(q) > len(batch) {
		fmt.Fprintf(&b, " (the next %d follow)", len(q)-len(batch))
	}
	b.WriteString("\n")
	for _, item := range batch {
		fmt.Fprintf(&b, "\n🕒 %s — %s\n%s\n", item.msg.Created.Format("15:04"), item.msg.Title, item.msg.Body)
	}
	return strings.TrimSpace(o.Prefix + " 📬 catch-up"), b.String(), batch
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// LastReject is why the latest message was refused ("" if none was).
func (o *Outbox) LastReject() string {
	s, _ := o.lastReject.Load().(string)
	return s
}
