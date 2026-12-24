package outbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type entry struct {
	ID   int       `json:"id"`
	Time time.Time `json:"time"`
	Pad  string    `json:"pad"`
}

func at(minute int) time.Time {
	return time.Date(2026, 3, 1, 12, minute, 0, 0, time.UTC)
}

func TestRecordsStayAcrossRuns(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	for run := 0; run < 2; run++ {
		box, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ {
			if err := box.Append(entry{ID: run*3 + i, Time: at(run*3 + i)}); err != nil {
				t.Fatal(err)
			}
		}
		box.Close()
	}
	stats, err := Inspect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Records != 6 || stats.Lost.Records != 0 {
		t.Errorf("got %+v, want 6 records and none lost", stats)
	}
	data, err := os.ReadFile(filepath.Join(dir, "000000000001.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(data), "\n"); lines != 6 {
		t.Errorf("the first file holds %d lines, want all 6 in order", lines)
	}
}

func TestTheOutboxDoesNotGrowPastItsSize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	// Each record is a little over 100 bytes, so a file holds two, and three
	// files hold six.
	box, err := OpenSized(dir, 250, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	for i := 0; i < 20; i++ {
		if err := box.Append(entry{ID: i, Time: at(i), Pad: strings.Repeat("x", 60)}); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := Inspect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Bytes > 3*250 {
		t.Errorf("the outbox holds %d bytes, want at most %d", stats.Bytes, 3*250)
	}
	if stats.Records+stats.Lost.Records != 20 {
		t.Errorf("%d waiting and %d lost, want 20 between them", stats.Records, stats.Lost.Records)
	}
	if stats.Lost.Records == 0 {
		t.Fatal("nothing was written down as lost")
	}
	if !stats.Lost.From.Equal(at(0)) || !stats.Lost.To.Equal(at(stats.Lost.Records-1)) {
		t.Errorf("lost from %s to %s, want from %s to %s",
			stats.Lost.From, stats.Lost.To, at(0), at(stats.Lost.Records-1))
	}
}

func TestAnOutboxThatDoesNotExistIsEmpty(t *testing.T) {
	stats, err := Inspect(filepath.Join(t.TempDir(), "nothing"))
	if err != nil || stats != (Stats{}) {
		t.Errorf("got %+v, %v; want nothing and no error", stats, err)
	}
}
