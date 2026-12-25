// Package filter is the only part of Halyard Beacon that holds the Docker
// socket.
//
// Access to that socket is access to the machine, and inspecting a container
// shows its environment, where secrets live. So Beacon never touches the
// socket. It asks the filter, and the filter can do two things: list the
// containers, and follow three kinds of container event.
//
// The filter is not a proxy. Nothing a caller sends reaches Docker: the two
// requests the filter makes are written out below, and the only part a caller
// can vary is one number. What Docker answers is not passed on either. The
// filter reads it and writes its own answer, holding the fields named in
// package view and nothing else, so a container's command line, its mounts
// and any label not on the list never leave this process.
//
// A repository address in the source label passes without the user name and
// password it may hold.
//
// One label is chosen by whoever runs the filter: the one a project gives a
// service to say which service it is. It is set here and never by a caller,
// who could otherwise ask for any label by naming it; and only a UUID passes.
//
// Whoever runs the filter can also have it keep whole Compose projects, or
// single services, back by name. What is kept back is in neither answer, and
// a caller cannot change which names those are.
//
// It is meant to be read in one sitting. Keep it that way.
package filter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"halyard/beacon/internal/view"
)

// The two requests the filter makes of Docker.
//
// Neither names an API version. A fixed version is too new for an older
// daemon or too old for a newer one, and the fields read here have been the
// same for years.
const (
	listPath   = "/containers/json?all=1"
	eventsPath = "/events?filters=" + eventFilters
	// eventFilters is {"type":["container"],"event":["start","die","health_status"]}.
	// Without it the stream carries the command line of every exec, health
	// probes included.
	eventFilters = "%7B%22type%22%3A%5B%22container%22%5D%2C%22event%22%3A%5B%22start%22%2C%22die%22%2C%22health_status%22%5D%7D"
)

var (
	sinceRe = regexp.MustCompile(`^[0-9]{1,12}$`)
	// Docker's status text for a stopped container: "Exited (137) 2 hours ago".
	exitedRe = regexp.MustCompile(`^Exited \((\d+)\)`)
	// And for a running one with a health check: "Up 3 hours (healthy)".
	healthRe = regexp.MustCompile(`\((healthy|unhealthy|health: starting)\)$`)
	uuidRe   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// Filter answers /containers and /events, and refuses everything else.
type Filter struct {
	// IDLabel is the label a service's id is read from. Empty reads none.
	IDLabel string
	// LeaveOut names what is kept back. ReportOnly, when it is set, names what
	// alone is shown, and everything else is kept back. A name is a Compose
	// project, or one service of one as "project/service". At most one of the
	// two is set; see leftOut.
	LeaveOut, ReportOnly []string
	// Log is told, once, which of those names nothing on the server goes by.
	// It is the filter's own log and stays on the server. Nil is told nothing.
	Log io.Writer

	docker    *http.Client
	unmatched sync.Once
}

// New returns a filter in front of the Docker socket at dockerSocket.
func New(dockerSocket string) *Filter {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", dockerSocket)
		},
	}
	return &Filter{docker: &http.Client{Transport: transport}}
}

func (f *Filter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Server", view.ServerName)
	if r.Method != http.MethodGet {
		http.Error(w, "the filter only reads", http.StatusMethodNotAllowed)
		return
	}
	switch r.URL.Path {
	case "/containers":
		f.containers(w, r)
	case "/events":
		f.events(w, r)
	default:
		http.Error(w, "the filter answers /containers and /events, nothing else", http.StatusNotFound)
	}
}

// ask makes one of the two requests. path is always a constant from this
// file, with at most a checked number added.
func (f *Filter) ask(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.docker.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("docker answered %d", resp.StatusCode)
	}
	return resp, nil
}

// dockerContainer names the fields read from Docker's container list. What is
// not named here is never decoded.
type dockerContainer struct {
	ID      string `json:"Id"`
	Names   []string
	Image   string
	ImageID string
	State   string
	Status  string
	Created int64
	Labels  map[string]string
	Health  *struct{ Status string }
}

