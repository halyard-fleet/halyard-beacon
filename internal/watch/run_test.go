package watch

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/dockertest"
	"halyard/beacon/internal/filter"
	"halyard/beacon/internal/outbox"
	"halyard/beacon/internal/record"
	"halyard/beacon/internal/view"
)

// runUntil runs Beacon against a stand-in for Docker until the outbox holds
// at least want records, and returns everything in the outbox.
func runUntil(t *testing.T, docker *dockertest.Docker, dir string, want int) []record.Record {
	t.Helper()
	return runThrough(t, filter.New(dockertest.Socket(t, docker)), dir, want)
}

// runThrough is runUntil with the filter Beacon looks through given, so that
// a test can say what the filter keeps back.
func runThrough(t *testing.T, through *filter.Filter, dir string, want int) []record.Record {
	t.Helper()
	box, err := outbox.Open(filepath.Join(dir, "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			Config:    config.Config{Server: "acme-prod-1", Environment: "prod", ReportEvery: time.Hour},
			Client:    view.NewClient(dockertest.Socket(t, through)),
			Outbox:    box,
			StatePath: filepath.Join(dir, "state.json"),
			Log:       io.Discard,
		})
	}()

	for ctx.Err() == nil {
		if stats, _ := outbox.Inspect(filepath.Join(dir, "outbox")); stats.Records >= want {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	file, err := os.Open(filepath.Join(dir, "outbox", "000000000001.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var records []record.Record
	for lines := bufio.NewScanner(file); lines.Scan(); {
		var r record.Record
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
	}
	return records
}

func kinds(records []record.Record) string {
	var all []string
	for _, r := range records {
		all = append(all, r.Kind)
	}
	return strings.Join(all, " ")
}

func TestRunFollowsTheServerAndComesBack(t *testing.T) {
	dir := t.TempDir()
	// The events are dated far ahead, so that they are after Beacon's first
	// look whenever the test runs.
	docker := &dockertest.Docker{
		Containers: `[{"Id":"a1","Names":["/shop_api"],"Image":"shop_api:1","ImageID":"sha256:1","State":"running","Status":"Up 1 hour","Created":1,
		  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"api","org.opencontainers.image.revision":"c1"}}]`,
		Events: []string{
			`{"Type":"container","Action":"die","Actor":{"ID":"a1","Attributes":{"exitCode":"0","image":"shop_api:1","com.docker.compose.project":"shop","com.docker.compose.service":"api","org.opencontainers.image.revision":"c1"}},"time":4102444800,"timeNano":4102444800000000000}`,
			`{"Type":"container","Action":"start","Actor":{"ID":"a2","Attributes":{"image":"shop_api:2","com.docker.compose.project":"shop","com.docker.compose.service":"api","org.opencontainers.image.revision":"c2"}},"time":4102444801,"timeNano":4102444801000000000}`,
		},
	}

	records := runUntil(t, docker, dir, 3)
	if got, want := kinds(records), "running exited deployed"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	deployed := records[2]
	if deployed.Service != "shop/api" || deployed.Version.Revision != "c2" || deployed.Before.Revision != "c1" ||
		deployed.Server != "acme-prod-1" || deployed.Environment != "prod" || deployed.ID == "" || deployed.Inferred {
		t.Errorf("the deployment is wrong: %+v", deployed)
	}

	// Beacon is started again. It says it was away, then what it finds.
	docker.Events = nil
	records = runUntil(t, docker, dir, 6)
	if got := kinds(records[3:]); !strings.HasPrefix(got, "gap ") || !strings.HasSuffix(got, " running") {
		t.Errorf("after coming back got %q, want a gap first and what is running last", got)
	}
	if gap := records[3]; gap.From == nil || !gap.Time.After(*gap.From) {
		t.Errorf("the gap is wrong: %+v", gap)
	}
}

func TestRunWaitsForTheFilter(t *testing.T) {
	dir := t.TempDir()
	box, err := outbox.Open(filepath.Join(dir, "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	var log strings.Builder

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err = Run(ctx, Options{
		Config:    config.Config{Server: "a", Environment: "b", ReportEvery: time.Hour},
		Client:    view.NewClient(filepath.Join(dir, "no-filter.sock")),
		Outbox:    box,
		StatePath: filepath.Join(dir, "state.json"),
		Log:       &log,
	})
	if err != nil {
		t.Errorf("Run gave up: %v", err)
	}
	if got := strings.Count(log.String(), "the filter does not answer"); got != 1 {
		t.Errorf("said %d times that the filter does not answer, want once:\n%s", got, log.String())
	}
}

// A server with the shop's api and, beside it, an n8n that is stopped and
// started while Beacon watches.
func shopAndN8N() *dockertest.Docker {
	return &dockertest.Docker{
		Containers: `[
		  {"Id":"a1","Names":["/shop_api"],"Image":"shop_api:1","ImageID":"sha256:1","State":"running","Status":"Up 1 hour","Created":1,
		   "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"api","org.opencontainers.image.revision":"c1"}},
		  {"Id":"n1","Names":["/n8n"],"Image":"n8nio/n8n:1","ImageID":"sha256:n1","State":"running","Status":"Up 1 hour (healthy)","Created":1,
		   "Labels":{"com.docker.compose.project":"n8n","com.docker.compose.service":"n8n"}}
		]`,
		Events: []string{
			`{"Type":"container","Action":"die","Actor":{"ID":"n1","Attributes":{"exitCode":"0","image":"n8nio/n8n:1","name":"n8n","com.docker.compose.project":"n8n","com.docker.compose.service":"n8n"}},"time":4102444800,"timeNano":4102444800000000000}`,
			`{"Type":"container","Action":"start","Actor":{"ID":"n2","Attributes":{"image":"n8nio/n8n:2","name":"n8n","com.docker.compose.project":"n8n","com.docker.compose.service":"n8n"}},"time":4102444801,"timeNano":4102444801000000000}`,
			`{"Type":"container","Action":"die","Actor":{"ID":"a1","Attributes":{"exitCode":"0","image":"shop_api:1","name":"shop_api","com.docker.compose.project":"shop","com.docker.compose.service":"api","org.opencontainers.image.revision":"c1"}},"time":4102444802,"timeNano":4102444802000000000}`,
		},
	}
}

func TestWhatIsLeftOutIsInNoRecord(t *testing.T) {
	dir := t.TempDir()
	through := filter.New(dockertest.Socket(t, shopAndN8N()))
	through.LeaveOut = []string{"n8n"}

	// The api ending is the last thing that happens, so everything said of
	// the n8n would be in the outbox by then.
	records := runThrough(t, through, dir, 2)
	if got, want := kinds(records), "running exited"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if running := records[0]; !running.LeavesOut || len(running.Services) != 1 || running.Services[0].Service != "shop/api" {
		t.Errorf("the running record is wrong: %+v", running)
	}
	for _, kept := range []string{filepath.Join("outbox", "000000000001.ndjson"), "state.json"} {
		data, err := os.ReadFile(filepath.Join(dir, kept))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "n8n") {
			t.Errorf("what is left out is in %s:\n%s", kept, data)
		}
	}
}

func TestChangingWhatIsLeftOutIsNotADeployment(t *testing.T) {
	dir := t.TempDir()
	docker := shopAndN8N()
	docker.Events = nil
	through := filter.New(dockertest.Socket(t, docker))
	through.ReportOnly = []string{"shop"}
	if got, want := kinds(runThrough(t, through, dir, 1)), "running"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// beacon.yaml is changed to report everything, and Beacon and the filter
	// are started again. The n8n comes into view. It was running all along.
	records := runThrough(t, filter.New(dockertest.Socket(t, docker)), dir, 3)
	if got, want := kinds(records), "running gap running"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if first, last := records[0], records[2]; !first.LeavesOut || last.LeavesOut || len(first.Services) != 1 || len(last.Services) != 2 {
		t.Errorf("the running records are wrong:\n%+v\n%+v", first, last)
	}

	// With the setting as it then is, a new project is a deployment as ever.
	docker.Containers = strings.TrimSuffix(strings.TrimSpace(docker.Containers), "]") +
		`,{"Id":"w1","Names":["/wiki"],"Image":"wiki:1","ImageID":"sha256:w1","State":"running","Status":"Up 1 minute","Created":2,
		   "Labels":{"com.docker.compose.project":"wiki","com.docker.compose.service":"web"}}]`
	records = runThrough(t, filter.New(dockertest.Socket(t, docker)), dir, 6)
	if got, want := kinds(records[3:]), "gap deployed running"; got != want {
		t.Fatalf("after a new project came got %q, want %q", got, want)
	}
	if deployed := records[4]; deployed.Service != "wiki/web" || !deployed.Inferred || deployed.Before != nil {
		t.Errorf("the deployment is wrong: %+v", deployed)
	}
}

// With room for very little, Beacon drops its oldest records, and says so in
// a record that is sent like the rest.
func TestWhatBeaconHadToDropIsSaidInARecord(t *testing.T) {
	dir := t.TempDir()
	box, err := outbox.OpenSized(filepath.Join(dir, "outbox"), 700, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	// What fills the outbox before Beacon runs: records from earlier.
	for i := 0; i < 12; i++ {
		box.Append(record.Record{V: record.Format, ID: record.NewID(), Kind: record.KindRunning, Time: time.Date(2026, 3, 1, 12, i, 0, 0, time.UTC), Server: "acme-prod-1", Environment: "prod"})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	docker := shopAndN8N()
	go func() {
		done <- Run(ctx, Options{
			Config:    config.Config{Server: "acme-prod-1", Environment: "prod", ReportEvery: time.Hour},
			Client:    view.NewClient(dockertest.Socket(t, filter.New(dockertest.Socket(t, docker)))),
			Outbox:    box,
			StatePath: filepath.Join(dir, "state.json"),
			Beacon:    "73e14b28-8e54-42ec-90a0-1afb0bacb452",
			Log:       io.Discard,
		})
	}()

	var lost *record.Record
	for ctx.Err() == nil && lost == nil {
		time.Sleep(10 * time.Millisecond)
		names, _ := filepath.Glob(filepath.Join(dir, "outbox", "*.ndjson"))
		for _, name := range names {
			data, _ := os.ReadFile(name)
			for _, text := range strings.Split(string(data), "\n") {
				var r record.Record
				if json.Unmarshal([]byte(text), &r) == nil && r.Kind == record.KindLost {
					lost = &r
				}
			}
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if lost == nil {
		t.Fatal("no record says that records were dropped")
	}
	if lost.Records == 0 || lost.From == nil || lost.To == nil || lost.To.Before(*lost.From) ||
		lost.Server != "acme-prod-1" || lost.Beacon != "73e14b28-8e54-42ec-90a0-1afb0bacb452" || lost.V != record.Format || lost.ID == "" {
		t.Errorf("the record is wrong: %+v", *lost)
	}
	if !lost.From.Equal(time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("dropped from %s, want from the oldest record there was", lost.From)
	}
}
