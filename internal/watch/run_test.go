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
			Client:    view.NewClient(dockertest.Socket(t, filter.New(dockertest.Socket(t, docker)))),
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
