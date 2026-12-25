package watch

import (
	"encoding/json"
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

// shown is the container list as the filter gives it when it keeps nothing
// back.
func shown(containers ...view.Container) view.Listing {
	return view.Listing{Containers: containers}
}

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

	expect(t, tr.Reconcile(shown(server...), t0))
	expect(t, tr.Reconcile(shown(server...), after(60)))

	running := tr.Running(shown(server...), after(60))
	if running.Kind != record.KindRunning || len(running.Services) != 1 ||
		running.Services[0].Service != "shop/api" || running.Services[0].Version.Revision != "c1" ||
		running.Server != "acme-prod-1" || running.Environment != "prod" {
		t.Errorf("the running record is wrong: %+v", running)
	}
}

func TestADeploymentSeenAsItHappens(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1)), t0)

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
	expect(t, tr.Reconcile(shown(next), after(60)))
	if since := tr.Running(shown(next), after(60)).Services[0].Since; since == nil || !since.Equal(after(11)) {
		t.Errorf("running since %v, want %v", since, after(11))
	}
}

func TestACrashAndARestartAreNotADeployment(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1)), t0)

	expect(t, tr.Handle(withExit(event(view.ActionDie, "a1", 1, 10), 137), nil),
		"12:00:10 exited shop/api c1 exit=137")
	expect(t, tr.Handle(event(view.ActionStart, "a1", 1, 12), nil),
		"12:00:12 restarted shop/api c1")
}

func TestANewContainerOnTheSameImageIsNotADeployment(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1)), t0)

	tr.Handle(withExit(event(view.ActionDie, "a1", 1, 10), 0), nil)
	expect(t, tr.Handle(event(view.ActionStart, "a2", 1, 11), imageOf(api("a2", 1))),
		"12:00:11 recreated shop/api c1")
}

func TestTheSameTagOnAnotherImageIsADeployment(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1)), t0)

	rebuilt := api("a2", 1)
	rebuilt.ImageID = "sha256:rebuilt"
	expect(t, tr.Handle(event(view.ActionStart, "a2", 1, 11), imageOf(rebuilt)),
		"12:00:11 deployed shop/api c1 before=c1")
}

func TestAServiceSeenForTheFirstTimeIsADeploymentFromNothing(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1)), t0)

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
	tr.Reconcile(shown(api("a1", 1), db, job), t0)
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
	expect(t, tr.Reconcile(shown(deployed, db, job), after(3600)),
		"13:00:00 exited shop/job  exit=1 inferred",
		"13:00:00 deployed shop/api c2 before=c1 inferred",
		"13:00:00 unhealthy shop/api c2 inferred",
	)
	if _, kept := tr.State.Services["shop/api"].Containers["a1"]; kept {
		t.Error("a container that is gone is still remembered")
	}

	// The job is started again while Beacon is away once more.
	job.State, job.ExitCode = "running", nil
	expect(t, tr.Reconcile(shown(deployed, db, job), after(7200)),
		"14:00:00 restarted shop/job  inferred")
}

func TestAContainerThatCameAndWentUnseen(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1)), t0)

	// Its start was missed; the first thing heard of it is that it ended.
	expect(t, tr.Handle(withExit(event(view.ActionDie, "a2", 2, 20), 1), nil),
		"12:00:20 deployed shop/api c2 before=c1 inferred",
		"12:00:20 exited shop/api c2 exit=1",
	)
	// The list then shows it ended, which is already said.
	ended := api("a2", 2)
	ended.State, ended.ExitCode = "exited", code(1)
	expect(t, tr.Reconcile(shown(ended), after(60)))
}

