// Package watch follows a server and says what changed on it.
package watch

import (
	"sort"
	"time"

	"halyard/beacon/internal/record"
	"halyard/beacon/internal/view"
)

// State is what Beacon knows of the server. It is kept on disk, so that
// Beacon can say what changed while it was away.
type State struct {
	// LastSeen is the last time Beacon looked at the server or heard from it.
	LastSeen time.Time `json:"last_seen"`
	// Services is nil until Beacon has looked at the server once. A service
	// that has an id of its own is filed under it, the others under their
	// name; see Tracker.service.
	Services map[string]*Service `json:"services"`
	// LeavesOut is the mark the filter gave of what it keeps back, at Beacon's
	// last look; see view.Mark. When it is another, Beacon is being shown
	// another part of the server.
	LeavesOut string `json:"leaves_out,omitempty"`
}

// Watching says whether Beacon looked at the server recently enough to be
// taken as running: it looks at least once in every report_every.
func (s *State) Watching(every time.Duration, now time.Time) bool {
	return !s.LastSeen.IsZero() && now.Sub(s.LastSeen) <= 2*every+time.Minute
}

// Service is one service: what it runs and the containers it has.
type Service struct {
	// Name is "project/service" as last seen, and ID the id the project gave
	// the service, where it gave one.
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
	// Version is what the service's most recently started container runs.
	Version    record.Version        `json:"version"`
	Containers map[string]*Container `json:"containers"`
}

// Container is one container of a service.
type Container struct {
	Version  record.Version `json:"version"`
	Running  bool           `json:"running"`
	Health   string         `json:"health,omitempty"`
	ExitCode *int           `json:"exit_code,omitempty"`
	// Since is when it last started, where Beacon saw it start.
	Since *time.Time `json:"since,omitempty"`
}

// Tracker turns what is seen of a server into records. It sees the server in
// two ways: the container list, read whole, and events, one at a time.
// Events say exactly what happened and when. The list catches what no event
// told: everything that happened while Beacon was not watching.
type Tracker struct {
	Server      string
	Environment string
	// Beacon is this Beacon's own id.
	Beacon string
	// ReportEvery is how often Beacon says what is running; a running record
	// carries it.
	ReportEvery time.Duration
	State       *State
	// NewID gives each record its id.
	NewID func() string
}

// who says which container a record is about.
type who struct {
	// service is the service's name, id its own id if it has one, and
	// container the container's id.
	service, id, container string
}

func (t *Tracker) new(kind string, at time.Time) record.Record {
	return record.Record{
		V:           record.Format,
		ID:          t.NewID(),
		Kind:        kind,
		Time:        at.UTC(),
		Server:      t.Server,
		Environment: t.Environment,
		Beacon:      t.Beacon,
	}
}

func (t *Tracker) about(kind string, at time.Time, w who, c *Container) record.Record {
	r := t.new(kind, at)
	version := c.Version
	r.Service, r.ServiceID, r.Container, r.Version = w.service, w.id, w.container, &version
	return r
}

func version(image, imageID string, labels map[string]string) record.Version {
	return record.Version{
		Image:    image,
		ImageID:  imageID,
		Revision: labels[view.LabelRevision],
		Source:   labels[view.LabelSource],
	}
}

// service finds what Beacon knows of a service: by its id where it has one,
// so that it stays the same service when it is renamed, and by its name
// otherwise. A service known one way until now and the other way from now on
// (it was given an id, or lost it) is still the same service, and is filed
// again under what it is known by now.
func (t *Tracker) service(name, id string) *Service {
	key := name
	if id != "" {
		key = "id:" + id
	}
	svc := t.State.Services[key]
	if svc == nil {
		for filed, other := range t.State.Services {
			if other.Name == name && (id == "" || other.ID == "") {
				delete(t.State.Services, filed)
				t.State.Services[key] = other
				svc = other
				break
			}
		}
	}
	if svc != nil {
		svc.Name, svc.ID = name, id
	}
	return svc
}

