package filter_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"halyard/beacon/internal/dockertest"
	"halyard/beacon/internal/filter"
	"halyard/beacon/internal/view"
)

// A container list the way Docker gives it, with the things that must not
// pass: a command line, a mount, a published port and labels off the list.
const dockerList = `[
  {
    "Id": "aaa111",
    "Names": ["/shop_api"],
    "Image": "shop_api:2026.03.01-1a2b3c4d5",
    "ImageID": "sha256:0001",
    "Command": "serve --password=COMMAND-SECRET",
    "Created": 1700000000,
    "State": "running",
    "Status": "Up 3 hours (healthy)",
    "Health": {"Status": "healthy", "FailingStreak": 0},
    "Ports": [{"PrivatePort": 8000, "PublicPort": 8000, "Type": "tcp"}],
    "Mounts": [{"Type": "bind", "Source": "/srv/MOUNT-SECRET", "Destination": "/data"}],
    "Env": ["TOKEN=ENV-SECRET"],
    "Labels": {
      "com.docker.compose.project": "shop",
      "com.docker.compose.service": "api",
      "com.docker.compose.oneoff": "False",
      "com.docker.compose.project.working_dir": "/srv/LABEL-SECRET",
      "org.opencontainers.image.revision": "1a2b3c4d5e6f",
      "org.opencontainers.image.source": "https://example.test/shop/api",
      "team.note": "LABEL-SECRET"
    }
  },
  {
    "Id": "bbb222",
    "Names": ["/shop_worker"],
    "Image": "shop_worker:latest",
    "ImageID": "sha256:0002",
    "Created": 1700000001,
    "State": "running",
    "Status": "Up 2 minutes (health: starting)",
    "Labels": {"com.docker.compose.project": "shop", "com.docker.compose.service": "worker"}
  },
  {
    "Id": "ccc333",
    "Names": ["/shop_migrate"],
    "Image": "shop_api:2026.03.01-1a2b3c4d5",
    "ImageID": "sha256:0001",
    "Created": 1700000002,
    "State": "exited",
    "Status": "Exited (137) 2 hours ago",
    "Health": {"Status": "none", "FailingStreak": 0},
    "Labels": {}
  }
]`

func start(t *testing.T, docker *dockertest.Docker) *http.Client {
	t.Helper()
	socket := dockertest.Socket(t, filter.New(dockertest.Socket(t, docker)))
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
}