func TestWhatIsNotAServiceIsNotFollowed(t *testing.T) {
	tr := newTracker()
	plain := view.Container{ID: "p1", Image: "alpine:3", ImageID: "sha256:a", State: "running"}
	oneOff := view.Container{ID: "o1", Image: "shop_api:1", ImageID: "sha256:1", State: "exited", ExitCode: code(1),
		Labels: labels("migrate", view.LabelComposeOneOff, "True")}
	neverStarted := api("n1", 3)
	neverStarted.State = "created"
	tr.Reconcile(shown(api("a1", 1)), t0)

	expect(t, tr.Reconcile(shown(api("a1", 1), plain, oneOff, neverStarted), after(60)))
	expect(t, tr.Handle(view.Event{TimeNano: after(61).UnixNano(), Action: view.ActionDie, ID: "p1", Image: "alpine:3"}, nil))
	if got := tr.Running(shown(api("a1", 1), plain, oneOff, neverStarted), after(62)); len(got.Services) != 1 {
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
	tr.Reconcile(shown(named(api("a1", 1), "api", serviceID)), t0)

	// The service is renamed, and deployed on a new version, while Beacon is
	// away. It is the same service: the version before it is known.
	got := tr.Reconcile(shown(named(api("a2", 2), "web-api", serviceID)), after(60))
	expect(t, got, "12:01:00 deployed shop/web-api c2 before=c1 inferred")
	if got[0].ServiceID != serviceID {
		t.Errorf("the record carries the id %q, want %q", got[0].ServiceID, serviceID)
	}

	// Renamed again, seen as it happens, on the same version.
	renamed := named(api("a3", 2), "public-api", serviceID)
	start := event(view.ActionStart, "a3", 2, 90)
	start.Labels, start.ServiceID = renamed.Labels, serviceID
	expect(t, tr.Handle(start, imageOf(renamed)), "12:01:30 recreated shop/public-api c2")

	running := tr.Running(shown(renamed), after(120))
	if running.Services[0].ServiceID != serviceID || running.Services[0].Service != "shop/public-api" {
		t.Errorf("the running record is wrong: %+v", running.Services[0])
	}
}

func TestAServiceWithoutAnIDIsANewOneWhenRenamed(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1)), t0)

	got := tr.Reconcile(shown(named(api("a2", 1), "web-api", "")), after(60))
	expect(t, got, "12:01:00 deployed shop/web-api c1 inferred")
	if got[0].Before != nil {
		t.Errorf("a service known only by a new name has a version before it: %+v", got[0].Before)
	}
}

func TestGivingAServiceAnIDDoesNotStartItsHistoryAgain(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1)), t0)

	// The id is added: Compose makes a new container on the same image.
	expect(t, tr.Reconcile(shown(named(api("a2", 1), "api", serviceID)), after(60)),
		"12:01:00 recreated shop/api c1 inferred")
	// From then on a rename is followed.
	expect(t, tr.Reconcile(shown(named(api("a3", 2), "web-api", serviceID)), after(120)),
		"12:02:00 deployed shop/web-api c2 before=c1 inferred")
	// And taking the id away again leaves it the same service, by its name.
	expect(t, tr.Reconcile(shown(named(api("a4", 2), "web-api", "")), after(180)),
		"12:03:00 recreated shop/web-api c2 inferred")
}

func TestAnotherIDIsAnotherService(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(named(api("a1", 1), "api", serviceID)), t0)

	other := "00000000-0000-4000-8000-000000000001"
	got := tr.Reconcile(shown(named(api("a2", 1), "api", other)), after(60))
	expect(t, got, "12:01:00 deployed shop/api c1 inferred")
	if got[0].Before != nil {
		t.Error("a service with another id was taken for the one that had the name before")
	}
}

// worker returns the worker service's container with the given id, running
// image shop_worker:<n>.
func worker(id string, n int) view.Container {
	return view.Container{
		ID: id, Name: "shop_worker", Image: fmt.Sprintf("shop_worker:%d", n), ImageID: fmt.Sprintf("sha256:w%d", n),
		State: "running", Created: int64(n),
		Labels: labels("worker", view.LabelRevision, fmt.Sprintf("w%d", n)),
	}
}

// leaving returns the container list as the filter gives it when beacon.yaml
// has it keep something back; mark stands for what that is.
func leaving(mark string, containers ...view.Container) view.Listing {
	return view.Listing{Containers: containers, LeavesOut: mark}
}

func TestARunningRecordSaysThatSomethingIsLeftOutAndNotWhat(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(leaving("0123456789abcdef", api("a1", 1)), t0)

	running := tr.Running(leaving("0123456789abcdef", api("a1", 1)), after(1))
	if !running.LeavesOut || len(running.Services) != 1 {
		t.Errorf("the running record is wrong: %+v", running)
	}
	line, err := json.Marshal(running)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `"leaves_out":true`) || strings.Contains(string(line), "0123456789abcdef") {
		t.Errorf("the record says more, or less, than that something is left out:\n%s", line)
	}

	// With nothing left out the record does not have the field at all.
	line, err = json.Marshal(tr.Running(shown(api("a1", 1)), after(2)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(line), "leaves_out") {
		t.Errorf("a record of a Beacon that leaves nothing out speaks of leaving out:\n%s", line)
	}
}