func (f *Filter) containers(w http.ResponseWriter, r *http.Request) {
	resp, err := f.ask(r.Context(), listPath)
	if err != nil {
		http.Error(w, "docker did not give the container list", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	var listed []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		http.Error(w, "docker's container list could not be read", http.StatusBadGateway)
		return
	}
	f.unmatched.Do(func() { f.sayUnmatched(listed) })
	out := make([]view.Container, 0, len(listed))
	for _, c := range listed {
		if f.leftOut(c.Labels) {
			continue
		}
		seen := container(c)
		seen.SourceHeldCredentials = bare(seen.Labels)
		seen.ServiceID, seen.ServiceIDRefused = f.serviceID(c.Labels)
		out = append(out, seen)
	}
	// That something is kept back is said, and by a mark made from the names
	// in beacon.yaml alone: it is the same whatever is on the server.
	if mark := view.Mark(f.LeaveOut, f.ReportOnly); mark != "" {
		w.Header().Set(view.HeaderLeavesOut, mark)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// leftOut reports whether a container with these labels is kept back. With
// ReportOnly set that is every container it does not name, those Compose did
// not start included; otherwise it is the containers LeaveOut names.
func (f *Filter) leftOut(all map[string]string) bool {
	if len(f.ReportOnly) > 0 {
		return !named(f.ReportOnly, all)
	}
	return named(f.LeaveOut, all)
}

// named reports whether one of names is the Compose project these labels say
// the container belongs to, or its service as "project/service". Names are
// compared as they are written; there are no patterns.
func named(names []string, all map[string]string) bool {
	project, service := all[view.LabelComposeProject], all[view.LabelComposeService]
	if project == "" {
		return false
	}
	for _, name := range names {
		if name == project || (service != "" && name == project+"/"+service) {
			return true
		}
	}
	return false
}

// sayUnmatched writes to the filter's log each name that nothing on the
// server goes by. A misspelt name does nothing, and nothing else can say so:
// Beacon is not told what the names keep from it.
func (f *Filter) sayUnmatched(listed []dockerContainer) {
	if f.Log == nil {
		return
	}
	setting, names := "leave_out", f.LeaveOut
	if len(f.ReportOnly) > 0 {
		setting, names = "report_only", f.ReportOnly
	}
	for _, name := range names {
		found := false
		for _, c := range listed {
			found = found || named([]string{name}, c.Labels)
		}
		if !found {
			fmt.Fprintf(f.Log, "halyard-beacon-filter: %s names %q, and nothing on this server is called that now; names are exact\n", setting, name)
		}
	}
}

func container(c dockerContainer) view.Container {
	out := view.Container{
		ID:      c.ID,
		Image:   c.Image,
		ImageID: c.ImageID,
		State:   c.State,
		Health:  health(c),
		Created: c.Created,
		Labels:  labels(c.Labels),
	}
	if len(c.Names) > 0 {
		out.Name = strings.TrimPrefix(c.Names[0], "/")
	}
	if c.State == "exited" {
		if m := exitedRe.FindStringSubmatch(c.Status); m != nil {
			if code, err := strconv.Atoi(m[1]); err == nil {
				out.ExitCode = &code
			}
		}
	}
	return out
}

// health reads a container's health. Newer daemons give it as a field; older
// ones only at the end of the status text.
func health(c dockerContainer) string {
	status := ""
	if c.Health != nil {
		status = c.Health.Status
	} else if m := healthRe.FindStringSubmatch(c.Status); m != nil {
		status = strings.TrimPrefix(m[1], "health: ")
	}
	switch status {
	case view.HealthHealthy, view.HealthUnhealthy, view.HealthStarting:
		return status
	}
	return ""
}

// serviceID reads a service's id from its label. It passes a UUID and nothing
// else, so that a label put there by mistake cannot carry text out; refused
// says the label is set to something else.
func (f *Filter) serviceID(all map[string]string) (id string, refused bool) {
	value := all[f.IDLabel]
	if f.IDLabel == "" || value == "" {
		return "", false
	}
	if !uuidRe.MatchString(value) {
		return "", true
	}
	return strings.ToLower(value), false
}

// labels keeps the labels on the list and drops the rest.
func labels(all map[string]string) map[string]string {
	var kept map[string]string
	for _, name := range view.Labels {
		if value, ok := all[name]; ok {
			if kept == nil {
				kept = make(map[string]string)
			}
			kept[name] = value
		}
	}
	return kept
}

// bare takes the user name and password out of the source label's address.
// A build that copies the address from the checkout's remote can leave an
// access token there. It reports whether an http address held any; the user
// name of an ssh address ("git") is dropped too, and is no secret.
func bare(kept map[string]string) (held bool) {
	value, ok := kept[view.LabelSource]
	if !ok || !strings.Contains(value, "@") {
		return false
	}
	u, err := url.Parse(value)
	switch {
	case err != nil && strings.Contains(value, "://"):
		// An address that cannot be read cannot be cleaned, and is not passed.
		delete(kept, view.LabelSource)
		return true
	case err != nil || u.User == nil:
		return false // not an address with a user in it: "git@host:path", or plain text
	}
	u.User = nil
	kept[view.LabelSource] = u.String()
	return u.Scheme == "http" || u.Scheme == "https"
}

// dockerEvent names the fields read from one event.
type dockerEvent struct {
	Type   string
	Action string
	Actor  struct {
		ID         string
		Attributes map[string]string
	}
	Time     int64 `json:"time"`
	TimeNano int64 `json:"timeNano"`
}

func (f *Filter) events(w http.ResponseWriter, r *http.Request) {
	path := eventsPath
	if since := r.URL.Query().Get("since"); since != "" {
		if !sinceRe.MatchString(since) {
			http.Error(w, "since is a number of seconds", http.StatusBadRequest)
			return
		}
		path += "&since=" + since
	}
	resp, err := f.ask(r.Context(), path)
	if err != nil {
		http.Error(w, "docker did not open the event stream", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	flush := func() {}
	if flusher, ok := w.(http.Flusher); ok {
		flush = flusher.Flush
	}
	flush()

	in, out := json.NewDecoder(resp.Body), json.NewEncoder(w)
	for {
		var e dockerEvent
		if err := in.Decode(&e); err != nil {
			return // Docker closed the stream, or the caller left.
		}
		if f.leftOut(e.Actor.Attributes) {
			continue
		}
		if seen, ok := event(e); ok {
			bare(seen.Labels)
			seen.ServiceID, _ = f.serviceID(e.Actor.Attributes)
			if err := out.Encode(seen); err != nil {
				return
			}
			flush()
		}
	}
}

// event turns one of Docker's events into one of ours. It reports false for
// anything other than a container starting, ending or changing health, so
// that the pinned filter above is not the only thing keeping the rest out.
func event(e dockerEvent) (view.Event, bool) {
	if e.Type != "container" {
		return view.Event{}, false
	}
	out := view.Event{
		Time:     e.Time,
		TimeNano: e.TimeNano,
		ID:       e.Actor.ID,
		Name:     e.Actor.Attributes["name"],
		Image:    e.Actor.Attributes["image"],
		Labels:   labels(e.Actor.Attributes),
	}
	switch e.Action {
	case "start":
		out.Action = view.ActionStart
	case "die":
		out.Action = view.ActionDie
		if code, err := strconv.Atoi(e.Actor.Attributes["exitCode"]); err == nil {
			out.ExitCode = &code
		}
	case "health_status: healthy":
		out.Action, out.Health = view.ActionHealth, view.HealthHealthy
	case "health_status: unhealthy":
		out.Action, out.Health = view.ActionHealth, view.HealthUnhealthy
	default:
		return view.Event{}, false
	}
	return out, true
}
