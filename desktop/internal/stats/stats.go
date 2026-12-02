// Package stats keeps today's game totals (top score, average, games
// played) in a small file, so they survive app restarts. A new local date
// starts fresh totals.
package stats

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"fosmfrenzy/internal/journal"
)

// Day is one local date's totals.
type Day struct {
	Date       string `json:"date"` // YYYY-MM-DD, local time
	Games      int    `json:"games"`
	TotalScore int    `json:"total_score"`
	TopScore   int    `json:"top_score"`
	// BestReactionMs is the fastest hit today (0 = none yet).
	BestReactionMs int64 `json:"best_reaction_ms"`
}

// Average is the mean score today (0 with no games).
func (d Day) Average() float64 {
	if d.Games == 0 {
		return 0
	}
	return float64(d.TotalScore) / float64(d.Games)
}

func dateOf(t time.Time) string { return t.Local().Format("2006-01-02") }

// Today returns d, or empty totals if d is from another date.
func (d Day) Today(now time.Time) Day {
	if d.Date != dateOf(now) {
		return Day{Date: dateOf(now)}
	}
	return d
}

// Add folds in a finished game. bestReaction is the game's fastest hit
// (0 if there was none).
func (d Day) Add(now time.Time, score int, bestReaction time.Duration) Day {
	d = d.Today(now)
	d.Games++
	d.TotalScore += max(0, score)
	d.TopScore = max(d.TopScore, score)
	if ms := bestReaction.Milliseconds(); ms > 0 && (d.BestReactionMs == 0 || ms < d.BestReactionMs) {
		d.BestReactionMs = ms
	}
	return d
}

// Path is stats.json in the app's state directory, next to its log.
func Path() string { return filepath.Join(journal.Dir(), "stats.json") }

// Load reads the totals; a missing file gives empty totals. A damaged
// file is reported but still gives empty totals, so the game carries on.
func Load(path string) (Day, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Day{}, nil
	}
	if err != nil {
		return Day{}, err
	}
	var d Day
	if err := json.Unmarshal(b, &d); err != nil {
		return Day{}, err
	}
	return d, nil
}

// Save writes the totals atomically (temp file, then rename), so a crash
// or power cut mid-write can't leave a half-written file.
func Save(path string, d Day) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
