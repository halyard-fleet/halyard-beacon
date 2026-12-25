package outbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

// take reads everything that waits, a batch at a time, and forgets each batch
// once it has it, as a sender does when the other side kept it.
func take(t *testing.T, box *Outbox, most int) (ids []int, batches int) {
	t.Helper()
	for {
		batch, err := box.Next(most)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Lines == 0 {
			return ids, batches
		}
		lines := strings.Split(strings.TrimSuffix(string(batch.Body), "\n"), "\n")
		if len(lines) != batch.Lines {
			t.Fatalf("a batch of %d lines says it has %d", len(lines), batch.Lines)
		}
		for _, line := range lines {
			var e entry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			ids = append(ids, e.ID)
		}
		batches++
		if err := box.Forget(batch.End); err != nil {
			t.Fatal(err)
		}
	}
}

func upTo(n int) []int {
	ids := make([]int, n)
	for i := range ids {
		ids[i] = i
	}
	return ids
}

func TestWhatWaitsIsHandedOutOldestFirstAndOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	// Two records to a file, so that what waits is spread over many.
	box, err := OpenSized(dir, 250, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	for i := 0; i < 9; i++ {
		if err := box.Append(entry{ID: i, Time: at(i), Pad: strings.Repeat("x", 60)}); err != nil {
			t.Fatal(err)
		}
	}
	if stats, _ := Inspect(dir); stats.Records != 9 {
		t.Fatalf("%d waiting, want 9", stats.Records)
	}

	// Without Forget the same lines come again.
	first, err := box.Next(1)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := box.Next(1)
	if first.Lines != 1 || string(again.Body) != string(first.Body) {
		t.Fatalf("got %d line(s), then %q after %q", first.Lines, again.Body, first.Body)
	}

	ids, _ := take(t, box, 1<<20)
	if !reflect.DeepEqual(ids, upTo(9)) {
		t.Errorf("got %v, want 0 to 8 in order", ids)
	}
	if stats, _ := Inspect(dir); stats.Records != 0 || stats.Bytes != 0 {
		t.Errorf("%d still waiting (%d bytes), want none", stats.Records, stats.Bytes)
	}
	// The files that are done with are gone; the one being written stays.
	if names, _ := list(dir); len(names) != 1 {
		t.Errorf("%d files left, want the one being written: %v", len(names), names)
	}

	// What comes after is handed out from where the last left off.
	box.Append(entry{ID: 9, Time: at(9)})
	if ids, _ := take(t, box, 1<<20); !reflect.DeepEqual(ids, []int{9}) {
		t.Errorf("got %v, want the one new record", ids)
	}
}

func TestABatchHoldsWhatFitsAndAtLeastOneLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	box, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	for i := 0; i < 6; i++ {
		box.Append(entry{ID: i, Time: at(i), Pad: strings.Repeat("x", 60)})
	}
	// A little over 100 bytes a record: two fit in 250, and one goes alone
	// where even one is more than the limit.
	if ids, batches := take(t, box, 250); !reflect.DeepEqual(ids, upTo(6)) || batches != 3 {
		t.Errorf("got %v in %d batches, want all six in 3", ids, batches)
	}
	for i := 0; i < 3; i++ {
		box.Append(entry{ID: i, Time: at(i), Pad: strings.Repeat("x", 60)})
	}
	if ids, batches := take(t, box, 10); !reflect.DeepEqual(ids, upTo(3)) || batches != 3 {
		t.Errorf("got %v in %d batches, want one line a batch", ids, batches)
	}
}

func TestHowFarItWasSentStaysAcrossRuns(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	box, err := OpenSized(dir, 250, 64)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		box.Append(entry{ID: i, Time: at(i), Pad: strings.Repeat("x", 60)})
	}
	// Three are sent and forgotten; a fourth is read and never forgotten, as
	// when Beacon stops before the answer came.
	for i := 0; i < 3; i++ {
		batch, _ := box.Next(1)
		box.Forget(batch.End)
	}
	box.Next(1)
	box.Close()

	box, err = OpenSized(dir, 250, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	if ids, _ := take(t, box, 1<<20); !reflect.DeepEqual(ids, []int{3, 4, 5, 6}) {
		t.Errorf("after a restart got %v, want 3 to 6", ids)
	}
}

