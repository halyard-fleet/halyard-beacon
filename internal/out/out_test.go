package out

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"halyard/beacon/internal/dockertest"
)

// echo is something to connect to: it answers each line with "echo: " and
// the line.
func echo(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				for lines := bufio.NewScanner(conn); lines.Scan(); {
					fmt.Fprintf(conn, "echo: %s\n", lines.Text())
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// dialer stands in for the network: it remembers where the way out wanted to
// connect, and connects to one place whatever that was.
type dialer struct {
	to  string
	err error

	mu    sync.Mutex
	asked []string
}

func (d *dialer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.asked = append(d.asked, address)
	d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
	return (&net.Dialer{}).DialContext(ctx, network, d.to)
}

func (d *dialer) wanted() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.asked...)
}

func within(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// says sends one line through a connection and returns the line that comes
// back.
func says(t *testing.T, conn net.Conn, line string) string {
	t.Helper()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintln(conn, line); err != nil {
		t.Fatal(err)
	}
	back, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(back)
}

func refusal(t *testing.T, err error) *Refusal {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("got %v, want a refusal", err)
	}
	return r
}

func TestAConnectionToTheOneAddressIsPassed(t *testing.T) {
	network := &dialer{to: echo(t)}
	way := New("cloud.test:443")
	way.Dial = network.dial
	socket := dockertest.Socket(t, way)

	// A name is the same name in any letter case.
	for _, address := range []string{"cloud.test:443", "Cloud.Test:443"} {
		conn, err := Dial(within(t), socket, address)
		if err != nil {
			t.Fatalf("%s: %v", address, err)
		}
		if got := says(t, conn, "hello"); got != "echo: hello" {
			t.Errorf("%s: got %q back", address, got)
		}
		conn.Close()
	}
	for _, wanted := range network.wanted() {
		if wanted != "cloud.test:443" {
			t.Errorf("the way out connected to %s", wanted)
		}
	}
}

func TestEveryOtherAddressIsRefusedBeforeAnythingLeaves(t *testing.T) {
	network := &dialer{to: echo(t)}
	way := New("cloud.test:443")
	way.Dial = network.dial
	socket := dockertest.Socket(t, way)

	for _, address := range []string{
		"other.test:443",
		"cloud.test:8443",
		"cloud.test",
		"cloud.test:443:443",
		"cloud.test.:443",
		"sub.cloud.test:443",
		"cloud.test:443@other.test:443",
		"127.0.0.1:443",
		"localhost:22",
		"halyard-beacon-check.invalid:443",
	} {
		_, err := Dial(within(t), socket, address)
		switch got := refusal(t, err); {
		case got.NotTheWayOut:
			// Not read as a request at all, and thrown out before the way
			// out saw it.
		case got.Reason != NotTheAddress:
			t.Errorf("%s: refused as %q, want %q", address, got.Reason, NotTheAddress)
		case got.Passes != Mark("cloud.test:443", ""):
			t.Errorf("%s: the refusal's mark is %q", address, got.Passes)
		}
	}
	if wanted := network.wanted(); len(wanted) != 0 {
		t.Errorf("the way out opened connections for addresses it refused: %v", wanted)
	}
}

// What it connects to is the address it was started with, never what the
// request says, however the request is written.
func TestWhereItConnectsIsNeverTakenFromTheRequest(t *testing.T) {
	network := &dialer{to: echo(t)}
	way := New("cloud.test:443")
	way.Dial = network.dial
	socket := dockertest.Socket(t, way)

	for _, request := range []string{
		"CONNECT cloud.test:443 HTTP/1.1\r\nHost: other.test:443\r\n\r\n",
		"CONNECT /somewhere HTTP/1.1\r\nHost: cloud.test:443\r\n\r\n",
		"CONNECT other.test:443 HTTP/1.1\r\nHost: cloud.test:443\r\n\r\n",
		"GET http://other.test/ HTTP/1.1\r\nHost: cloud.test:443\r\n\r\n",
		"POST / HTTP/1.1\r\nHost: cloud.test:443\r\nContent-Length: 0\r\n\r\n",
	} {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, request)
		// Until it has answered: by then it has connected, if it was going to.
		http.ReadResponse(bufio.NewReader(conn), nil)
		conn.Close()
	}
	for _, wanted := range network.wanted() {
		if wanted != "cloud.test:443" {
			t.Errorf("the way out connected to %s", wanted)
		}
	}
}

