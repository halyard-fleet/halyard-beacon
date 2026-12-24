// Package dockertest stands in for the Docker socket in tests.
package dockertest

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Socket serves h on a Unix socket for the length of the test and returns the
// socket's path.
func Socket(t testing.TB, h http.Handler) string {
	t.Helper()
	// Not t.TempDir: its path can be longer than a socket path may be.
	dir, err := os.MkdirTemp("", "hb")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: h}
	go server.Serve(listener)
	t.Cleanup(func() {
		server.Close()
		os.RemoveAll(dir)
	})
	return path
}

// Docker answers the way the Docker API does, for the calls that matter here.
// It remembers every request, so a test can say what did and did not reach it.
type Docker struct {
	// Containers is the body of the container list, as JSON.
	Containers string
	// Events are sent on the event stream, one JSON object each, after which
	// the stream stays open.
	Events []string

	mu       sync.Mutex
	requests []string
}

// Requests returns what was asked so far, as "METHOD /path?query".
func (d *Docker) Requests() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.requests...)
}

func (d *Docker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.requests = append(d.requests, r.Method+" "+r.URL.RequestURI())
	d.mu.Unlock()

	w.Header().Set("Server", "Docker/29.0.0 (linux)")
	w.Header().Set("Api-Version", "1.57")
	switch {
	case r.URL.Path == "/_ping":
		fmt.Fprint(w, "OK")
	case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, d.Containers)
	case r.Method == http.MethodGet && r.URL.Path == "/events":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		for _, e := range d.Events {
			fmt.Fprintln(w, e)
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	case strings.HasPrefix(r.URL.Path, "/containers/"):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"No such container"}`)
	default:
		http.NotFound(w, r)
	}
}