func TestWhatComesIntoViewWhenTheSettingChangesIsNotADeployment(t *testing.T) {
	tr := newTracker()
	// Beacon was told to report only the api.
	tr.Reconcile(leaving("only-api", api("a1", 1)), t0)

	// Then to report everything. The worker and a job that ended were there
	// all along: nothing is said of them, not even that the job ended.
	job := view.Container{ID: "j1", Image: "shop_job:1", ImageID: "sha256:j", State: "exited", ExitCode: code(1), Created: 1, Labels: labels("job")}
	healthy := worker("w1", 1)
	healthy.Health = view.HealthHealthy
	if !tr.ShownAnotherPart(shown(api("a1", 1), healthy, job)) {
		t.Error("the tracker does not notice that it is shown another part of the server")
	}
	expect(t, tr.Reconcile(shown(api("a1", 1), healthy, job), after(60)))
	if tr.State.LeavesOut != "" || tr.ShownAnotherPart(shown()) {
		t.Errorf("the tracker did not take in what it is shown now: %q", tr.State.LeavesOut)
	}

	// From then on they are followed like any other.
	expect(t, tr.Reconcile(shown(api("a1", 1), healthy, job), after(120)))
	unwell := worker("w2", 2)
	unwell.Health = view.HealthUnhealthy
	expect(t, tr.Reconcile(shown(api("a1", 1), unwell, job), after(180)),
		"12:03:00 deployed shop/worker w2 before=w1 inferred",
		"12:03:00 unhealthy shop/worker w2 inferred",
	)
}

func TestAServiceBackInViewIsNewsOnlyOnAnotherVersion(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(shown(api("a1", 1), worker("w1", 1)), t0)

	// Both are left out: they are gone from what Beacon is shown, and nothing
	// is said.
	expect(t, tr.Reconcile(leaving("neither"), after(60)))

	// Both are back. The api is as it was, in the same container, which is no
	// news; the worker was deployed meanwhile, which is.
	expect(t, tr.Reconcile(shown(api("a1", 1), worker("w2", 2)), after(120)),
		"12:02:00 deployed shop/worker w2 before=w1 inferred")
}

func TestWithTheSettingAsItWasWhatIsNewIsADeployment(t *testing.T) {
	tr := newTracker()
	tr.Reconcile(leaving("no-n8n", api("a1", 1)), t0)

	got := tr.Reconcile(leaving("no-n8n", api("a1", 1), worker("w1", 1)), after(60))
	expect(t, got, "12:01:00 deployed shop/worker w1 inferred")
	if got[0].Before != nil {
		t.Errorf("a first deployment has a version before it: %+v", got[0].Before)
	}
}

func TestEveryRecordSaysWhichFormatItIsIn(t *testing.T) {
	tr := newTracker()
	tr.ReportEvery = 5 * time.Minute
	records := tr.Reconcile(shown(api("a1", 1)), t0)
	records = append(records, tr.Running(shown(api("a1", 1)), t0))
	records = append(records, tr.Handle(event("start", "a2", 2, 30), imageOf(api("a2", 2)))...)
	records = append(records, tr.Handle(withExit(event("die", "a2", 2, 40), 1), imageOf())...)
	tr.State.LastSeen = after(40)
	gap, _ := tr.Gap(after(90))
	records = append(records, gap, tr.Lost(3, after(1), after(2), after(91)))
	if len(records) != 5 {
		t.Fatalf("got %d records, want one of five kinds: %s", len(records), said(records))
	}
	for _, r := range records {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if r.V != record.Format || !strings.HasPrefix(string(line), `{"v":1,"id":"`) {
			t.Errorf("a %s record does not begin with its format:\n%s", r.Kind, line)
		}
	}
}

func TestARunningRecordSaysHowOftenOneComes(t *testing.T) {
	tr := newTracker()
	tr.ReportEvery = 90 * time.Second
	tr.Reconcile(shown(api("a1", 1)), t0)
	line, err := json.Marshal(tr.Running(shown(api("a1", 1)), after(1)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `"report_every":90`) {
		t.Errorf("the running record does not say every how many seconds one comes:\n%s", line)
	}
	// It is the running record's to say, and no other's.
	for _, r := range tr.Handle(event("start", "a2", 2, 30), imageOf(api("a2", 2))) {
		if line, _ := json.Marshal(r); strings.Contains(string(line), "report_every") {
			t.Errorf("a %s record says it too:\n%s", r.Kind, line)
		}
	}
}

func TestARecordOfWhatWasDropped(t *testing.T) {
	tr := newTracker()
	lost := tr.Lost(12, after(10), after(70), after(600))
	line, err := json.Marshal(lost)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"v":1,"id":"1","kind":"lost","time":"` + after(600).Format(time.RFC3339) + `","server":"acme-prod-1","environment":"prod","beacon":"` + tr.Beacon + `",` +
		`"from":"` + after(10).Format(time.RFC3339) + `","to":"` + after(70).Format(time.RFC3339) + `","records":12}`
	if string(line) != want {
		t.Errorf("got  %s\nwant %s", line, want)
	}
}
