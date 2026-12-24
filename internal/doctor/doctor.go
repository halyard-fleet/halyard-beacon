// Package doctor says what state Beacon is in on this server, what is
// missing, and what to do about it.
//
// It looks through the filter, like Beacon itself, so it sees nothing Beacon
// does not.
package doctor

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/outbox"
	"halyard/beacon/internal/view"
	"halyard/beacon/internal/watch"
)

// Options say where to look.
type Options struct {
	// ConfigPath is where beacon.yaml is, and DataDir where Beacon keeps its
	// records and what it knows. Left empty, they are not checked.
	ConfigPath string
	DataDir    string
	// FilterSocket is the socket the filter listens on.
	FilterSocket string
	// DockerSockets are the places a Docker socket is usually found. Beacon
	// must be able to reach none of them.
	DockerSockets []string
}

// DefaultDockerSockets are the usual places for a Docker socket.
var DefaultDockerSockets = []string{"/var/run/docker.sock", "/run/docker.sock"}

// A container the doctor asks about to see what answers. No container has
// this name, so a Docker socket in the filter's place answers "no such
// container" and shows nothing.
const probe = "/containers/halyard-beacon-doctor-probe"

// A tag that ends in something that looks like a commit: 7 to 40 hex digits,
// at least one of them a letter, so that a date or a version number is not
// taken for one.
var commitInTag = regexp.MustCompile(`(?:^|[-_.])([0-9a-f]{7,40})$`)

const howToLabel = `add the standard label where the image is built, for example
docker build --label org.opencontainers.image.revision=$(git rev-parse HEAD) ...
or under "build: labels:" in the Compose file`

// Run writes the report to out and returns how many problems it found.
func Run(ctx context.Context, out io.Writer, o Options) int {
	r := &report{out: out}
	fmt.Fprint(out, "Halyard Beacon doctor\n\n")

	every, idLabel := config.DefaultReportEvery, config.DefaultServiceIDLabel
	if o.ConfigPath != "" {
		if cfg, ok := r.config(o.ConfigPath); ok {
			every, idLabel = cfg.ReportEvery, cfg.ServiceIDLabel
		}
	}
	if o.DataDir != "" {
		r.data(o.DataDir, every)
	}
	if o.ConfigPath != "" || o.DataDir != "" {
		fmt.Fprintln(out)
	}

	r.ownSocket(o.DockerSockets)
	if containers, ok := r.filter(ctx, o.FilterSocket); ok {
		fmt.Fprintln(out)
		r.services(containers, idLabel)
	}

	fmt.Fprintln(out)
	if r.problems == 0 {
		fmt.Fprintln(out, "No problems found.")
	} else {
		fmt.Fprintf(out, "%d problem(s) found.\n", r.problems)
	}
	return r.problems
}

// config checks that beacon.yaml can be read.
func (r *report) config(path string) (config.Config, bool) {
	cfg, err := config.Load(path)
	if err != nil {
		r.line("FAIL", 0, "configuration does not load", err.Error(),
			"a beacon.yaml needs no more than this:\n"+config.Example)
		return cfg, false
	}
	r.line("ok", 0, "configuration loads",
		fmt.Sprintf("server=%q environment=%q, saying what runs every %s", cfg.Server, cfg.Environment, cfg.ReportEvery))
	return cfg, true
}

// data checks that Beacon can keep its records, and says what is waiting and
// when Beacon last looked at the server.
func (r *report) data(dir string, every time.Duration) {
	trial, err := os.CreateTemp(dir, ".doctor-*")
	if err != nil {
		r.line("FAIL", 0, "records cannot be kept in "+dir, err.Error(),
			"give Beacon a directory it can write to, on a disk that outlives its container")
		return
	}
	trial.Close()
	os.Remove(trial.Name())

	stats, err := outbox.Inspect(filepath.Join(dir, "outbox"))
	if err != nil {
		r.line("FAIL", 0, "the records kept in "+dir+" cannot be read", err.Error())
		return
	}
	r.line("ok", 0, "records are kept in "+dir,
		fmt.Sprintf("%d waiting (%s); this version keeps them and does not send them yet", stats.Records, size(stats.Bytes)))
	if stats.Lost.Records > 0 {
		r.line("warn", 0, fmt.Sprintf("%d record(s) were dropped to keep the disk from filling", stats.Lost.Records),
			fmt.Sprintf("the oldest ones, from %s to %s", stats.Lost.From.Format(time.RFC3339), stats.Lost.To.Format(time.RFC3339)))
	}

	state, err := watch.LoadState(filepath.Join(dir, "state.json"))
	switch {
	case err != nil:
		r.line("FAIL", 0, "what Beacon knows of this server cannot be read", err.Error())
	case state.LastSeen.IsZero():
		r.line("warn", 0, "Beacon has not looked at this server yet",
			"start it with `halyard-beacon run`")
	case !state.Watching(every, time.Now()):
		r.line("warn", 0, "Beacon does not seem to be running",
			"it last looked at this server at "+state.LastSeen.UTC().Format(time.RFC3339),
			"start it with `halyard-beacon run`")
	default:
		r.line("ok", 0, "Beacon is running",
			"it last looked at this server at "+state.LastSeen.UTC().Format(time.RFC3339))
	}
	if id, ok := watch.ReadIdentity(dir); ok {
		r.line("ok", 0, "this Beacon is "+id,
			"its records carry this id, and keep it when the server is renamed")
	}
}

