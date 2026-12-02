package stats

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAddAndNewDay(t *testing.T) {
	day1 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.Local)
	var d Day
	d = d.Add(day1, 12, 400*time.Millisecond)
	d = d.Add(day1, 20, 0)
	d = d.Add(day1, 7, 350*time.Millisecond)
	if d.Games != 3 || d.TopScore != 20 || d.TotalScore != 39 || d.BestReactionMs != 350 {
		t.Fatalf("got %+v", d)
	}
	if avg := d.Average(); avg != 13 {
		t.Errorf("average %v, want 13", avg)
	}
	if got := d.Today(day1.Add(time.Hour)); got != d {
		t.Errorf("same day reset: %+v", got)
	}
	next := d.Add(day1.Add(24*time.Hour), 5, 0)
	if next.Games != 1 || next.TopScore != 5 || next.Date != "2026-12-06" {
		t.Errorf("new day: %+v", next)
	}
	if (Day{}).Average() != 0 {
		t.Error("empty average should be 0")
	}
}

func TestSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "stats.json")
	if d, err := Load(path); err != nil || d != (Day{}) {
		t.Fatalf("missing file: %+v, %v", d, err)
	}
	want := Day{Date: "2026-12-05", Games: 2, TotalScore: 30, TopScore: 18, BestReactionMs: 290}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(path); err != nil || got != want {
		t.Fatalf("got %+v, %v", got, err)
	}
	os.WriteFile(path, []byte("{broken"), 0o644)
	if d, err := Load(path); err == nil || d != (Day{}) {
		t.Errorf("damaged file: %+v, %v", d, err)
	}
}