func TestOnlyAConnectionCanBeAskedFor(t *testing.T) {
	network := &dialer{to: echo(t)}
	way := New("cloud.test:443")
	way.Dial = network.dial
	socket := dockertest.Socket(t, way)

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		request, _ := http.NewRequest(method, "http://cloud.test:443/", nil)
		answer, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
		if answer.StatusCode != http.StatusMethodNotAllowed || answer.Header.Get(HeaderRefused) != NotConnect || answer.Header.Get("Server") != ServerName {
			t.Errorf("%s: answered %d, %q", method, answer.StatusCode, answer.Header.Get(HeaderRefused))
		}
	}
	if wanted := network.wanted(); len(wanted) != 0 {
		t.Errorf("the way out opened connections: %v", wanted)
	}
}

func TestStartedWithNoAddressItPassesNothing(t *testing.T) {
	network := &dialer{to: echo(t)}
	way := New("")
	way.Dial = network.dial
	socket := dockertest.Socket(t, way)

	for _, address := range []string{"cloud.test:443", ":443", ""} {
		_, err := Dial(within(t), socket, address)
		if got := refusal(t, err); got.Reason != NoAddress && !got.NotTheWayOut {
			t.Errorf("%q: refused as %+v", address, got)
		}
	}
	if wanted := network.wanted(); len(wanted) != 0 {
		t.Errorf("the way out opened connections: %v", wanted)
	}
}

func TestWhyNoConnectionOpened(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"the name is not found", &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "cloud.test", IsNotFound: true}}, NameNotFound},
		{"nothing answers", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, NoAnswer},
		{"nothing answers in time", context.DeadlineExceeded, NoAnswer},
	} {
		network := &dialer{err: c.err}
		way := New("cloud.test:443")
		way.Dial = network.dial
		_, err := Dial(within(t), dockertest.Socket(t, way), "cloud.test:443")
		if got := refusal(t, err); got.Reason != c.want {
			t.Errorf("%s: refused as %q, want %q", c.name, got.Reason, c.want)
		}
	}
}

// With its own way of connecting, and nothing standing in for the network.
func TestItConnectsByItself(t *testing.T) {
	at := echo(t)
	way := New(at)
	conn, err := Dial(within(t), dockertest.Socket(t, way), at)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := says(t, conn, "hello"); got != "echo: hello" {
		t.Errorf("got %q back", got)
	}

	// A name that is never anybody's: RFC 2606 keeps .invalid for that.
	way = New("halyard-beacon-test.invalid:443")
	_, err = Dial(within(t), dockertest.Socket(t, way), "halyard-beacon-test.invalid:443")
	if got := refusal(t, err); got.Reason != NameNotFound {
		t.Errorf("a name that does not exist: refused as %q, want %q", got.Reason, NameNotFound)
	}
}

func TestWithAnAddressToConnectToNoNameIsLookedUp(t *testing.T) {
	network := &dialer{to: echo(t)}
	way := New("cloud.test:443")
	way.ConnectTo = "203.0.113.7:8443"
	way.Dial = network.dial
	socket := dockertest.Socket(t, way)

	conn, err := Dial(within(t), socket, "cloud.test:443")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if wanted := network.wanted(); len(wanted) != 1 || wanted[0] != "203.0.113.7:8443" {
		t.Errorf("the way out connected to %v, want the address it was given to connect to", wanted)
	}
	// Still asked for by its name, and by nothing else.
	_, err = Dial(within(t), socket, "203.0.113.7:8443")
	if got := refusal(t, err); got.Reason != NotTheAddress {
		t.Errorf("asked by the address to connect to: refused as %q", got.Reason)
	}
}

// proxy stands in for an installer's proxy. It remembers what it was asked,
// and passes the connection to one place or answers with a status of its own.
type proxy struct {
	to     string
	answer string // a status line to refuse with; empty passes the connection

	mu       sync.Mutex
	requests []*http.Request
}