func get(t *testing.T, client *http.Client, path string) (int, string) {
	t.Helper()
	resp, err := client.Get("http://filter" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestContainersCarryOnlyWhatBeaconMaySee(t *testing.T) {
	docker := &dockertest.Docker{Containers: dockerList}
	client := start(t, docker)

	status, body := get(t, client, "/containers")
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	if strings.Contains(body, "SECRET") {
		t.Errorf("something that must stay behind the filter passed it:\n%s", body)
	}
	for _, field := range []string{"Command", "Mounts", "Ports", "Env", "working_dir", "team.note", "8000"} {
		if strings.Contains(body, field) {
			t.Errorf("%q passed the filter:\n%s", field, body)
		}
	}
	if got, want := docker.Requests(), []string{"GET /containers/json?all=1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("asked Docker %q, want %q", got, want)
	}
}

func TestContainersAreReadCorrectly(t *testing.T) {
	client := view.NewClient(dockertest.Socket(t, filter.New(dockertest.Socket(t, &dockertest.Docker{Containers: dockerList}))))

	got, err := client.Containers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	code := 137
	want := []view.Container{
		{
			ID: "aaa111", Name: "shop_api", Image: "shop_api:2026.03.01-1a2b3c4d5", ImageID: "sha256:0001",
			State: "running", Health: view.HealthHealthy, Created: 1700000000,
			Labels: map[string]string{
				view.LabelComposeProject: "shop",
				view.LabelComposeService: "api",
				view.LabelComposeOneOff:  "False",
				view.LabelRevision:       "1a2b3c4d5e6f",
				view.LabelSource:         "https://example.test/shop/api",
			},
		},
		{
			// An older daemon: health only at the end of the status text.
			ID: "bbb222", Name: "shop_worker", Image: "shop_worker:latest", ImageID: "sha256:0002",
			State: "running", Health: view.HealthStarting, Created: 1700000001,
			Labels: map[string]string{view.LabelComposeProject: "shop", view.LabelComposeService: "worker"},
		},
		{
			ID: "ccc333", Name: "shop_migrate", Image: "shop_api:2026.03.01-1a2b3c4d5", ImageID: "sha256:0001",
			State: "exited", ExitCode: &code, Created: 1700000002,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestEverythingElseIsRefused(t *testing.T) {
	docker := &dockertest.Docker{Containers: dockerList}
	client := start(t, docker)

	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/containers/aaa111/json", http.StatusNotFound},
		{"GET", "/containers/json", http.StatusNotFound},
		{"GET", "/v1.44/containers/json", http.StatusNotFound},
		{"GET", "/containers/aaa111/logs", http.StatusNotFound},
		{"GET", "/containers/../containers/aaa111/json", http.StatusNotFound},
		{"GET", "/containers%2Faaa111%2Fjson", http.StatusNotFound},
		{"GET", "/containers/", http.StatusNotFound},
		{"GET", "/_ping", http.StatusNotFound},
		{"GET", "/version", http.StatusNotFound},
		{"GET", "/images/json", http.StatusNotFound},
		{"GET", "/", http.StatusNotFound},
		{"HEAD", "/containers", http.StatusMethodNotAllowed},
		{"POST", "/containers", http.StatusMethodNotAllowed},
		{"POST", "/containers/create", http.StatusMethodNotAllowed},
		{"POST", "/containers/aaa111/exec", http.StatusMethodNotAllowed},
		{"POST", "/containers/aaa111/stop", http.StatusMethodNotAllowed},
		{"DELETE", "/containers/aaa111", http.StatusMethodNotAllowed},
		{"PUT", "/events", http.StatusMethodNotAllowed},
	} {
		req, err := http.NewRequest(c.method, "http://filter"+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s %s: status %d, want %d", c.method, c.path, resp.StatusCode, c.want)
		}
		if got := resp.Header.Get("Server"); got != view.ServerName {
			t.Errorf("%s %s: Server header %q, want %q", c.method, c.path, got, view.ServerName)
		}
	}
	if got := docker.Requests(); len(got) != 0 {
		t.Errorf("refused requests reached Docker: %q", got)
	}
}

func TestEventsArePinnedAndCarryOnlyWhatBeaconMaySee(t *testing.T) {
	docker := &dockertest.Docker{Events: []string{
		`{"Type":"container","Action":"start","Actor":{"ID":"aaa111","Attributes":{"image":"shop_api:2","name":"shop_api","com.docker.compose.project":"shop","com.docker.compose.service":"api","com.docker.compose.project.working_dir":"/srv/LABEL-SECRET"}},"scope":"local","time":1700000100,"timeNano":1700000100000000001}`,
		`{"Type":"container","Action":"exec_start: /bin/sh -c login --password=EXEC-SECRET","Actor":{"ID":"aaa111","Attributes":{"execID":"e1","image":"shop_api:2","name":"shop_api"}},"time":1700000101,"timeNano":1700000101000000000}`,
		`{"Type":"network","Action":"connect","Actor":{"ID":"n1","Attributes":{"name":"NETWORK-SECRET"}},"time":1700000102,"timeNano":1700000102000000000}`,
		`{"Type":"container","Action":"health_status: unhealthy","Actor":{"ID":"aaa111","Attributes":{"image":"shop_api:2","name":"shop_api"}},"time":1700000103,"timeNano":1700000103000000000}`,
		`{"Type":"container","Action":"die","Actor":{"ID":"aaa111","Attributes":{"exitCode":"3","image":"shop_api:2","name":"shop_api"}},"time":1700000104,"timeNano":1700000104000000000}`,
	}}
	client := view.NewClient(dockertest.Socket(t, filter.New(dockertest.Socket(t, docker))))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := client.Events(ctx, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()

	code := 3
	want := []view.Event{
		{
			Time: 1700000100, TimeNano: 1700000100000000001, Action: view.ActionStart,
			ID: "aaa111", Name: "shop_api", Image: "shop_api:2",
			Labels: map[string]string{view.LabelComposeProject: "shop", view.LabelComposeService: "api"},
		},
		{
			Time: 1700000103, TimeNano: 1700000103000000000, Action: view.ActionHealth,
			ID: "aaa111", Name: "shop_api", Image: "shop_api:2", Health: view.HealthUnhealthy,
		},
		{
			Time: 1700000104, TimeNano: 1700000104000000000, Action: view.ActionDie,
			ID: "aaa111", Name: "shop_api", Image: "shop_api:2", ExitCode: &code,
		},
	}
	for i, w := range want {
		got, err := stream.Next()
		if err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
		if !reflect.DeepEqual(got, w) {
			t.Errorf("event %d:\ngot  %+v\nwant %+v", i, got, w)
		}
	}

	requests := docker.Requests()
	if len(requests) != 1 {
		t.Fatalf("asked Docker %q, want one request", requests)
	}
	asked, err := url.Parse(strings.TrimPrefix(requests[0], "GET "))
	if err != nil {
		t.Fatal(err)
	}
	wantQuery := url.Values{
		"filters": {`{"type":["container"],"event":["start","die","health_status"]}`},
		"since":   {"1700000000"},
	}
	if asked.Path != "/events" || !reflect.DeepEqual(asked.Query(), wantQuery) {
		t.Errorf("asked Docker %q\nwant /events with %v", requests[0], wantQuery)
	}
}

func TestNothingTheCallerSendsReachesDocker(t *testing.T) {
	docker := &dockertest.Docker{Containers: "[]"}
	client := start(t, docker)

	// The caller tries to widen both requests.
	if status, body := get(t, client, `/containers?filters={"label":["x"]}&size=1`); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	for _, since := range []string{"-1", "abc", "1%26until%3D2", "1700000000.5", "1234567890123"} {
		if status, _ := get(t, client, "/events?since="+since); status != http.StatusBadRequest {
			t.Errorf("since=%s: status %d, want %d", since, status, http.StatusBadRequest)
		}
	}
	if got, want := docker.Requests(), []string{"GET /containers/json?all=1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("asked Docker %q, want %q", got, want)
	}
}

func TestDockerOutOfReachIsABadGateway(t *testing.T) {
	socket := dockertest.Socket(t, filter.New("/nonexistent/docker.sock"))
	client := view.NewClient(socket)
	if _, err := client.Containers(context.Background()); err == nil || !strings.Contains(err.Error(), "502") {
		t.Errorf("got %v, want an error naming status 502", err)
	}
}

func TestOneLabelOfTheProjectsChoosingPassesAndOnlyAsAUUID(t *testing.T) {
	const id = "7C1E0D3A-5b1f-4e0a-9c57-2f6d1b8a4e11"
	docker := &dockertest.Docker{
		Containers: `[
		  {"Id":"1","Names":["/a"],"State":"running","Labels":{"app.id":"` + id + `","team.note":"LABEL-SECRET"}},
		  {"Id":"2","Names":["/b"],"State":"running","Labels":{"app.id":"password=LABEL-SECRET"}},
		  {"Id":"3","Names":["/c"],"State":"running","Labels":{"other.id":"` + id + `"}}
		]`,
		Events: []string{
			`{"Type":"container","Action":"start","Actor":{"ID":"1","Attributes":{"app.id":"` + id + `"}},"time":1,"timeNano":1}`,
			`{"Type":"container","Action":"start","Actor":{"ID":"2","Attributes":{"app.id":"password=LABEL-SECRET"}},"time":2,"timeNano":2}`,
		},
	}
	handler := filter.New(dockertest.Socket(t, docker))
	handler.IDLabel = "app.id"
	socket := dockertest.Socket(t, handler)
	client := view.NewClient(socket)

	got, err := client.Containers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []view.Container{
		{ID: "1", Name: "a", State: "running", ServiceID: strings.ToLower(id)},
		{ID: "2", Name: "b", State: "running", ServiceIDRefused: true},
		{ID: "3", Name: "c", State: "running"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := client.Events(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for i, wantID := range []string{strings.ToLower(id), ""} {
		e, err := stream.Next()
		if err != nil {
			t.Fatal(err)
		}
		if e.ServiceID != wantID || len(e.Labels) != 0 {
			t.Errorf("event %d: id %q and labels %v, want id %q and no labels", i, e.ServiceID, e.Labels, wantID)
		}
	}

	// A caller cannot name the label: only the filter's own setting counts.
	resp, err := (&http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}).Get("http://filter/containers?id_label=team.note&label=team.note")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "SECRET") {
		t.Errorf("a caller made another label pass:\n%s", body)
	}
}

func TestCredentialsInASourceAddressDoNotPass(t *testing.T) {
	const source = "org.opencontainers.image.source"
	container := func(id, value string) string {
		return `{"Id":"` + id + `","Names":["/c` + id + `"],"State":"running","Labels":{"` + source + `":"` + value + `"}}`
	}
	docker := &dockertest.Docker{
		Containers: "[" + strings.Join([]string{
			container("1", "https://gitlab.com/shop/api"),
			container("2", "https://oauth2:TOKEN-SECRET@gitlab.com/shop/api.git"),
			container("3", "https://TOKEN-SECRET@github.com/shop/api"),
			container("4", "ssh://git@gitlab.com/shop/api.git"),
			container("5", "git@gitlab.com:shop/api.git"),
			container("6", "https://user:TOKEN SECRET@gitlab.com/shop/api"),
		}, ",") + "]",
		Events: []string{
			`{"Type":"container","Action":"start","Actor":{"ID":"2","Attributes":{"` + source + `":"https://oauth2:TOKEN-SECRET@gitlab.com/shop/api.git"}},"time":1,"timeNano":1}`,
		},
	}
	socket := dockertest.Socket(t, filter.New(dockertest.Socket(t, docker)))
	client := view.NewClient(socket)

	got, err := client.Containers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		source string
		held   bool
	}{
		{"https://gitlab.com/shop/api", false},
		{"https://gitlab.com/shop/api.git", true},
		{"https://github.com/shop/api", true},
		{"ssh://gitlab.com/shop/api.git", false},
		{"git@gitlab.com:shop/api.git", false},
		{"", true},
	}
	for i, w := range want {
		if got[i].Labels[source] != w.source || got[i].SourceHeldCredentials != w.held {
			t.Errorf("container %d: source %q, held %v; want %q, %v",
				i+1, got[i].Labels[source], got[i].SourceHeldCredentials, w.source, w.held)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := client.Events(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	e, err := stream.Next()
	if err != nil {
		t.Fatal(err)
	}
	if e.Labels[source] != "https://gitlab.com/shop/api.git" {
		t.Errorf("the event's source is %q", e.Labels[source])
	}
}

// A server with two projects and a third whose name starts like one of them,
// a container `docker compose run` started, and one Compose did not start.
var leavingOut = &struct{ list, events string }{}

func init() {
	type c struct{ id, name, project, service, more string }
	var list, events []string
	for _, c := range []c{
		{"1", "shop-api-1", "shop", "api", ""},
		{"2", "shop-worker-1", "shop", "worker", ""},
		{"3", "n8n-n8n-1", "n8n", "n8n", ""},
		{"4", "n8n-import-run-1", "n8n", "import", `,"com.docker.compose.oneoff":"True"`},
		{"5", "quirky_darwin", "", "", ""},
		{"6", "shopfront-web-1", "shopfront", "web", ""},
	} {
		labels := `"team.note":"x"` + c.more
		if c.project != "" {
			labels += `,"com.docker.compose.project":"` + c.project + `","com.docker.compose.service":"` + c.service + `"`
		}
		list = append(list, `{"Id":"`+c.id+`","Names":["/`+c.name+`"],"Image":"`+c.name+`:1","ImageID":"sha256:`+c.id+`","State":"running","Status":"Up 1 hour","Labels":{`+labels+`}}`)
		for _, action := range []string{"start", "health_status: healthy", "die"} {
			events = append(events, `{"Type":"container","Action":"`+action+`","Actor":{"ID":"`+c.id+`","Attributes":{"name":"`+c.name+`","image":"`+c.name+`:1","exitCode":"0",`+labels+`}},"time":1,"timeNano":1}`)
		}
	}
	leavingOut.list, leavingOut.events = "["+strings.Join(list, ",")+"]", strings.Join(events, "\n")
}

func TestWhatIsLeftOutIsInNeitherAnswer(t *testing.T) {
	for _, c := range []struct {
		name                 string
		leaveOut, reportOnly []string
		shown                string // the ids that pass, in order
		absent               []string
	}{
		{"nothing is left out", nil, nil, "1 2 3 4 5 6", nil},
		{"a project", []string{"n8n"}, nil, "1 2 5 6", []string{"n8n"}},
		{"one service", []string{"shop/worker"}, nil, "1 3 4 5 6", []string{"worker"}},
		{"a project, and one service of another", []string{"shop", "n8n/import"}, nil, "3 5 6", []string{"shop-", "import"}},
		{"a name in another letter case leaves nothing out", []string{"Shop", "N8N/n8n"}, nil, "1 2 3 4 5 6", nil},
		{"the start of a name leaves nothing out", []string{"sho", "shop/work", "n8"}, nil, "1 2 3 4 5 6", nil},
		{"a service's name alone leaves nothing out", []string{"worker", "/worker"}, nil, "1 2 3 4 5 6", nil},
		{"only a project", nil, []string{"shop"}, "1 2", []string{"n8n", "quirky", "shopfront"}},
		{"only one service, and another project", nil, []string{"shop/api", "n8n"}, "1 3 4", []string{"worker", "quirky", "shopfront"}},
		{"only something that is not there", nil, []string{"elsewhere"}, "", []string{"shop", "n8n", "quirky"}},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			handler := filter.New(dockertest.Socket(t, &dockertest.Docker{Containers: leavingOut.list, Events: strings.Split(leavingOut.events, "\n")}))
			handler.LeaveOut, handler.ReportOnly = c.leaveOut, c.reportOnly
			socket := dockertest.Socket(t, handler)
			client := view.NewClient(socket)

			seen, err := client.Listing(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var listed []string
			for _, shown := range seen.Containers {
				listed = append(listed, shown.ID)
			}
			if got := strings.Join(listed, " "); got != c.shown {
				t.Errorf("the list shows %q, want %q", got, c.shown)
			}
			if want := view.Mark(c.leaveOut, c.reportOnly); seen.LeavesOut != want || (want == "") != (c.leaveOut == nil && c.reportOnly == nil) {
				t.Errorf("the list is marked %q, want %q", seen.LeavesOut, want)
			}

			// Every event that passes, until the stream has been quiet for a
			// while: three for each container that is shown.
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			stream, err := client.Events(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			var heard []string
			for {
				e, err := stream.Next()
				if err != nil {
					break
				}
				if e.Action == view.ActionStart {
					heard = append(heard, e.ID)
				}
			}
			if got := strings.Join(heard, " "); got != c.shown {
				t.Errorf("events are heard from %q, want %q", got, c.shown)
			}

			// And nothing of what is left out is anywhere in what the filter
			// wrote, whatever the caller asks for.
			web := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socket)
				},
			}}
			_, body := get(t, web, "/containers")
			for _, name := range c.absent {
				if strings.Contains(body, name) {
					t.Errorf("%q is in the list:\n%s", name, body)
				}
			}
			if _, asked := get(t, web, "/containers?leave_out=&report_only=n8n&report_only=shop&all=1"); asked != body {
				t.Errorf("a caller changed what the list shows:\n%s\nwithout asking it is:\n%s", asked, body)
			}
		})
	}
}

func TestANameThatMatchesNothingIsSaidOnceInTheFiltersOwnLog(t *testing.T) {
	for _, c := range []struct {
		name                 string
		leaveOut, reportOnly []string
		want                 string
	}{
		{"nothing to say", []string{"n8n", "shop/worker"}, nil, ""},
		{"a misspelt project", []string{"n8n", "n8m"}, nil,
			"halyard-beacon-filter: leave_out names \"n8m\", and nothing on this server is called that now; names are exact\n"},
		{"a misspelt service", nil, []string{"shop/Worker", "shop/api"},
			"halyard-beacon-filter: report_only names \"shop/Worker\", and nothing on this server is called that now; names are exact\n"},
		{"no setting", nil, nil, ""},
	} {
		var log strings.Builder
		handler := filter.New(dockertest.Socket(t, &dockertest.Docker{Containers: leavingOut.list}))
		handler.LeaveOut, handler.ReportOnly, handler.Log = c.leaveOut, c.reportOnly, &log
		client := view.NewClient(dockertest.Socket(t, handler))
		for i := 0; i < 3; i++ {
			if _, err := client.Containers(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if log.String() != c.want {
			t.Errorf("%s: the log says %q, want %q", c.name, log.String(), c.want)
		}
	}
}
