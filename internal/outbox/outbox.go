// Package outbox keeps records on disk until they have been sent.
//
// Records are appended to files of a limited size, one JSON object a line,
// and are handed out again oldest first. How far they have been sent is
// written down beside them, so that a record is sent again after a crash
// and not skipped. The number of files is limited too, so the outbox never
// fills the disk: when it is full the oldest file is dropped, and how many
// records went with it, and from when, is written down and then said in a
// record of its own.
package outbox

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// The size of an outbox unless said otherwise: 64 files of 1 MiB.
const (
	DefaultFileBytes = 1 << 20
	DefaultFiles     = 64
)

// MaxLine is the longest line the outbox takes, its line end included. It is
// the most that goes in one request, so a longer one could never be sent.
const MaxLine = 1 << 20

const (
	lostName = "lost.json"
	sentName = "sent.json"
)

var fileRe = regexp.MustCompile(`^\d{12}\.ndjson$`)

func fileName(seq uint64) string { return fmt.Sprintf("%012d.ndjson", seq) }

func fileSeq(name string) (seq uint64) {
	fmt.Sscanf(name, "%d", &seq)
	return seq
}

// Lost says what was dropped: how many records, and the times of the oldest
// and the newest of them.
type Lost struct {
	Records int       `json:"records"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
}

func (l *Lost) add(more Lost) {
	if more.Records == 0 {
		return
	}
	l.Records += more.Records
	if l.From.IsZero() || (!more.From.IsZero() && more.From.Before(l.From)) {
		l.From = more.From
	}
	if more.To.After(l.To) {
		l.To = more.To
	}
}

// Position is a place in the outbox: a file, and how far into it.
type Position struct {
	File   uint64 `json:"file"`
	Offset int64  `json:"offset"`
}

func (p Position) before(q Position) bool {
	return p.File < q.File || (p.File == q.File && p.Offset < q.Offset)
}

// Outbox is an open outbox. One goroutine may write to it while another
// takes what is in it.
type Outbox struct {
	// Lost, when set, makes the record that says records were dropped. It is
	// set before the outbox is used. Without it, what was dropped stays
	// written down in the outbox's directory and is in no record.
	Lost func(Lost) any

	mu        sync.Mutex
	dir       string
	fileBytes int64
	files     int

	file *os.File
	size int64
	seq  uint64
	// sent is how far the records have been sent: everything before it is
	// done with.
	sent Position
	// lost is what was dropped and is in no record yet.
	lost     Lost
	appended chan struct{}
}

// Open opens the outbox in dir, creating it if need be.
func Open(dir string) (*Outbox, error) {
	return OpenSized(dir, DefaultFileBytes, DefaultFiles)
}

// OpenSized opens an outbox that keeps at most files files of fileBytes each.
func OpenSized(dir string, fileBytes int64, files int) (*Outbox, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	o := &Outbox{dir: dir, fileBytes: fileBytes, files: files, seq: 1, appended: make(chan struct{}, 1)}
	names, err := list(dir)
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		o.seq = fileSeq(names[len(names)-1])
	}
	if o.lost, err = readLost(dir); err != nil {
		return nil, err
	}
	if o.sent, err = readSent(dir, names); err != nil {
		return nil, err
	}
	if err := o.open(); err != nil {
		return nil, err
	}
	// A line cut short by a crash would run into the next one written.
	if o.size > 0 {
		last := make([]byte, 1)
		if _, err := o.file.ReadAt(last, o.size-1); err != nil {
			return nil, err
		}
		if last[0] != '\n' {
			if err := o.put([]byte{'\n'}); err != nil {
				return nil, err
			}
		}
	}
	return o, nil
}

func (o *Outbox) open() error {
	path := filepath.Join(o.dir, fileName(o.seq))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return err
	}
	o.file, o.size = file, info.Size()
	return nil
}

// Append adds one record. It is on disk when Append returns.
func (o *Outbox) Append(record any) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	o.mu.Lock()
	defer o.mu.Unlock()
	if len(line) > MaxLine {
		// It could never be sent, and would stand in the way of everything
		// after it. It is counted with what was dropped.
		at := timeOf(line)
		err = o.note(Lost{Records: 1, From: at, To: at})
		if err == nil {
			err = fmt.Errorf("a record of %d bytes is more than can be sent at once (%d)", len(line), MaxLine)
		}
	} else if err = o.room(len(line)); err == nil {
		err = o.put(line)
	}
	if told := o.tell(); err == nil {
		err = told
	}
	select {
	case o.appended <- struct{}{}:
	default:
	}
	return err
}

// Appended is sent on when something was added to the outbox.
func (o *Outbox) Appended() <-chan struct{} { return o.appended }

// room makes sure a line of n bytes fits the file being written, starting a
// new file if it does not.
func (o *Outbox) room(n int) error {
	if o.size > 0 && o.size+int64(n) > o.fileBytes {
		return o.next()
	}
	return nil
}

func (o *Outbox) put(line []byte) error {
	n, err := o.file.Write(line)
	o.size += int64(n)
	if err != nil {
		return err
	}
	return o.file.Sync()
}

// tell writes the record that says what was dropped, if anything was and
// there is somebody to make the record.
func (o *Outbox) tell() error {
	for o.Lost != nil && o.lost.Records > 0 {
		told := o.lost
		line, err := json.Marshal(o.Lost(told))
		if err != nil {
			return err
		}
		line = append(line, '\n')
		// Making room can drop more, and then the record is made again.
		if err := o.room(len(line)); err != nil {
			return err
		}
		if o.lost != told {
			continue
		}
		if err := o.put(line); err != nil {
			return err
		}
		o.lost = Lost{}
		return o.saveLost()
	}
	return nil
}

// note adds to what was dropped, and writes it down.
func (o *Outbox) note(more Lost) error {
	o.lost.add(more)
	return o.saveLost()
}

func (o *Outbox) saveLost() error {
	path := filepath.Join(o.dir, lostName)
	if o.lost.Records == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(o.lost)
	if err != nil {
		return err
	}
	return WriteFile(path, data)
}

func (o *Outbox) saveSent() error {
	data, err := json.Marshal(o.sent)
	if err != nil {
		return err
	}
	return WriteFile(filepath.Join(o.dir, sentName), data)
}

// next starts a new file, and drops the oldest ones if there are too many.
func (o *Outbox) next() error {
	if err := o.file.Close(); err != nil {
		return err
	}
	o.seq++
	if err := o.open(); err != nil {
		return err
	}
	names, err := list(o.dir)
	if err != nil {
		return err
	}
	for len(names) > o.files {
		if err := o.drop(names[0]); err != nil {
			return err
		}
		names = names[1:]
	}
	return nil
}

// Close closes the outbox. What is in it stays.
func (o *Outbox) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.file.Close()
}

// drop removes one file, and adds what was in it and not sent to what is
// written down as dropped.
func (o *Outbox) drop(name string) error {
	path, seq := filepath.Join(o.dir, name), fileSeq(name)
	if seq >= o.sent.File {
		from := int64(0)
		if seq == o.sent.File {
			from = o.sent.Offset
		}
		in, err := scan(path, from)
		if err != nil {
			return err
		}
		// Written before the file goes, so that a record is never gone
		// without a trace.
		if err := o.note(in.dropped); err != nil {
			return err
		}
		o.sent = Position{File: seq + 1}
		if err := o.saveSent(); err != nil {
			return err
		}
	}
	return os.Remove(path)
}

// Batch is some of what waits in the outbox: whole lines, oldest first.
type Batch struct {
	// Body is the lines, each with its line end, and Lines how many.
	Body  []byte
	Lines int
	// End is where the outbox is after these lines; see Forget.
	End Position
}

// Next returns the lines that wait at the front of the outbox, as many as
// fit in most bytes and at least one. With nothing waiting, the batch has no
// lines. The lines stay in the outbox until Forget is told of them.
func (o *Outbox) Next(most int) (Batch, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for {
		at, err := o.front()
		if err != nil {
			return Batch{}, err
		}
		batch, end, err := o.read(at, most)
		if err != nil {
			return Batch{}, err
		}
		if batch.Lines > 0 {
			return batch, nil
		}
		// Nothing to send from here to end: blank lines at most.
		moved := o.sent.before(end)
		if moved {
			o.sent = end
		}
		if end.File < o.seq {
			// The file is done with, and it is not the one being written.
			o.sent = Position{File: end.File + 1}
			moved = true
		}
		if !moved {
			return Batch{}, nil
		}
		if err := o.saveSent(); err != nil {
			return Batch{}, err
		}
	}
}

// front removes the files that are done with and returns where the first
// line to send is.
func (o *Outbox) front() (Position, error) {
	names, err := list(o.dir)
	if err != nil {
		return Position{}, err
	}
	for _, name := range names {
		seq := fileSeq(name)
		if seq < o.sent.File {
			if err := os.Remove(filepath.Join(o.dir, name)); err != nil {
				return Position{}, err
			}
			continue
		}
		if seq > o.sent.File {
			o.sent = Position{File: seq}
		}
		break
	}
	return o.sent, nil
}

// read reads whole lines from a position on. It returns them, and where it
// stopped when it found none to send.
func (o *Outbox) read(at Position, most int) (Batch, Position, error) {
	file, err := os.Open(filepath.Join(o.dir, fileName(at.File)))
	if err != nil {
		return Batch{}, at, err
	}
	defer file.Close()
	if _, err := file.Seek(at.Offset, io.SeekStart); err != nil {
		return Batch{}, at, err
	}
	batch := Batch{End: at}
	for lines := bufio.NewReaderSize(file, 64<<10); ; {
		line, err := lines.ReadBytes('\n')
		if err == io.EOF {
			break // the end, or a line that is not whole yet
		}
		if err != nil {
			return Batch{}, at, err
		}
		after := Position{File: at.File, Offset: batch.End.Offset + int64(len(line))}
		switch {
		case len(bytes.TrimSpace(line)) == 0:
			// Not a record. Passed over, with what was read before it.
		case len(line) > MaxLine:
			// From before lines had a limit. It cannot be sent.
			if batch.Lines > 0 {
				return batch, batch.End, nil
			}
			moment := timeOf(line)
			if err := o.note(Lost{Records: 1, From: moment, To: moment}); err != nil {
				return Batch{}, at, err
			}
		case batch.Lines > 0 && len(batch.Body)+len(line) > most:
			return batch, batch.End, nil
		default:
			batch.Body = append(batch.Body, line...)
			batch.Lines++
		}
		batch.End = after
	}
	return batch, batch.End, nil
}

// Forget says that everything before a position has been sent and is done
// with. The position is the End of a batch Next returned.
func (o *Outbox) Forget(end Position) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.sent.before(end) {
		return nil // dropped in the meantime, to make room
	}
	o.sent = end
	return o.saveSent()
}

// tally is what one file holds from some point on.
type tally struct {
	// lines is how many lines wait there, and bytes how much they take.
	lines int
	bytes int64
	// dropped is what dropping them would lose: one for a record, and for a
	// record that says records were lost, the ones it speaks of. told is the
	// second part alone.
	dropped, told Lost
}

// scan reads one file from an offset on.
func scan(path string, from int64) (tally, error) {
	var t tally
	file, err := os.Open(path)
	if err != nil {
		return t, err
	}
	defer file.Close()
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		return t, err
	}
	for lines := bufio.NewReaderSize(file, 64<<10); ; {
		line, err := lines.ReadBytes('\n')
		if err == io.EOF {
			return t, nil
		}
		if err != nil {
			return t, err
		}
		var record struct {
			Kind    string    `json:"kind"`
			Time    time.Time `json:"time"`
			Records int       `json:"records"`
			From    time.Time `json:"from"`
			To      time.Time `json:"to"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue // a line cut short by a crash
		}
		t.lines++
		t.bytes += int64(len(line))
		if record.Kind == "lost" {
			spoken := Lost{Records: record.Records, From: record.From, To: record.To}
			t.dropped.add(spoken)
			t.told.add(spoken)
			continue
		}
		t.dropped.add(Lost{Records: 1, From: record.Time, To: record.Time})
	}
}