// told is the record an outbox is given to say what it dropped.
type told struct {
	Kind    string    `json:"kind"`
	Time    time.Time `json:"time"`
	Records int       `json:"records"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
}

func TestWhatWasDroppedIsSaidInARecordOfItsOwn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	box, err := OpenSized(dir, 250, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	box.Lost = func(l Lost) any {
		return told{Kind: "lost", Time: at(59), Records: l.Records, From: l.From, To: l.To}
	}
	const written = 40
	for i := 0; i < written; i++ {
		if err := box.Append(entry{ID: i, Time: at(i), Pad: strings.Repeat("x", 60)}); err != nil {
			t.Fatal(err)
		}
	}

	// Every record is either still there or spoken of by a record that is
	// still there, however many times the outbox went round: a record that
	// says records were lost carries them on when it is dropped itself.
	var waiting, spoken int
	var from, to time.Time
	for {
		batch, err := box.Next(1)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Lines == 0 {
			break
		}
		var line told
		if err := json.Unmarshal(batch.Body, &line); err != nil {
			t.Fatal(err)
		}
		if line.Kind == "lost" {
			spoken += line.Records
			if from.IsZero() || line.From.Before(from) {
				from = line.From
			}
			if line.To.After(to) {
				to = line.To
			}
		} else {
			waiting++
		}
		box.Forget(batch.End)
	}
	if spoken == 0 {
		t.Fatal("nothing says that records were dropped")
	}
	if waiting+spoken != written {
		t.Errorf("%d records there and %d spoken of as dropped, want %d between them", waiting, spoken, written)
	}
	if !from.Equal(at(0)) || !to.Equal(at(spoken-1)) {
		t.Errorf("dropped from %s to %s, want from %s to %s", from, to, at(0), at(spoken-1))
	}
	// Said, so no longer waiting to be said.
	if _, err := os.Stat(filepath.Join(dir, lostName)); !os.IsNotExist(err) {
		t.Errorf("what was dropped is still written down as not said: %v", err)
	}
}

func TestWhatWasSentIsNotCountedAsDropped(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	box, err := OpenSized(dir, 250, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	// Two records to a file. Six fill the three files.
	for i := 0; i < 6; i++ {
		box.Append(entry{ID: i, Time: at(i), Pad: strings.Repeat("x", 60)})
	}
	// The first is sent. Then more arrive than there is room for, and the
	// oldest file goes, with one record in it that was sent and one that
	// was not.
	batch, _ := box.Next(1)
	if err := box.Forget(batch.End); err != nil {
		t.Fatal(err)
	}
	box.Append(entry{ID: 6, Time: at(6), Pad: strings.Repeat("x", 60)})

	stats, err := Inspect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Lost.Records != 1 || !stats.Lost.From.Equal(at(1)) || !stats.Lost.To.Equal(at(1)) {
		t.Errorf("dropped: %+v, want the one record that had not been sent", stats.Lost)
	}
	if ids, _ := take(t, box, 1<<20); !reflect.DeepEqual(ids, []int{2, 3, 4, 5, 6}) {
		t.Errorf("got %v, want 2 to 6", ids)
	}

	// Lines that were on their way when their file was dropped: forgetting
	// them afterwards changes nothing.
	if err := box.Forget(batch.End); err != nil {
		t.Fatal(err)
	}
	if stats, _ := Inspect(dir); stats.Records != 0 {
		t.Errorf("%d waiting after everything was taken", stats.Records)
	}
}

func TestARecordTooLongToSendIsCountedAsDropped(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	box, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	box.Lost = func(l Lost) any {
		return told{Kind: "lost", Time: at(59), Records: l.Records, From: l.From, To: l.To}
	}
	box.Append(entry{ID: 0, Time: at(0)})
	if err := box.Append(entry{ID: 1, Time: at(1), Pad: strings.Repeat("x", MaxLine)}); err == nil {
		t.Error("a record longer than can be sent was taken without a word")
	}
	box.Append(entry{ID: 2, Time: at(2)})

	var kinds []string
	for {
		batch, _ := box.Next(1)
		if batch.Lines == 0 {
			break
		}
		if len(batch.Body) > MaxLine {
			t.Errorf("a line of %d bytes waits to be sent", len(batch.Body))
		}
		var line told
		json.Unmarshal(batch.Body, &line)
		if line.Kind == "lost" && (line.Records != 1 || !line.From.Equal(at(1))) {
			t.Errorf("the record of what was dropped says %+v", line)
		}
		kinds = append(kinds, line.Kind)
		box.Forget(batch.End)
	}
	if got := strings.Join(kinds, ","); got != ",lost," {
		t.Errorf("got the kinds %q, want a record, the word that one was dropped, and a record", got)
	}
}

func TestALineCutShortDoesNotRunIntoTheNext(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	box, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	box.Append(entry{ID: 0, Time: at(0)})
	box.Close()
	// As a crash in the middle of a write leaves it.
	file, err := os.OpenFile(filepath.Join(dir, "000000000001.ndjson"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	file.WriteString(`{"id":1,"time":"2026-03-01T12:0`)
	file.Close()

	box, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	box.Append(entry{ID: 2, Time: at(2)})

	data, _ := os.ReadFile(filepath.Join(dir, "000000000001.ndjson"))
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want the two records and the cut one between them:\n%s", len(lines), data)
	}
	var last entry
	if err := json.Unmarshal([]byte(lines[2]), &last); err != nil || last.ID != 2 {
		t.Errorf("the record written after the cut line reads %q", lines[2])
	}
	if stats, _ := Inspect(dir); stats.Records != 2 {
		t.Errorf("%d waiting, want the two whole records", stats.Records)
	}
}

// One writes while another takes, as Beacon does. Run with -race.
func TestWritingAndTakingAtTheSameTime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	box, err := OpenSized(dir, 2000, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	const written = 300
	go func() {
		for i := 0; i < written; i++ {
			box.Append(entry{ID: i, Time: at(i % 60), Pad: strings.Repeat("x", 60)})
		}
	}()
	var ids []int
	for deadline := time.Now().Add(10 * time.Second); len(ids) < written && time.Now().Before(deadline); {
		got, _ := take(t, box, 500)
		ids = append(ids, got...)
		select {
		case <-box.Appended():
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !reflect.DeepEqual(ids, upTo(written)) {
		t.Errorf("got %d records, want all %d in order", len(ids), written)
	}
}
