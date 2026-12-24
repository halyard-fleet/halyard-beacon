package doctor_test

import (
	"context"
	"strings"
	"testing"

	"halyard/beacon/internal/dockertest"
	"halyard/beacon/internal/doctor"
	"halyard/beacon/internal/filter"
)

const server = `[
  {"Id":"1","Names":["/shop_api"],"Image":"shop_api:2026.03.01-1a2b3c4d5","ImageID":"sha256:1","State":"running","Status":"Up 3 hours (healthy)",
   "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"api",
             "org.opencontainers.image.revision":"1a2b3c4d5e6f","org.opencontainers.image.source":"https://example.test/shop"}},
  {"Id":"2","Names":["/shop_worker"],"Image":"registry.example.test:5000/shop_worker:2026.03.01-1a2b3c4d5","ImageID":"sha256:2","State":"running","Status":"Up 3 hours",
   "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"worker"}},
  {"Id":"3","Names":["/shop_db"],"Image":"postgres:18-alpine","ImageID":"sha256:3","State":"running","Status":"Up 3 hours (healthy)",
   "Labels":{"com.docker.compose.project":"shop_db","com.docker.compose.service":"postgres"}},
  {"Id":"4","Names":["/shop_import"],"Image":"shop_tools:20260301","ImageID":"sha256:4","State":"exited","Status":"Exited (0) 3 hours ago",
   "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"import"}},
  {"Id":"5","Names":["/shop_cron"],"Image":"shop_tools:20260301","ImageID":"sha256:4","State":"exited","Status":"Exited (2) 3 hours ago",
   "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"cron"}},
  {"Id":"6","Names":["/quirky_darwin"],"Image":"alpine:3","ImageID":"sha256:6","State":"running","Status":"Up 1 minute","Labels":{}},
  {"Id":"7","Names":["/shop-migrate-run-1"],"Image":"shop_api:2026.03.01-1a2b3c4d5","ImageID":"sha256:1","State":"exited","Status":"Exited (0) 1 minute ago",
   "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"migrate","com.docker.compose.oneoff":"True"}}
]`

func run(t *testing.T, o doctor.Options) (string, int) {
	t.Helper()
	var out strings.Builder
	problems := doctor.Run(context.Background(), &out, o)
	t.Log("\n" + out.String())
	return out.String(), problems
}

func TestAServerSetUpWell(t *testing.T) {
	docker := &dockertest.Docker{Containers: server}
	socket := dockertest.Socket(t, filter.New(dockertest.Socket(t, docker)))

	out, problems := run(t, doctor.Options{FilterSocket: socket})
	if problems != 0 {
		t.Errorf("%d problem(s), want none", problems)
	}
	for _, want := range []string{
		"  ok    Beacon has no Docker socket of its own\n",
		"  ok    the filter answers at " + socket + "\n        7 container(s) on this server\n",
		"  ok    the filter refuses the rest: inspecting a container, anything that writes\n",
		"  ok    the event stream opens\n",
		"  ok    shop/api: shop_api:2026.03.01-1a2b3c4d5\n" +
			"  ok            revision 1a2b3c4d5e6f\n" +
			"                of https://example.test/shop\n" +
			"  ok            health check: healthy\n",
		"  ok    shop/worker: registry.example.test:5000/shop_worker:2026.03.01-1a2b3c4d5\n" +
			"  warn          no revision label\n" +
			"                the tag looks like it carries a commit (1a2b3c4d5); Beacon reads the label\n" +
			"                add the standard label where the image is built, for example\n",
		"  warn          no health check\n",
		"  ok    shop/import: shop_tools:20260301\n        ran and ended with exit code 0\n",
		"  warn  shop/cron: shop_tools:20260301\n        not running: ended with exit code 2\n",
		"  warn  3 service(s) run an image that names no commit\n        shop/cron, shop/import, shop_db/postgres\n",
		"  ok    2 container(s) are not followed\n",
		"        quirky_darwin, shop-migrate-run-1\n",
		"\nNo problems found.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks:\n%s", want)
		}
	}
	// A date in a tag is not a commit.
	if strings.Contains(out, "(20260301)") {
		t.Error("a date in a tag was taken for a commit")
	}
	for _, asked := range docker.Requests() {
		if strings.Contains(asked, "halyard-beacon-doctor-probe") {
			t.Errorf("the doctor's probe reached Docker: %s", asked)
		}
	}
}

func TestTheDockerSocketInTheFiltersPlace(t *testing.T) {
	docker := &dockertest.Docker{Containers: server}
	socket := dockertest.Socket(t, docker)

	out, problems := run(t, doctor.Options{FilterSocket: socket})
	if problems != 1 {
		t.Errorf("%d problem(s), want 1", problems)
	}
	if !strings.Contains(out, "  FAIL  what answers at "+socket+" is not the filter\n") {
		t.Error("the report does not say that Docker itself answered")
	}
	if got := docker.Requests(); len(got) != 1 || got[0] != "GET /_ping" {
		t.Errorf("asked Docker %q, want only a ping", got)
	}
	if strings.Contains(out, "shop/api") {
		t.Error("the doctor went on to read containers from the Docker socket")
	}
}

func TestNoFilter(t *testing.T) {
	out, problems := run(t, doctor.Options{FilterSocket: "/nonexistent/filter.sock"})
	if problems != 1 || !strings.Contains(out, "  FAIL  nothing answers at /nonexistent/filter.sock\n") {
		t.Errorf("%d problem(s); the report does not say that nothing answers", problems)
	}
}

func TestADockerSocketWithinReach(t *testing.T) {
	docker := dockertest.Socket(t, &dockertest.Docker{Containers: "[]"})
	socket := dockertest.Socket(t, filter.New(docker))

	out, problems := run(t, doctor.Options{FilterSocket: socket, DockerSockets: []string{"/nonexistent/docker.sock", docker}})
	if problems != 1 || !strings.Contains(out, "  FAIL  Beacon can reach a Docker socket: "+docker+"\n") {
		t.Errorf("%d problem(s); the report does not name the socket within reach", problems)
	}
	if !strings.Contains(out, "  warn  no Compose service is on this server\n") {
		t.Error("the report does not say that there is nothing to follow")
	}
}
