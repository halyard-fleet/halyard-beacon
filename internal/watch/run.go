package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/outbox"
	"halyard/beacon/internal/record"
	"halyard/beacon/internal/view"
)

// Options are what Run works with.
type Options struct {
	Config config.Config
	// Client reads the server through the filter.
	Client *view.Client
	// Outbox takes the records.
	Outbox *outbox.Outbox
	// StatePath is the file Beacon keeps what it knows in.
	StatePath string
	// Beacon is this Beacon's own id; see Identity.
	Beacon string
	// Log gets a line for each record, and for each thing that goes wrong.
	Log io.Writer
}

// Run follows the server until ctx ends. It needs no looking after: with the
// filter out of reach it keeps trying, and when it is back it reads the
// server again and says how long it was away.
func Run(ctx context.Context, o Options) error {
	state, err := LoadState(o.StatePath)
	if err != nil {
		return err
	}
	w := &watcher{
		Options: o,
		tracker: &Tracker{
			Server:      o.Config.Server,
			Environment: o.Config.Environment,
			Beacon:      o.Beacon,
			ReportEvery: o.Config.ReportEvery,
			State:       state,
			NewID:       record.NewID,
		},
	}
	// When the outbox is full it drops its oldest records, and says so in a
	// record of its own, which is made here.
	o.Outbox.Lost = func(lost outbox.Lost) any {
		w.log("lost: %d record(s) were dropped to keep the disk from filling", lost.Records)
		return w.tracker.Lost(lost.Records, lost.From, lost.To, time.Now())
	}

	wait, waiting := time.Second, false
	for ctx.Err() == nil {
		stream, err := o.Client.Events(ctx, 0)
		if err != nil {
			if !waiting {
				w.log("the filter does not answer (%v); trying until it does", err)
				waiting = true
			}
			sleep(ctx, wait)
			wait = min(wait*2, 30*time.Second)
			continue
		}
		wait, waiting = time.Second, false

		err = w.follow(ctx, stream)
		stream.Close()
		if ctx.Err() == nil {
			w.log("stopped hearing from the server (%v); looking again", err)
			sleep(ctx, time.Second)
		}
	}
	return nil
}

type watcher struct {
	Options
	tracker *Tracker
	// seen is the moment of the last look at the container list. An event
	// from before it is already in what the list showed.
	seen time.Time
}

// follow looks at the server, then listens to it, looking again at a steady
// interval. It returns when the stream ends.
func (w *watcher) follow(ctx context.Context, stream *view.Stream) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, ended := make(chan view.Event), make(chan error, 1)
	go func() {
		for {
			e, err := stream.Next()
			if err != nil {
				ended <- err
				return
			}
			select {
			case events <- e:
			case <-ctx.Done():
				return
			}
		}
	}()

	if err := w.look(ctx, true); err != nil {
		return err
	}
	ticker := time.NewTicker(w.Config.ReportEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-ended:
			return err
		case <-ticker.C:
			if err := w.look(ctx, false); err != nil {
				return err
			}
		case e := <-events:
			at := time.Unix(0, e.TimeNano)
			if !at.After(w.seen) {
				continue
			}
			w.keep(w.tracker.Handle(e, func(id string) string { return w.imageOf(ctx, id) }))
			// By Beacon's own clock, like every other time it is set: the
			// gap after a stop is measured between two of these.
			w.tracker.State.LastSeen = time.Now()
			w.save()
		}
	}
}

// look reads the container list, says what differs from what was known, and
// says what is running. back is true for the first look after being away.
func (w *watcher) look(ctx context.Context, back bool) error {
	seen, err := w.Client.Listing(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	var records []record.Record
	if back {
		if gap, ok := w.tracker.Gap(now); ok {
			records = append(records, gap)
		}
	}
	if w.tracker.ShownAnotherPart(seen) {
		w.log("beacon.yaml leaves out something other than before; what comes into view now is not taken for a deployment")
	}
	records = append(records, w.tracker.Reconcile(seen, now)...)
	records = append(records, w.tracker.Running(seen, now))
	w.keep(records)

	w.seen = now
	w.tracker.State.LastSeen = now
	w.save()
	return nil
}

// imageOf asks the list which image a container runs.
func (w *watcher) imageOf(ctx context.Context, id string) string {
	containers, err := w.Client.Containers(ctx)
	if err != nil {
		return ""
	}
	for _, c := range containers {
		if c.ID == id {
			return c.ImageID
		}
	}
	return ""
}

// keep puts records in the outbox. A record that cannot be kept is lost and
// said to be: Beacon reports, and what only reports does not stop for its own
// faults.
func (w *watcher) keep(records []record.Record) {
	for _, r := range records {
		if err := w.Outbox.Append(r); err != nil {
			w.log("a %s record could not be kept: %v", r.Kind, err)
			continue
		}
		w.log("%s", describe(r))
	}
}

func (w *watcher) save() {
	data, err := json.Marshal(w.tracker.State)
	if err == nil {
		err = outbox.WriteFile(w.StatePath, data)
	}
	if err != nil {
		w.log("what Beacon knows could not be written down: %v", err)
	}
}

func (w *watcher) log(format string, args ...any) {
	fmt.Fprintf(w.Log, "%s %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// describe is one line about a record, for Beacon's own log.
func describe(r record.Record) string {
	switch r.Kind {
	case record.KindRunning:
		if r.LeavesOut {
			return fmt.Sprintf("running: %d container(s) followed; beacon.yaml leaves part of the server out", len(r.Services))
		}
		return fmt.Sprintf("running: %d container(s) followed", len(r.Services))
	case record.KindGap:
		return fmt.Sprintf("gap: not watching since %s", r.From.Format(time.RFC3339))
	case record.KindLost:
		return fmt.Sprintf("lost: %d record(s) dropped", r.Records)
	}
	line := fmt.Sprintf("%s: %s %s", r.Kind, r.Service, r.Version.Image)
	if r.Version.Revision != "" {
		line += " (" + r.Version.Revision + ")"
	}
	if r.Before != nil {
		line += ", before " + r.Before.Image
	}
	if r.ExitCode != nil {
		line += fmt.Sprintf(", exit code %d", *r.ExitCode)
	}
	if r.Inferred {
		line += ", inferred"
	}
	return line
}

// Identity returns the id of the Beacon whose data is in dir, giving it one
// the first time. The id says which Beacon a record is from, and stays when
// the server is given another name. It lasts as long as the directory does.
func Identity(dir string) (string, error) {
	path := filepath.Join(dir, "beacon-id")
	if id, ok := ReadIdentity(dir); ok {
		return id, nil
	}
	id := record.NewUUID()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	return id, outbox.WriteFile(path, []byte(id+"\n"))
}

// ReadIdentity returns the id of the Beacon whose data is in dir, if it has
// one yet.
func ReadIdentity(dir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "beacon-id"))
	id := strings.TrimSpace(string(data))
	return id, err == nil && id != ""
}

// LoadState reads what Beacon knows from the file at path. A file that does
// not exist is a Beacon that has not looked at the server yet.
func LoadState(path string) (*State, error) {
	state := &State{}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, state); err != nil {
		return nil, fmt.Errorf("%s cannot be read (%w); remove it and Beacon starts as on a new server", path, err)
	}
	return state, nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
