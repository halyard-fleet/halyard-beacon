package watch

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"halyard/beacon/internal/record"
	"halyard/beacon/internal/view"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func after(seconds int) time.Time { return t0.Add(time.Duration(seconds) * time.Second) }

func newTracker() *Tracker {
	n := 0
	return &Tracker{
		Server: "acme-prod-1", Environment: "prod", State: &State{},
		NewID: func() string { n++; return fmt.Sprint(n) },
	}
}

func labels(service string, more ...string) map[string]string {
	l := map[string]string{view.LabelComposeProject: "shop", view.LabelComposeService: service}
	for i := 0; i+1 < len(more); i += 2 {
		l[more[i]] = more[i+1]
	}
	return l
}

// api returns the api service's container with the given id, running image
// shop_api:<n>, built from commit c<n>.
func api(id string, n int) view.Container {
	return view.Container{
		ID: id, Name: "shop_api", Image: fmt.Sprintf("shop_api:%d", n), ImageID: fmt.Sprintf("sha256:%d", n),
		State: "running", Created: int64(n),
		Labels: labels("api", view.LabelRevision, fmt.Sprintf("c%d", n)),
	}
}

func event(action, id string, n, second int) view.Event {
	return view.Event{
		Time: after(second).Unix(), TimeNano: after(second).UnixNano(), Action: action,
		ID: id, Name: "shop_api", Image: fmt.Sprintf("shop_api:%d", n),
		Labels: labels("api", view.LabelRevision, fmt.Sprintf("c%d", n)),
	}
}

func code(n int) *int { return &n }

// imageOf answers Tracker.Handle's question from a container list.
func imageOf(containers ...view.Container) func(string) string {
	return func(id string) string {
		for _, c := range containers {
			if c.ID == id {
				return c.ImageID
			}
		}
		return ""
	}
}

