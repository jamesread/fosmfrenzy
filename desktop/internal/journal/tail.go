package journal

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"time"
)

// TailBacklog is how much existing log a new Tailer reads first, so a
// follower starts with recent context rather than an empty picture.
const TailBacklog = 256 << 10

// Tailer follows a JSONL journal across appends and rotation. It is used by
// "fosmctl check" and fosmnotify, which read the game app's log instead of
// talking to the controller, so they can never interfere with the game.
type Tailer struct {
	path    string
	f       *os.File
	r       *bufio.Reader
	partial []byte
	checkAt time.Time
}

// NewTailer follows path; the file may not exist yet.
func NewTailer(path string) *Tailer { return &Tailer{path: path} }

// Close releases the file.
func (t *Tailer) Close() {
	if t.f != nil {
		t.f.Close()
		t.f = nil
	}
}

func (t *Tailer) open(fromEnd bool) {
	t.Close()
	f, err := os.Open(t.path)
	if err != nil {
		return
	}
	t.f, t.partial = f, nil
	if fromEnd {
		if info, err := f.Stat(); err == nil && info.Size() > TailBacklog {
			_, _ = f.Seek(info.Size()-TailBacklog, io.SeekStart)
			t.r = bufio.NewReaderSize(f, 64<<10)
			_, _ = t.r.ReadBytes('\n') // skip the partial first line
			return
		}
	}
	t.r = bufio.NewReaderSize(f, 64<<10)
}

// Records returns the complete records appended since the last call, for
// program prog ("" for all).
func (t *Tailer) Records(prog string) []Record {
	now := time.Now()
	if t.f == nil {
		if now.Before(t.checkAt) {
			return nil
		}
		t.checkAt = now.Add(time.Second)
		t.open(true)
		if t.f == nil {
			return nil
		}
	} else if now.After(t.checkAt) {
		// Rotated (a new file at the path) or truncated: start over.
		t.checkAt = now.Add(time.Second)
		cur, err1 := t.f.Stat()
		disk, err2 := os.Stat(t.path)
		pos, _ := t.f.Seek(0, io.SeekCurrent)
		if err1 != nil || err2 != nil || !os.SameFile(cur, disk) || disk.Size() < pos-int64(t.r.Buffered()) {
			t.open(false)
			if t.f == nil {
				return nil
			}
		}
	}
	var out []Record
	for {
		chunk, err := t.r.ReadBytes('\n')
		t.partial = append(t.partial, chunk...)
		if err != nil {
			return out // a partial line stays buffered until the rest arrives
		}
		var rec Record
		if json.Unmarshal(t.partial, &rec) == nil && (prog == "" || rec.Prog == prog) {
			out = append(out, rec)
		}
		t.partial = t.partial[:0]
	}
}
