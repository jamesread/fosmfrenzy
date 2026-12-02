// Package journal writes the JSONL debug logs kept by the app and fosmctl:
// every serial line in and out, plus link and game events, each with a
// wall-clock timestamp (nanoseconds) and a monotonic offset. The logs are
// for diagnosing hardware and wiring faults after the fact, so they are
// written continuously and never stop the program if the disk misbehaves.
package journal

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// MaxBytes is the size at which a log is rotated (prog.jsonl → prog.1.jsonl).
const MaxBytes = 64 << 20

// Keep is how many rotated logs are kept besides the live one.
const Keep = 5

// Record is one log line.
type Record struct {
	TS     string  `json:"ts"`      // RFC 3339 with nanoseconds, local time
	MonoMs float64 `json:"mono_ms"` // ms since the process started (monotonic)
	Prog   string  `json:"prog"`
	PID    int     `json:"pid"`
	N      uint64  `json:"n"`  // record number within this process
	Ev     string  `json:"ev"` // rx, rx_bad, rx_sync, tx, connect, ...
	Line   string  `json:"line,omitempty"`
	Err    string  `json:"err,omitempty"`
	Data   any     `json:"data,omitempty"`
}

// Journal is safe for concurrent use. A nil *Journal discards everything.
type Journal struct {
	mu    sync.Mutex
	prog  string
	path  string
	start time.Time
	f     *os.File
	w     *bufio.Writer
	size  int64
	n     uint64
	done  chan struct{}
	stop  sync.Once
}

// Dir is $XDG_STATE_HOME/fosmfrenzy, defaulting to ~/.local/state/fosmfrenzy.
func Dir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "fosmfrenzy")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "fosmfrenzy")
	}
	return filepath.Join(home, ".local", "state", "fosmfrenzy")
}

// Path is the live log for prog.
func Path(prog string) string { return filepath.Join(Dir(), prog+".jsonl") }

// Open appends to the log for prog (e.g. "app" or "fosmctl").
func Open(prog string) (*Journal, error) {
	return OpenPath(prog, Path(prog))
}

// OpenPath appends to a log at an explicit path.
func OpenPath(prog, path string) (*Journal, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	j := &Journal{prog: prog, path: path, start: time.Now(), done: make(chan struct{})}
	if err := j.openFile(); err != nil {
		return nil, err
	}
	go j.flusher()
	j.Event("start", map[string]any{"args": os.Args})
	return j, nil
}

func (j *Journal) openFile() error {
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	j.f, j.w, j.size = f, bufio.NewWriterSize(f, 64<<10), info.Size()
	return nil
}

// flusher keeps the file at most 200 ms behind, so "fosmctl check" can
// follow the app's log live.
func (j *Journal) flusher() {
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			j.mu.Lock()
			if j.w != nil {
				_ = j.w.Flush()
			}
			j.mu.Unlock()
		case <-j.done:
			return
		}
	}
}

// RX logs a line received from the controller; parseErr marks it bad.
func (j *Journal) RX(line string, parseErr error) {
	if parseErr != nil {
		j.write(Record{Ev: "rx_bad", Line: line, Err: parseErr.Error()})
		return
	}
	j.write(Record{Ev: "rx", Line: line})
}

// RXSync logs the partial line discarded right after opening the port.
func (j *Journal) RXSync(line string) { j.write(Record{Ev: "rx_sync", Line: line}) }

// TX logs a line sent to the controller.
func (j *Journal) TX(line string, err error) {
	r := Record{Ev: "tx", Line: line}
	if err != nil {
		r.Err = err.Error()
	}
	j.write(r)
}

// Event logs a named event with optional structured data.
func (j *Journal) Event(ev string, data any) { j.write(Record{Ev: ev, Data: data}) }

// Error logs a named event that carries an error.
func (j *Journal) Error(ev string, err error, data any) {
	r := Record{Ev: ev, Data: data}
	if err != nil {
		r.Err = err.Error()
	}
	j.write(r)
}

func (j *Journal) write(r Record) {
	if j == nil {
		return
	}
	now := time.Now()
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.w == nil {
		return
	}
	j.n++
	r.TS = now.Format(time.RFC3339Nano)
	r.MonoMs = float64(now.Sub(j.start).Microseconds()) / 1000
	r.Prog, r.PID, r.N = j.prog, os.Getpid(), j.n
	b, err := json.Marshal(r)
	if err != nil {
		b, _ = json.Marshal(Record{TS: r.TS, MonoMs: r.MonoMs, Prog: r.Prog, PID: r.PID, N: r.N,
			Ev: "log_error", Err: err.Error()})
	}
	b = append(b, '\n')
	if _, err := j.w.Write(b); err != nil {
		fmt.Fprintf(os.Stderr, "journal %s: %v (logging stopped)\n", j.path, err)
		j.closeLocked()
		return
	}
	j.size += int64(len(b))
	if j.size >= MaxBytes {
		j.rotateLocked()
	}
}

func (j *Journal) rotateLocked() {
	_ = j.w.Flush()
	_ = j.f.Close()
	base := j.path[:len(j.path)-len(".jsonl")]
	for i := Keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d.jsonl", base, i), fmt.Sprintf("%s.%d.jsonl", base, i+1))
	}
	_ = os.Rename(j.path, base+".1.jsonl")
	if err := j.openFile(); err != nil {
		fmt.Fprintf(os.Stderr, "journal %s: %v (logging stopped)\n", j.path, err)
		j.w, j.f = nil, nil
	}
}

func (j *Journal) closeLocked() {
	if j.w != nil {
		_ = j.w.Flush()
		_ = j.f.Close()
	}
	j.w, j.f = nil, nil
}

// Flush writes buffered records to disk now.
func (j *Journal) Flush() {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.w != nil {
		_ = j.w.Flush()
	}
}

// Close logs a stop record and closes the file.
func (j *Journal) Close() {
	if j == nil {
		return
	}
	j.Event("stop", nil)
	j.stop.Do(func() { close(j.done) })
	j.mu.Lock()
	defer j.mu.Unlock()
	j.closeLocked()
}

// FilePath is where this journal writes.
func (j *Journal) FilePath() string {
	if j == nil {
		return ""
	}
	return j.path
}