func size(bytes int64) string {
	switch {
	case bytes >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(bytes)/(1<<20))
	case bytes >= 1<<10:
		return fmt.Sprintf("%.1f kB", float64(bytes)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", bytes)
}

// ownSocket checks that Beacon itself cannot reach Docker.
func (r *report) ownSocket(sockets []string) {
	var reachable []string
	for _, path := range sockets {
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			reachable = append(reachable, path)
		}
	}
	if len(reachable) == 0 {
		r.line("ok", 0, "Beacon has no Docker socket of its own")
		return
	}
	r.line("FAIL", 0, "Beacon can reach a Docker socket: "+strings.Join(reachable, ", "),
		"whoever reaches that socket reaches the machine, and every container's environment",
		"run Beacon where no Docker socket is mounted; only the filter holds it")
}

// filter checks that the filter answers, and that it is the filter.
func (r *report) filter(ctx context.Context, socket string) ([]view.Container, bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := view.NewClient(socket)

	ping, err := client.Ask(ctx, http.MethodGet, "/_ping")
	if err != nil {
		r.line("FAIL", 0, "nothing answers at "+socket,
			err.Error(),
			"start halyard-beacon-filter, and give Beacon the directory its socket is in")
		return nil, false
	}
	if ping.Status == http.StatusOK || ping.Server != view.ServerName {
		r.line("FAIL", 0, "what answers at "+socket+" is not the filter",
			"it looks like the Docker socket itself, which must never be given to Beacon",
			"point Beacon at the socket halyard-beacon-filter listens on")
		return nil, false
	}

	containers, err := client.Containers(ctx)
	if err != nil {
		r.line("FAIL", 0, "the filter does not give the container list",
			err.Error(),
			"check that the filter can reach the Docker socket it was started with")
		return nil, false
	}
	r.line("ok", 0, "the filter answers at "+socket,
		fmt.Sprintf("%d container(s) on this server", len(containers)))

	inspect, errInspect := client.Ask(ctx, http.MethodGet, probe+"/json")
	write, errWrite := client.Ask(ctx, http.MethodPost, probe+"/stop")
	if errInspect != nil || errWrite != nil ||
		inspect.Status != http.StatusNotFound || write.Status != http.StatusMethodNotAllowed {
		r.line("FAIL", 0, "the filter lets through more than the container list and events",
			fmt.Sprintf("inspecting a container was answered %d, stopping one %d", inspect.Status, write.Status),
			"use the halyard-beacon-filter this Beacon was released with")
		return nil, false
	}
	r.line("ok", 0, "the filter refuses the rest: inspecting a container, anything that writes")

	stream, err := client.Events(ctx, 0)
	if err != nil {
		r.line("FAIL", 0, "the filter does not open the event stream", err.Error())
		return nil, false
	}
	stream.Close()
	r.line("ok", 0, "the event stream opens")
	return containers, true
}