// timeOf reads the time of one record.
func timeOf(line []byte) time.Time {
	var record struct {
		Time time.Time `json:"time"`
	}
	json.Unmarshal(line, &record)
	return record.Time
}

func readLost(dir string) (Lost, error) {
	var lost Lost
	data, err := os.ReadFile(filepath.Join(dir, lostName))
	if errors.Is(err, fs.ErrNotExist) {
		return lost, nil
	}
	if err != nil {
		return lost, err
	}
	return lost, json.Unmarshal(data, &lost)
}

// readSent reads how far the records in dir have been sent. What is written
// down is taken only as far as it fits the files that are there: a place in
// a file that is gone, or past a file's end, starts again at the oldest
// record, which sends some of them twice and loses none.
func readSent(dir string, names []string) (Position, error) {
	var sent Position
	if len(names) > 0 {
		sent.File = fileSeq(names[0])
	}
	data, err := os.ReadFile(filepath.Join(dir, sentName))
	if errors.Is(err, fs.ErrNotExist) {
		return sent, nil
	}
	if err != nil {
		return sent, err
	}
	var written Position
	if json.Unmarshal(data, &written) != nil || len(names) == 0 {
		return sent, nil
	}
	if written.File < sent.File || written.File > fileSeq(names[len(names)-1]) {
		return sent, nil
	}
	info, err := os.Stat(filepath.Join(dir, fileName(written.File)))
	if errors.Is(err, fs.ErrNotExist) {
		// Between two files that are there. Go on from the next one.
		return Position{File: written.File}, nil
	}
	if err != nil {
		return sent, err
	}
	if written.Offset < 0 || written.Offset > info.Size() {
		return sent, nil
	}
	return written, nil
}