func (p *proxy) listen(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go p.serve(conn)
		}
	}()
	return listener.Addr().String()
}

func (p *proxy) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	request, err := http.ReadRequest(reader)
	if err != nil {
		return
	}
	p.mu.Lock()
	p.requests = append(p.requests, request)
	p.mu.Unlock()
	if p.answer != "" {
		fmt.Fprintf(conn, "HTTP/1.1 %s\r\nContent-Length: 0\r\n\r\n", p.answer)
		return
	}
	behind, err := net.Dial("tcp", p.to)
	if err != nil {
		return
	}
	defer behind.Close()
	io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
	go io.Copy(behind, reader)
	io.Copy(conn, behind)
}

func (p *proxy) asked() []*http.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*http.Request(nil), p.requests...)
}

func TestThroughAnInstallersProxy(t *testing.T) {
	behind := &proxy{to: echo(t)}
	way := New("cloud.test:443")
	way.Proxy = behind.listen(t)
	socket := dockertest.Socket(t, way)

	conn, err := Dial(within(t), socket, "cloud.test:443")
	if err != nil {
		t.Fatal(err)
	}
	if got := says(t, conn, "hello"); got != "echo: hello" {
		t.Errorf("got %q back", got)
	}
	conn.Close()

	// The proxy is asked for the one address too, and still nothing passes
	// for another.
	_, err = Dial(within(t), socket, "other.test:443")
	if got := refusal(t, err); got.Reason != NotTheAddress || got.Through != way.Proxy {
		t.Errorf("another address: refused as %+v", got)
	}
	asked := behind.asked()
	if len(asked) != 1 || asked[0].Method != http.MethodConnect || asked[0].Host != "cloud.test:443" {
		t.Fatalf("the proxy behind was asked %d time(s): %+v", len(asked), asked)
	}
	if got := asked[0].Header.Get("Proxy-Authorization"); got != "" {
		t.Errorf("a proxy that wants no password was sent %q", got)
	}
}