// said writes records one a line, the way a test wants to read them.
func said(records []record.Record) string {
	var b strings.Builder
	for _, r := range records {
		fmt.Fprintf(&b, "%s %s %s", r.Time.Format("15:04:05"), r.Kind, r.Service)
		if r.Version != nil {
			fmt.Fprintf(&b, " %s", r.Version.Revision)
		}
		if r.Before != nil {
			fmt.Fprintf(&b, " before=%s", r.Before.Revision)
		}
		if r.ExitCode != nil {
			fmt.Fprintf(&b, " exit=%d", *r.ExitCode)
		}
		if r.Inferred {
			b.WriteString(" inferred")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func expect(t *testing.T, got []record.Record, want ...string) {
	t.Helper()
	wanted := ""
	if len(want) > 0 {
		wanted = strings.Join(want, "\n") + "\n"
	}
	if said(got) != wanted {
		t.Errorf("got:\n%swant:\n%s", said(got), wanted)
	}
}

func TestTheFirstLookSaysNothingChanged(t *testing.T) {
	tr := newTracker()
	server := []view.Container{api("a1", 1)}

	expect(t, tr.Reconcile(server, t0))
	expect(t, tr.Reconcile(server, after(60)))

	running := tr.Running(server, after(60))
	if running.Kind != record.KindRunning || len(running.Services) != 1 ||
		running.Services[0].Service != "shop/api" || running.Services[0].Version.Revision != "c1" ||
		running.Server != "acme-prod-1" || running.Environment != "prod" {
		t.Errorf("the running record is wrong: %+v", running)
	}
}

func TestADeploymentSeenAsItHappens(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	// Compose stops the old container and starts a new one on another image.
	expect(t, tr.Handle(withExit(event(view.ActionDie, "a1", 1, 10), 0), nil),
		"12:00:10 exited shop/api c1 exit=0")
	next := api("a2", 2)
	got := tr.Handle(event(view.ActionStart, "a2", 2, 11), imageOf(next))
	expect(t, got, "12:00:11 deployed shop/api c2 before=c1")
	if got[0].Version.ImageID != "sha256:2" || got[0].Before.ImageID != "sha256:1" || got[0].Container != "a2" {
		t.Errorf("the deployment does not identify its images: %+v before %+v", got[0].Version, got[0].Before)
	}

	health := event(view.ActionHealth, "a2", 2, 30)
	health.Health = view.HealthHealthy
	expect(t, tr.Handle(health, nil), "12:00:30 healthy shop/api c2")
	expect(t, tr.Handle(health, nil)) // told twice, said once

	// The list agrees with what the events said, so it adds nothing.
	next.Health = view.HealthHealthy
	expect(t, tr.Reconcile([]view.Container{next}, after(60)))
	if since := tr.Running([]view.Container{next}, after(60)).Services[0].Since; since == nil || !since.Equal(after(11)) {
		t.Errorf("running since %v, want %v", since, after(11))
	}
}

func TestACrashAndARestartAreNotADeployment(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	expect(t, tr.Handle(withExit(event(view.ActionDie, "a1", 1, 10), 137), nil),
		"12:00:10 exited shop/api c1 exit=137")
	expect(t, tr.Handle(event(view.ActionStart, "a1", 1, 12), nil),
		"12:00:12 restarted shop/api c1")
}

func TestANewContainerOnTheSameImageIsNotADeployment(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	tr.Handle(withExit(event(view.ActionDie, "a1", 1, 10), 0), nil)
	expect(t, tr.Handle(event(view.ActionStart, "a2", 1, 11), imageOf(api("a2", 1))),
		"12:00:11 recreated shop/api c1")
}

func TestTheSameTagOnAnotherImageIsADeployment(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	rebuilt := api("a2", 1)
	rebuilt.ImageID = "sha256:rebuilt"
	expect(t, tr.Handle(event(view.ActionStart, "a2", 1, 11), imageOf(rebuilt)),
		"12:00:11 deployed shop/api c1 before=c1")
}

func TestAServiceSeenForTheFirstTimeIsADeploymentFromNothing(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	worker := view.Event{
		TimeNano: after(5).UnixNano(), Action: view.ActionStart, ID: "w1", Image: "shop_worker:1",
		Labels: labels("worker"),
	}
	got := tr.Handle(worker, func(string) string { return "sha256:w" })
	expect(t, got, "12:00:05 deployed shop/worker ")
	if got[0].Before != nil {
		t.Errorf("a first deployment has a version before it: %+v", got[0].Before)
	}
}

func TestWhatHappenedWhileBeaconWasAwayIsInferred(t *testing.T) {
	tr := newTracker()
	db := view.Container{ID: "d1", Image: "postgres:18", ImageID: "sha256:pg", State: "running", Created: 1, Labels: labels("db")}
	job := view.Container{ID: "j1", Image: "shop_job:1", ImageID: "sha256:j", State: "running", Created: 1, Labels: labels("job")}
	tr.Reconcile([]view.Container{api("a1", 1), db, job}, t0)
	tr.State.LastSeen = t0

	// Beacon comes back an hour later: api was deployed and is unhealthy, the
	// job ended, and the database is as it was.
	deployed := api("a2", 2)
	deployed.Health = view.HealthUnhealthy
	job.State, job.ExitCode = "exited", code(1)

	gap, ok := tr.Gap(after(3600))
	if !ok || !gap.From.Equal(t0) || !gap.Time.Equal(after(3600)) {
		t.Errorf("the gap is wrong: %+v", gap)
	}
	expect(t, tr.Reconcile([]view.Container{deployed, db, job}, after(3600)),
		"13:00:00 exited shop/job  exit=1 inferred",
		"13:00:00 deployed shop/api c2 before=c1 inferred",
		"13:00:00 unhealthy shop/api c2 inferred",
	)
	if _, kept := tr.State.Services["shop/api"].Containers["a1"]; kept {
		t.Error("a container that is gone is still remembered")
	}

	// The job is started again while Beacon is away once more.
	job.State, job.ExitCode = "running", nil
	expect(t, tr.Reconcile([]view.Container{deployed, db, job}, after(7200)),
		"14:00:00 restarted shop/job  inferred")
}

func TestAContainerThatCameAndWentUnseen(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	// Its start was missed; the first thing heard of it is that it ended.
	expect(t, tr.Handle(withExit(event(view.ActionDie, "a2", 2, 20), 1), nil),
		"12:00:20 deployed shop/api c2 before=c1 inferred",
		"12:00:20 exited shop/api c2 exit=1",
	)
	// The list then shows it ended, which is already said.
	ended := api("a2", 2)
	ended.State, ended.ExitCode = "exited", code(1)
	expect(t, tr.Reconcile([]view.Container{ended}, after(60)))
}

func TestWhatIsNotAServiceIsNotFollowed(t *testing.T) {
	tr := newTracker()
	plain := view.Container{ID: "p1", Image: "alpine:3", ImageID: "sha256:a", State: "running"}
	oneOff := view.Container{ID: "o1", Image: "shop_api:1", ImageID: "sha256:1", State: "exited", ExitCode: code(1),
		Labels: labels("migrate", view.LabelComposeOneOff, "True")}
	neverStarted := api("n1", 3)
	neverStarted.State = "created"
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	expect(t, tr.Reconcile([]view.Container{api("a1", 1), plain, oneOff, neverStarted}, after(60)))
	expect(t, tr.Handle(view.Event{TimeNano: after(61).UnixNano(), Action: view.ActionDie, ID: "p1", Image: "alpine:3"}, nil))
	if got := tr.Running([]view.Container{api("a1", 1), plain, oneOff, neverStarted}, after(62)); len(got.Services) != 1 {
		t.Errorf("the running record lists %d containers, want 1", len(got.Services))
	}
}

func TestNoGapBeforeTheFirstLook(t *testing.T) {
	if _, ok := newTracker().Gap(t0); ok {
		t.Error("a gap was reported by a Beacon that had never watched")
	}
}

func withExit(e view.Event, exit int) view.Event {
	e.ExitCode = &exit
	return e
}

const serviceID = "7c1e0d3a-5b1f-4e0a-9c57-2f6d1b8a4e11"

// named returns the api container under another service name, with the id
// the project gave the service, if any.
func named(c view.Container, service, id string) view.Container {
	labels := map[string]string{}
	for k, v := range c.Labels {
		labels[k] = v
	}
	labels[view.LabelComposeService] = service
	c.Labels, c.ServiceID = labels, id
	return c
}

func TestAServiceWithAnIDKeepsItsHistoryWhenRenamed(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{named(api("a1", 1), "api", serviceID)}, t0)

	// The service is renamed, and deployed on a new version, while Beacon is
	// away. It is the same service: the version before it is known.
	got := tr.Reconcile([]view.Container{named(api("a2", 2), "web-api", serviceID)}, after(60))
	expect(t, got, "12:01:00 deployed shop/web-api c2 before=c1 inferred")
	if got[0].ServiceID != serviceID {
		t.Errorf("the record carries the id %q, want %q", got[0].ServiceID, serviceID)
	}

	// Renamed again, seen as it happens, on the same version.
	renamed := named(api("a3", 2), "public-api", serviceID)
	start := event(view.ActionStart, "a3", 2, 90)
	start.Labels, start.ServiceID = renamed.Labels, serviceID
	expect(t, tr.Handle(start, imageOf(renamed)), "12:01:30 recreated shop/public-api c2")

	running := tr.Running([]view.Container{renamed}, after(120))
	if running.Services[0].ServiceID != serviceID || running.Services[0].Service != "shop/public-api" {
		t.Errorf("the running record is wrong: %+v", running.Services[0])
	}
}

func TestAServiceWithoutAnIDIsANewOneWhenRenamed(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	got := tr.Reconcile([]view.Container{named(api("a2", 1), "web-api", "")}, after(60))
	expect(t, got, "12:01:00 deployed shop/web-api c1 inferred")
	if got[0].Before != nil {
		t.Errorf("a service known only by a new name has a version before it: %+v", got[0].Before)
	}
}

func TestGivingAServiceAnIDDoesNotStartItsHistoryAgain(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{api("a1", 1)}, t0)

	// The id is added: Compose makes a new container on the same image.
	expect(t, tr.Reconcile([]view.Container{named(api("a2", 1), "api", serviceID)}, after(60)),
		"12:01:00 recreated shop/api c1 inferred")
	// From then on a rename is followed.
	expect(t, tr.Reconcile([]view.Container{named(api("a3", 2), "web-api", serviceID)}, after(120)),
		"12:02:00 deployed shop/web-api c2 before=c1 inferred")
	// And taking the id away again leaves it the same service, by its name.
	expect(t, tr.Reconcile([]view.Container{named(api("a4", 2), "web-api", "")}, after(180)),
		"12:03:00 recreated shop/web-api c2 inferred")
}

func TestAnotherIDIsAnotherService(t *testing.T) {
	tr := newTracker()
	tr.Reconcile([]view.Container{named(api("a1", 1), "api", serviceID)}, t0)

	other := "00000000-0000-4000-8000-000000000001"
	got := tr.Reconcile([]view.Container{named(api("a2", 1), "api", other)}, after(60))
	expect(t, got, "12:01:00 deployed shop/api c1 inferred")
	if got[0].Before != nil {
		t.Error("a service with another id was taken for the one that had the name before")
	}
}