// services says, for each service Beacon follows, whether its version names a
// commit, whether it has a health check, and whether it has an id of its own.
func (r *report) services(containers []view.Container, idLabel string) {
	type followed struct {
		service string
		view.Container
	}
	var services []followed
	var others, unnamed, byName []string
	sharing := map[string][]string{} // a service id, and the services that carry it
	for _, c := range containers {
		if service, ok := c.Service(); ok {
			services = append(services, followed{service, c})
		} else {
			others = append(others, c.Name)
		}
	}
	sort.Slice(services, func(i, j int) bool {
		if services[i].service != services[j].service {
			return services[i].service < services[j].service
		}
		return services[i].Name < services[j].Name
	})

	if len(services) == 0 {
		r.line("warn", 0, "no Compose service is on this server",
			"Beacon follows containers that Compose started as a service, and has nothing to report yet")
	}
	howShown := false
	for _, s := range services {
		head := s.service + ": " + s.Image
		switch {
		case s.State == "running":
			r.line("ok", 0, head)
		case s.State == "exited" && s.ExitCode != nil && *s.ExitCode == 0:
			r.line("ok", 0, head, "ran and ended with exit code 0")
		case s.State == "exited" && s.ExitCode != nil:
			r.line("warn", 0, head, fmt.Sprintf("not running: ended with exit code %d", *s.ExitCode))
		default:
			r.line("warn", 0, head, "not running: "+s.State)
		}

		revision := s.Labels[view.LabelRevision]
		switch {
		case strings.HasSuffix(revision, "-dirty"):
			// The mark `git describe --dirty` gives, and what a build can put
			// in the label to say the same.
			r.line("warn", 1, "revision "+revision,
				"the image was built with changes that are in no commit, so the commit does not say all that runs",
				"commit them, or build from a clean checkout")
		case revision != "" && s.Labels[view.LabelSource] != "":
			r.line("ok", 1, "revision "+revision, "of "+s.Labels[view.LabelSource])
		case revision != "":
			r.line("warn", 1, "revision "+revision,
				"no source label, so nothing says which repository the commit is in",
				"set "+view.LabelSource+" beside the revision; a revision set alone may also be the base image's")
		default:
			if commit := commitIn(s.Image); commit != "" {
				details := []string{"the tag looks like it carries a commit (" + commit + "); Beacon reads the label"}
				if !howShown {
					details, howShown = append(details, howToLabel), true
				}
				r.line("warn", 1, "no revision label", details...)
			} else {
				unnamed = append(unnamed, s.service)
			}
		}

		if s.SourceHeldCredentials {
			r.line("warn", 1, "its source label holds a user name or password",
				"Beacon does not pass it on, but anyone who can read the image's labels can read it",
				"build the image with the address alone, and replace the credential: it has been exposed")
		}

		switch {
		case s.ServiceID != "":
			r.line("ok", 1, "id "+s.ServiceID)
			if !contains(sharing[s.ServiceID], s.service) {
				sharing[s.ServiceID] = append(sharing[s.ServiceID], s.service)
			}
		case s.ServiceIDRefused:
			r.line("warn", 1, "its "+idLabel+" label is not a UUID, and is not read",
				"set it to one, for example from `uuidgen`")
			byName = append(byName, s.service)
		default:
			byName = append(byName, s.service)
		}

		if s.State != "running" {
			continue
		}
		if s.Health == "" {
			r.line("warn", 1, "no health check",
				"Beacon will report when it exits or restarts, not whether it works",
				`add a HEALTHCHECK to the image, or "healthcheck:" to the service in the Compose file`)
		} else {
			r.line("ok", 1, "health check: "+s.Health)
		}
	}

	if len(unnamed) > 0 {
		details := []string{
			strings.Join(unnamed, ", "),
			"their deployments are reported, but cannot be tied to a commit",
			"expected for an image you did not build; for your own:",
		}
		if !howShown {
			details = append(details, howToLabel)
		} else {
			details = append(details, "add the label as above")
		}
		r.line("warn", 0, fmt.Sprintf("%d service(s) run an image that names no commit", len(unnamed)), details...)
	}
	for _, id := range sorted(sharing) {
		if services := sharing[id]; len(services) > 1 {
			r.line("FAIL", 0, fmt.Sprintf("%d services carry the same id, %s", len(services), id),
				strings.Join(services, ", "),
				"Beacon takes them for one service, and their records run together",
				"give each a UUID of its own in its "+idLabel+" label")
		}
	}
	if len(byName) > 0 {
		r.line("ok", 0, fmt.Sprintf("%d service(s) are followed by their name", len(unique(byName))),
			"renaming one, or its project, starts a new history for it",
			"to carry a service's history through a rename, give it an id of its own in the Compose file:",
			"    labels:",
			"      "+idLabel+": <a UUID of its own, for example from `uuidgen`>")
	}
	if len(others) > 0 {
		sort.Strings(others)
		r.line("ok", 0, fmt.Sprintf("%d container(s) are not followed", len(others)),
			"they belong to no Compose service, or were started by `docker compose run`",
			strings.Join(others, ", "))
	}
}

func contains(all []string, one string) bool {
	for _, s := range all {
		if s == one {
			return true
		}
	}
	return false
}

func unique(all []string) []string {
	var out []string
	for _, s := range all {
		if !contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func sorted(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// commitIn returns what looks like a commit at the end of an image's tag.
func commitIn(image string) string {
	colon := strings.LastIndex(image, ":")
	if colon < 0 || strings.Contains(image[colon:], "/") {
		return "" // no tag: the colon, if any, belongs to a registry port
	}
	m := commitInTag.FindStringSubmatch(image[colon+1:])
	if m == nil || !strings.ContainsAny(m[1], "abcdef") {
		return ""
	}
	return m[1]
}

// report writes lines the way Halyard Fleet's doctor does: a status, what was
// checked, and under it what was found and what to do.
type report struct {
	out      io.Writer
	problems int
}

// line writes one check. depth 1 is a check that belongs to the line above.
func (r *report) line(status string, depth int, text string, details ...string) {
	if status == "FAIL" {
		r.problems++
	}
	indent := strings.Repeat("        ", depth)
	fmt.Fprintf(r.out, "  %-4s  %s%s\n", status, indent, text)
	for _, detail := range details {
		for _, part := range strings.Split(detail, "\n") {
			fmt.Fprintf(r.out, "        %s%s\n", indent, part)
		}
	}
}