func TestTheProxysPasswordComesFromItsFile(t *testing.T) {
	behind := &proxy{to: echo(t)}
	file := filepath.Join(t.TempDir(), "proxy-password")
	way := New("cloud.test:443")
	way.Proxy, way.ProxyUser, way.ProxyPasswordFile = behind.listen(t), "beacon", file
	socket := dockertest.Socket(t, way)

	// No file yet.
	_, err := Dial(within(t), socket, "cloud.test:443")
	if got := refusal(t, err); got.Reason != ProxyPassword {
		t.Errorf("with no password file: refused as %q, want %q", got.Reason, ProxyPassword)
	}
	if len(behind.asked()) != 0 {
		t.Error("the proxy behind was asked before its password could be read")
	}

	// The file is read for each connection, so a new password needs no
	// restart.
	for _, password := range []string{"first-password", "second-password"} {
		if err := os.WriteFile(file, []byte(password+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		conn, err := Dial(within(t), socket, "cloud.test:443")
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
		asked := behind.asked()
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte("beacon:"+password))
		if got := asked[len(asked)-1].Header.Get("Proxy-Authorization"); got != want {
			t.Errorf("the proxy behind was sent %q, want the user name and %s", got, password)
		}
	}
}

func TestWhatTheProxyBehindSaysIsPassedOn(t *testing.T) {
	behind := &proxy{answer: "407 Proxy Authentication Required"}
	way := New("cloud.test:443")
	way.Proxy = behind.listen(t)
	_, err := Dial(within(t), dockertest.Socket(t, way), "cloud.test:443")
	if got := refusal(t, err); got.Reason != ProxyRefused || got.ProxySaid != "407 Proxy Authentication Required" {
		t.Errorf("refused as %+v", got)
	}

	// A proxy that is not there.
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone.Close()
	way = New("cloud.test:443")
	way.Proxy = gone.Addr().String()
	_, err = Dial(within(t), dockertest.Socket(t, way), "cloud.test:443")
	if got := refusal(t, err); got.Reason != ProxyNoAnswer {
		t.Errorf("with no proxy there: refused as %q, want %q", got.Reason, ProxyNoAnswer)
	}

	// Something that answers and is not a proxy. Its words are shown as
	// plain text of a limited length, whatever they were.
	behind = &proxy{answer: "200\x1b[31m " + strings.Repeat("é", 200)}
	way = New("cloud.test:443")
	way.Proxy = behind.listen(t)
	_, err = Dial(within(t), dockertest.Socket(t, way), "cloud.test:443")
	got := refusal(t, err)
	if got.Reason != ProxyRefused || len(got.ProxySaid) > 80 || strings.ContainsAny(got.ProxySaid, "\x1bé") {
		t.Errorf("refused as %+v", got)
	}
}

func TestNoMoreConnectionsAtOneTimeThanItsLimit(t *testing.T) {
	network := &dialer{to: echo(t)}
	way := New("cloud.test:443")
	way.Dial = network.dial
	socket := dockertest.Socket(t, way)

	var open []net.Conn
	for i := 0; i < AtOneTime; i++ {
		conn, err := Dial(within(t), socket, "cloud.test:443")
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		open = append(open, conn)
	}
	_, err := Dial(within(t), socket, "cloud.test:443")
	if got := refusal(t, err); got.Reason != Busy {
		t.Errorf("one more than the limit: refused as %q, want %q", got.Reason, Busy)
	}

	// When one ends there is room again.
	open[0].Close()
	var conn net.Conn
	for attempt := 0; attempt < 200 && conn == nil; attempt++ {
		if conn, err = Dial(within(t), socket, "cloud.test:443"); err != nil {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if conn == nil {
		t.Fatalf("after one ended: %v", err)
	}
	if got := says(t, conn, "hello"); got != "echo: hello" {
		t.Errorf("got %q back", got)
	}
	conn.Close()
	for _, conn := range open[1:] {
		conn.Close()
	}
}

func TestWhatAnswersHasToBeTheWayOut(t *testing.T) {
	_, err := Dial(within(t), filepath.Join(t.TempDir(), "nothing.sock"), "cloud.test:443")
	if got := refusal(t, err); !got.NotThere {
		t.Errorf("with no socket: %+v", got)
	}

	// Something else on the socket, which says yes to everything.
	other := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	_, err = Dial(within(t), dockertest.Socket(t, other), "cloud.test:443")
	if got := refusal(t, err); !got.NotTheWayOut {
		t.Errorf("with something else on the socket: %+v", got)
	}
}

func TestLostItsNetwork(t *testing.T) {
	loopback := net.Interface{Name: "lo", Flags: net.FlagUp | net.FlagLoopback}
	wired := net.Interface{Name: "eth0", Flags: net.FlagUp}
	down := net.Interface{Name: "eth1"}
	yes, no := func() bool { return true }, func() bool { return false }

	for _, c := range []struct {
		name       string
		interfaces []net.Interface
		proxy      func() bool
		want       bool
	}{
		{"a network of its own", []net.Interface{loopback, wired}, nil, false},
		{"a network of its own, and a proxy that is down", []net.Interface{loopback, wired}, no, false},
		{"loopback only", []net.Interface{loopback}, nil, true},
		{"loopback, and an interface that is down", []net.Interface{loopback, down}, nil, true},
		{"loopback only, and a proxy that answers there", []net.Interface{loopback}, yes, false},
		{"loopback only, and a proxy that does not", []net.Interface{loopback}, no, true},
		{"nothing at all", nil, nil, true},
	} {
		if got := LostItsNetwork(c.interfaces, c.proxy); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMark(t *testing.T) {
	if Mark("", "") != "" || Mark("", "203.0.113.7:443") != "" {
		t.Error("a way out that passes nothing has a mark")
	}
	a := Mark("cloud.test:443", "")
	if len(a) != 16 || a != Mark("cloud.test:443", "") {
		t.Errorf("got %q", a)
	}
	for _, other := range []string{Mark("cloud.test:8443", ""), Mark("other.test:443", ""), Mark("cloud.test:443", "203.0.113.7:443")} {
		if other == a {
			t.Error("two addresses have one mark")
		}
	}
}
