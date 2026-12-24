// Package outbox keeps records on disk until they can be sent.
//
// Records are appended to files of a limited size, one JSON object a line.
// The number of files is limited too, so the outbox never fills the disk:
// when it is full the oldest file is dropped, and how many records went with
// it, and from when, is written down beside the rest.
package outbox

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

// The size of an outbox unless said otherwise: 64 files of 1 MiB.
const (
	DefaultFileBytes = 1 << 20
	DefaultFiles     = 64
)

const lostName = "lost.json"

var fileRe = regexp.MustCompile(`^\d{12}\.ndjson$`)

// Lost says what was dropped to keep the outbox within its size.
type Lost struct {
	Records int       `json:"records"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
}

// Outbox is an open outbox. It is used from one goroutine.
type Outbox struct {
	dir       string
	fileBytes int64
	files     int

	file *os.File
	size int64
	seq  uint64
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
	o := &Outbox{dir: dir, fileBytes: fileBytes, files: files, seq: 1}
	names, err := list(dir)
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		fmt.Sscanf(names[len(names)-1], "%d", &o.seq)
	}
	if err := o.open(); err != nil {
		return nil, err
	}
	return o, nil
}

func (o *Outbox) open() error {
	path := filepath.Join(o.dir, fmt.Sprintf("%012d.ndjson", o.seq))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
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
	if o.size > 0 && o.size+int64(len(line)) > o.fileBytes {
		if err := o.next(); err != nil {
			return err
		}
	}
	n, err := o.file.Write(line)
	o.size += int64(n)
	if err != nil {
		return err
	}
	return o.file.Sync()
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
		if err := drop(o.dir, names[0]); err != nil {
			return err
		}
		names = names[1:]
	}
	return nil
}

// Close closes the outbox. What is in it stays.
func (o *Outbox) Close() error { return o.file.Close() }

// drop removes one file and adds what was in it to what is written down as
// lost.
func drop(dir, name string) error {
	path := filepath.Join(dir, name)
	records, from, to, err := scan(path)
	if err != nil {
		return err
	}
	lost, err := readLost(dir)
	if err != nil {
		return err
	}
	lost.Records += records
	if lost.From.IsZero() || (!from.IsZero() && from.Before(lost.From)) {
		lost.From = from
	}
	if to.After(lost.To) {
		lost.To = to
	}
	data, err := json.Marshal(lost)
	if err != nil {
		return err
	}
	// Written before the file goes, so that a record is never gone without a
	// trace.
	if err := WriteFile(filepath.Join(dir, lostName), data); err != nil {
		return err
	}
	return os.Remove(path)
}

// scan counts the records in one file and reads the first and last time.
func scan(path string) (records int, from, to time.Time, err error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, from, to, err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for lines.Scan() {
		var record struct {
			Time time.Time `json:"time"`
		}
		if json.Unmarshal(lines.Bytes(), &record) != nil {
			continue // a line cut short by a crash
		}
		records++
		if from.IsZero() {
			from = record.Time
		}
		to = record.Time
	}
	return records, from, to, lines.Err()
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
	Records int
	Bytes   int64
	Lost    Lost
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
	for _, name := range names {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			return stats, err
		}
		records, _, _, err := scan(path)
		if err != nil {
			return stats, err
		}
		stats.Records += records
		stats.Bytes += info.Size()
	}
	stats.Lost, err = readLost(dir)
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