func (t *Tracker) known(w who) *Container {
	if svc := t.service(w.service, w.id); svc != nil {
		return svc.Containers[w.container]
	}
	return nil
}

// started takes in a container Beacon has not seen before, and says what its
// arrival means for the service: another version is a deployment, the same
// version in a new container is not.
func (t *Tracker) started(w who, v record.Version, at time.Time) (record.Record, *Container) {
	c := &Container{Version: v, Running: true}
	r := t.about(record.KindDeployed, at, w, c)

	svc := t.service(w.service, w.id)
	switch {
	case svc == nil:
		svc = &Service{Name: w.service, ID: w.id, Containers: map[string]*Container{}}
		key := w.service
		if w.id != "" {
			key = "id:" + w.id
		}
		t.State.Services[key] = svc
	case svc.Version.Same(v):
		r.Kind = record.KindRecreated
	default:
		before := svc.Version
		r.Before = &before
	}
	svc.Version = v
	svc.Containers[w.container] = c
	return r, c
}

// ShownAnotherPart reports whether the filter shows another part of the
// server than at Beacon's last look: beacon.yaml was changed to leave out
// more, less or something else.
func (t *Tracker) ShownAnotherPart(seen view.Listing) bool {
	return t.State.Services != nil && seen.LeavesOut != t.State.LeavesOut
}

// Reconcile compares the container list with what Beacon knew, and returns a
// record for each difference, marked inferred. The first time Beacon looks at
// a server there is nothing to compare with, and nothing is returned.
//
// When the filter shows another part of the server than before, a container
// Beacon does not know is no news by itself: it may have been there all
// along, kept back. It is taken in as on a first look, unless it runs another
// version than the one Beacon knew its service by, which is a change
// whichever way it came into view.
func (t *Tracker) Reconcile(seen view.Listing, now time.Time) []record.Record {
	first, anotherPart := t.State.Services == nil, t.ShownAnotherPart(seen)
	if first {
		t.State.Services = map[string]*Service{}
	}
	t.State.LeavesOut = seen.LeavesOut
	var (
		out   []record.Record
		quiet bool // nothing is said of the container being looked at
	)
	emit := func(r record.Record) {
		if !first && !quiet {
			r.Inferred = true
			out = append(out, r)
		}
	}

	present := map[string]bool{}
	for _, c := range inOrder(seen.Containers) {
		service, ok := c.Service()
		if !ok || c.State == "created" {
			continue // not followed, or never started
		}
		present[c.ID] = true
		w := who{service, c.ServiceID, c.ID}
		running := c.State == "running" || c.State == "paused"

		known := t.known(w)
		quiet = false
		switch {
		case known == nil:
			var r record.Record
			r, known = t.started(w, version(c.Image, c.ImageID, c.Labels), now)
			quiet = anotherPart && r.Before == nil
			emit(r)
		case running && !known.Running:
			known.Running, known.Health, known.ExitCode, known.Since = true, "", nil, nil
			emit(t.about(record.KindRestarted, now, w, known))
		}
		if !running && known.Running {
			known.Running, known.Health, known.ExitCode = false, "", c.ExitCode
			r := t.about(record.KindExited, now, w, known)
			r.ExitCode = c.ExitCode
			emit(r)
		}
		if running && c.Health != known.Health {
			known.Health = c.Health
			switch c.Health {
			case view.HealthHealthy:
				emit(t.about(record.KindHealthy, now, w, known))
			case view.HealthUnhealthy:
				emit(t.about(record.KindUnhealthy, now, w, known))
			}
		}
	}

	// A container that is gone from the server is forgotten. What its service
	// last ran is kept, so that the service coming back on the same version
	// is not taken for a deployment.
	for _, svc := range t.State.Services {
		for id := range svc.Containers {
			if !present[id] {
				delete(svc.Containers, id)
			}
		}
	}
	return out
}