// list returns the outbox's files, oldest first.
func list(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if fileRe.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// Stats says what is waiting in an outbox.
type Stats struct {
	// Records is how many lines wait to be sent, and Bytes their size.
	Records int
	Bytes   int64
	// Lost is what was dropped and has not been sent word of: what is in no
	// record yet, and what a record that still waits speaks of.
	Lost Lost
}

// Inspect reads the outbox in dir without changing it. An outbox that does
// not exist yet is an empty one.
func Inspect(dir string) (Stats, error) {
	var stats Stats
	names, err := list(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return stats, nil
	}
	if err != nil {
		return stats, err
	}
	sent, err := readSent(dir, names)
	if err != nil {
		return stats, err
	}
	for _, name := range names {
		seq, from := fileSeq(name), int64(0)
		if seq < sent.File {
			continue
		}
		if seq == sent.File {
			from = sent.Offset
		}
		in, err := scan(filepath.Join(dir, name), from)
		if errors.Is(err, fs.ErrNotExist) {
			continue // sent, and removed while this was reading
		}
		if err != nil {
			return stats, err
		}
		stats.Records += in.lines
		stats.Bytes += in.bytes
		stats.Lost.add(in.told)
	}
	lost, err := readLost(dir)
	stats.Lost.add(lost)
	return stats, err
}

// WriteFile replaces the file at path with data in one step, so that a crash
// leaves either the old contents or the new.
func WriteFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
