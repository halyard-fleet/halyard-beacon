package doctor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"halyard/beacon/internal/dockertest"
	"halyard/beacon/internal/doctor"
	"halyard/beacon/internal/filter"
	"halyard/beacon/internal/outbox"
)

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigurationAndRecords(t *testing.T) {
	dir := t.TempDir()
	config := write(t, filepath.Join(dir, "beacon.yaml"), "server: acme-prod-1\nenvironment: prod\n")
	data := filepath.Join(dir, "data")
	box, err := outbox.Open(filepath.Join(data, "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		box.Append(map[string]any{"time": time.Now()})
	}
	box.Close()
	seen := time.Now().UTC().Format(time.RFC3339)
	write(t, filepath.Join(data, "state.json"), `{"last_seen":"`+seen+`","services":{}}`)
	socket := dockertest.Socket(t, filter.New(dockertest.Socket(t, &dockertest.Docker{Containers: server})))

	out, problems := run(t, doctor.Options{ConfigPath: config, DataDir: data, FilterSocket: socket})
	if problems != 0 {
		t.Errorf("%d problem(s), want none", problems)
	}
	for _, want := range []string{
		"  ok    configuration loads\n        server=\"acme-prod-1\" environment=\"prod\", saying what runs every 5m0s\n",
		"  ok    records are kept in " + data + "\n        3 waiting (",
		"  ok    Beacon is running\n        it last looked at this server at " + seen + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks:\n%s", want)
		}
	}
}

func TestWhatIsMissingIsSaidWithWhatToDo(t *testing.T) {
	dir := t.TempDir()
	config := write(t, filepath.Join(dir, "beacon.yaml"), "server: acme-prod-1\nenviroment: prod\n")
	socket := dockertest.Socket(t, filter.New(dockertest.Socket(t, &dockertest.Docker{Containers: "[]"})))

	out, problems := run(t, doctor.Options{ConfigPath: config, DataDir: filepath.Join(dir, "nowhere"), FilterSocket: socket})
	if problems != 2 {
		t.Errorf("%d problem(s), want 2", problems)
	}
	for _, want := range []string{
		"  FAIL  configuration does not load\n        " + config + ": line 2: there is no setting called \"enviroment\"\n" +
			"        a beacon.yaml needs no more than this:\n        server: acme-prod-1\n        environment: prod\n",
		"  FAIL  records cannot be kept in " + filepath.Join(dir, "nowhere") + "\n",
		"\n2 problem(s) found.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks:\n%s", want)
		}
	}
}

func TestABeaconThatStopped(t *testing.T) {
	dir := t.TempDir()
	config := write(t, filepath.Join(dir, "beacon.yaml"), "server: a\nenvironment: b\nreport_every: 1m\n")
	write(t, filepath.Join(dir, "state.json"), `{"last_seen":"2026-03-01T12:00:00Z","services":{}}`)
	socket := dockertest.Socket(t, filter.New(dockertest.Socket(t, &dockertest.Docker{Containers: "[]"})))

	out, problems := run(t, doctor.Options{ConfigPath: config, DataDir: dir, FilterSocket: socket})
	if problems != 0 {
		t.Errorf("%d problem(s), want none: a Beacon that is not running is a warning", problems)
	}
	if !strings.Contains(out, "  warn  Beacon does not seem to be running\n        it last looked at this server at 2026-03-01T12:00:00Z\n") {
		t.Error("the report does not say that Beacon stopped")
	}
}

func TestServiceIDs(t *testing.T) {
	const one, two = "7c1e0d3a-5b1f-4e0a-9c57-2f6d1b8a4e11", "00000000-0000-4000-8000-000000000002"
	container := func(id, service, label string) string {
		return `{"Id":"` + id + `","Names":["/` + service + `"],"Image":"shop:1","ImageID":"sha256:1","State":"running","Status":"Up 1 hour",
		  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"` + service + `"` + label + `}}`
	}
	docker := &dockertest.Docker{Containers: "[" + strings.Join([]string{
		container("1", "api", `,"app.id":"`+strings.ToUpper(one)+`"`),
		container("2", "worker", `,"app.id":"`+two+`"`),
		container("3", "copy-of-worker", `,"app.id":"`+two+`"`),
		container("4", "web", `,"app.id":"the web service"`),
		container("5", "db", ``),
	}, ",") + "]"}
	handler := filter.New(dockertest.Socket(t, docker))
	handler.IDLabel = "app.id"
	dir := t.TempDir()
	config := write(t, filepath.Join(dir, "beacon.yaml"), "server: a\nenvironment: b\nservice_id_label: app.id\n")

	out, problems := run(t, doctor.Options{ConfigPath: config, FilterSocket: dockertest.Socket(t, handler)})
	if problems != 1 {
		t.Errorf("%d problem(s), want 1: the id two services share", problems)
	}
	for _, want := range []string{
		"  ok    shop/api: shop:1\n  ok            id " + one + "\n",
		"  warn          its app.id label is not a UUID, and is not read\n",
		"  FAIL  2 services carry the same id, " + two + "\n        shop/copy-of-worker, shop/worker\n",
		"  ok    2 service(s) are followed by their name\n",
		"              app.id: <a UUID of its own, for example from `uuidgen`>\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks:\n%s", want)
		}
	}
	if strings.Contains(out, "the web service") {
		t.Error("a label value that is not a UUID passed the filter")
	}
}

func TestWhatARevisionDoesNotSay(t *testing.T) {
	container := func(id, service, labels string) string {
		return `{"Id":"` + id + `","Names":["/` + service + `"],"Image":"shop:1","ImageID":"sha256:1","State":"running","Status":"Up 1 hour (healthy)",
		  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"` + service + `"` + labels + `}}`
	}
	const commit = "3f2a9c1d7b6e4a50819c2d3e4f5a6b7c8d9e0f12"
	docker := &dockertest.Docker{Containers: "[" + strings.Join([]string{
		container("1", "api", `,"org.opencontainers.image.revision":"`+commit+`","org.opencontainers.image.source":"https://example.com/shop/api"`),
		container("2", "web", `,"org.opencontainers.image.revision":"`+commit+`-dirty","org.opencontainers.image.source":"https://example.com/shop/api"`),
		container("3", "worker", `,"org.opencontainers.image.revision":"`+commit+`"`),
	}, ",") + "]"}
	out, problems := run(t, doctor.Options{FilterSocket: dockertest.Socket(t, filter.New(dockertest.Socket(t, docker)))})
	if problems != 0 {
		t.Errorf("%d problem(s), want none: these are warnings", problems)
	}
	for _, want := range []string{
		"  ok            revision " + commit + "\n                of https://example.com/shop/api\n",
		"  warn          revision " + commit + "-dirty\n                the image was built with changes that are in no commit",
		"  warn          revision " + commit + "\n                no source label",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks:\n%s\nin:\n%s", want, out)
		}
	}
}