// Handle returns the records one event gives rise to. imageID is asked for
// the image of a container Beacon has not seen before; an event names the
// image and does not identify it.
func (t *Tracker) Handle(e view.Event, imageID func(container string) string) []record.Record {
	service, ok := e.Service()
	if !ok {
		return nil
	}
	if t.State.Services == nil {
		t.State.Services = map[string]*Service{}
	}
	w := who{service, e.ServiceID, e.ID}
	at := time.Unix(0, e.TimeNano)
	if e.TimeNano == 0 {
		at = time.Unix(e.Time, 0)
	}

	known := t.known(w)
	var out []record.Record
	if known == nil {
		if e.Action == view.ActionHealth {
			return nil // the next look at the list will take the container in
		}
		v := version(e.Image, "", e.Labels)
		if e.Action == view.ActionStart {
			v.ImageID = imageID(e.ID)
		}
		var r record.Record
		r, known = t.started(w, v, at)
		// A container first heard of when it ended must have started; when
		// is not known.
		r.Inferred = e.Action != view.ActionStart
		out = append(out, r)
		if e.Action == view.ActionStart {
			known.Since = &at
			return out
		}
	}

	switch e.Action {
	case view.ActionStart:
		known.Running, known.Health, known.ExitCode, known.Since = true, "", nil, &at
		out = append(out, t.about(record.KindRestarted, at, w, known))
	case view.ActionDie:
		known.Running, known.Health, known.ExitCode = false, "", e.ExitCode
		r := t.about(record.KindExited, at, w, known)
		r.ExitCode = e.ExitCode
		out = append(out, r)
	case view.ActionHealth:
		if e.Health == known.Health {
			break
		}
		known.Health = e.Health
		kind := record.KindHealthy
		if e.Health == view.HealthUnhealthy {
			kind = record.KindUnhealthy
		}
		out = append(out, t.about(kind, at, w, known))
	}
	return out
}

// Running returns the record that says what is on the server now.
func (t *Tracker) Running(seen view.Listing, now time.Time) record.Record {
	since := map[string]*time.Time{}
	for _, svc := range t.State.Services {
		for id, c := range svc.Containers {
			since[id] = c.Since
		}
	}

	r := t.new(record.KindRunning, now)
	r.LeavesOut = seen.LeavesOut != ""
	r.ReportEvery = int(t.ReportEvery / time.Second)
	r.Services = []record.Running{}
	for _, c := range inOrder(seen.Containers) {
		service, ok := c.Service()
		if !ok || c.State == "created" {
			continue
		}
		r.Services = append(r.Services, record.Running{
			Service:   service,
			ServiceID: c.ServiceID,
			Container: c.ID,
			Version:   version(c.Image, c.ImageID, c.Labels),
			State:     c.State,
			Health:    c.Health,
			ExitCode:  c.ExitCode,
			Since:     since[c.ID],
		})
	}
	sort.SliceStable(r.Services, func(i, j int) bool { return r.Services[i].Service < r.Services[j].Service })
	return r
}

// Gap returns the record that says Beacon was not watching until now, if it
// had been watching before.
func (t *Tracker) Gap(now time.Time) (record.Record, bool) {
	if t.State.LastSeen.IsZero() {
		return record.Record{}, false
	}
	from := t.State.LastSeen.UTC()
	r := t.new(record.KindGap, now)
	r.From = &from
	return r, true
}

// Lost returns the record that says records were dropped before they could be
// sent: how many, and the times of the oldest and the newest of them.
func (t *Tracker) Lost(records int, from, to, now time.Time) record.Record {
	r := t.new(record.KindLost, now)
	r.Records = records
	if !from.IsZero() {
		from, to = from.UTC(), to.UTC()
		r.From, r.To = &from, &to
	}
	return r
}

// inOrder returns the containers oldest first, so that of two containers of
// one service the newer one decides what the service runs.
func inOrder(containers []view.Container) []view.Container {
	sorted := append([]view.Container(nil), containers...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Created != sorted[j].Created {
			return sorted[i].Created < sorted[j].Created
		}
		return sorted[i].ID < sorted[j].ID
	})
	return sorted
}
