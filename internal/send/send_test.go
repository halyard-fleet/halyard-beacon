package send

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"halyard/beacon/internal/cloudtest"
	"halyard/beacon/internal/config"
	"halyard/beacon/internal/dockertest"
	"halyard/beacon/internal/out"
	"halyard/beacon/internal/outbox"
)

// The secret of every token in these tests holds this, so that a test can
// look for it where it must never be.
const marker = "SECRET-MARKER"

const goodToken = "beacon-1." + marker + "-good"

// world is a Beacon's surroundings: a stand-in for Cloud behind TLS, a way
// out that passes connections to it, and the files an install gives Beacon.
type world struct {
	cloud     config.Cloud
	socket    string
	way       *out.WayOut
	receiver  *cloudtest.Receiver
	authority *cloudtest.Authority
	dir       string
}

// newWorld starts a stand-in for Cloud that answers with handler, or as
// Cloud's receiver does when handler is nil.
func newWorld(t *testing.T, handler http.Handler) *world {
	t.Helper()
	authority, err := cloudtest.NewAuthority()
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := authority.Certificate(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "cloud.test")
	if err != nil {
		t.Fatal(err)
	}
	w := &world{receiver: &cloudtest.Receiver{Token: goodToken}, authority: authority, dir: t.TempDir()}
	if handler == nil {
		handler = w.receiver
	}
	w.serve(t, handler, certificate)

	w.cloud = config.Cloud{
		Address:   "https://cloud.test",
		Host:      "cloud.test",
		HostPort:  "cloud.test:443",
		TokenFile: filepath.Join(w.dir, "token"),
		CAFile:    filepath.Join(w.dir, "ca.pem"),
	}
	w.token(t, goodToken)
	if err := os.WriteFile(w.cloud.CAFile, authority.PEM, 0o644); err != nil {
		t.Fatal(err)
	}
	return w
}

// serve puts handler behind TLS with the given certificate, and a way out in
// front that passes connections for cloud.test:443 there.
func (w *world) serve(t *testing.T, handler http.Handler, certificate tls.Certificate) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	server.StartTLS()
	t.Cleanup(server.Close)
	w.way = out.New("cloud.test:443")
	// The name is not one anybody can look up.
	w.way.ConnectTo = server.Listener.Addr().String()
	w.socket = dockertest.Socket(t, w.way)
}

// token replaces the token's file the way a careful install does: a new file
// moved into the old one's place.
func (w *world) token(t *testing.T, text string) {
	t.Helper()
	next := w.cloud.TokenFile + ".next"
	if next == ".next" {
		next = filepath.Join(w.dir, "token.next")
	}
	if err := os.WriteFile(next, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, filepath.Join(w.dir, "token")); err != nil {
		t.Fatal(err)
	}
}

func (w *world) send(t *testing.T, lines ...string) Outcome {
	t.Helper()
	var body bytes.Buffer
	for _, line := range lines {
		body.WriteString(line + "\n")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	outcome := Send(ctx, w.cloud, w.socket, body.Bytes(), len(lines))
	noSecret(t, fmt.Sprintf("%v %+v %#v", outcome, outcome, outcome))
	if outcome.Problem != nil {
		noSecret(t, outcome.Problem.String())
	}
	if outcome.Kept == (outcome.Problem != nil) {
		t.Fatalf("kept is %v and the problem is %v: one of the two, always", outcome.Kept, outcome.Problem)
	}
	return outcome
}

// noSecret fails the test when the token's secret is in text.
func noSecret(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, marker) {
		t.Errorf("the token's secret is in: %s", text)
	}
}

// answering is a Cloud that gives one fixed answer.
func answering(status int, body string, headers ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})
}

func TestRecordsAreKept(t *testing.T) {
	w := newWorld(t, nil)
	got := w.send(t, `{"id":"a","kind":"running"}`, `{"id":"b","kind":"deployed"}`, `not a record at all`)
	if !got.Kept || got.Identity != "beacon-1" {
		t.Fatalf("got %+v", got)
	}
	lines := w.receiver.Lines()
	if len(lines) != 3 || lines[0] != `{"id":"a","kind":"running"}` || lines[2] != `not a record at all` {
		t.Errorf("Cloud has %q", lines)
	}
}

func TestARequestWithNoLinesIsACheck(t *testing.T) {
	w := newWorld(t, nil)
	if got := w.send(t); !got.Kept || got.Identity != "beacon-1" {
		t.Fatalf("got %+v", got)
	}
	if lines := w.receiver.Lines(); len(lines) != 0 || w.receiver.Requests() != 1 {
		t.Errorf("a check wrote %q in %d request(s)", lines, w.receiver.Requests())
	}
}

func TestTheRequestIsTheOneTheConventionNames(t *testing.T) {
	var got *http.Request
	var body []byte
	w := newWorld(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		body = make([]byte, r.ContentLength)
		r.Body.Read(body)
		fmt.Fprint(rw, `{"sender":"beacon-1","kept":2}`)
	}))
	if outcome := w.send(t, `{"id":"a"}`, `{"id":"b"}`); !outcome.Kept {
		t.Fatalf("got %+v", outcome)
	}
	if got.Method != http.MethodPost || got.URL.RequestURI() != "/v1/records" || got.Host != "cloud.test:443" {
		t.Errorf("asked %s %s of %s", got.Method, got.URL.RequestURI(), got.Host)
	}
	if got.Header.Get("Authorization") != "Bearer "+goodToken {
		t.Error("the request did not carry the whole token as a bearer token")
	}
	if got.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Errorf("content type %q", got.Header.Get("Content-Type"))
	}
	if string(body) != "{\"id\":\"a\"}\n{\"id\":\"b\"}\n" {
		t.Errorf("body %q", body)
	}
	// The token is in the one header and nowhere else in the request.
	delete(got.Header, "Authorization")
	noSecret(t, fmt.Sprintf("%s %v %s", got.URL, got.Header, body))
}

func TestOnlyOneAnswerMeansKept(t *testing.T) {
	long := `{"sender":"beacon-1","kept":2,"pad":"` + strings.Repeat("x", AnswerBytes) + `"}`
	for _, c := range []struct {
		name    string
		cloud   http.Handler
		code    string
		step    string
		lasting bool
		wait    time.Duration
	}{
		{"another sender", answering(200, `{"sender":"beacon-2","kept":2}`), IdentityOther, StepIdentity, true, 0},
		{"a sender that is not written as one", answering(200, `{"sender":"<b>x y</b>","kept":2}`), IdentityOther, StepIdentity, true, 0},
		{"no sender", answering(200, `{"kept":2}`), IdentityMissing, StepIdentity, true, 0},
		{"an empty sender", answering(200, `{"sender":"","kept":2}`), IdentityMissing, StepIdentity, true, 0},
		{"fewer lines kept than sent", answering(200, `{"sender":"beacon-1","kept":1}`), KeptOther, StepAnswer, false, 0},
		{"more lines kept than sent", answering(200, `{"sender":"beacon-1","kept":3}`), KeptOther, StepAnswer, false, 0},
		{"no count", answering(200, `{"sender":"beacon-1"}`), KeptOther, StepAnswer, false, 0},
		{"a body that is not the answer", answering(200, `<html>welcome</html>`), AnswerUnreadable, StepAnswer, false, 0},
		{"an empty body", answering(200, ``), AnswerUnreadable, StepAnswer, false, 0},
		{"a longer answer than Beacon reads", answering(200, long), AnswerUnreadable, StepAnswer, false, 0},
		{"another status of success", answering(204, ``), OtherStatus, StepAnswer, false, 0},
		{"created", answering(201, `{"sender":"beacon-1","kept":2}`), OtherStatus, StepAnswer, false, 0},
		{"a wait", answering(429, ``, "Retry-After", "120"), AskedToWait, StepAnswer, false, 2 * time.Minute},
		{"a wait, from a receiver that is not up", answering(503, ``, "Retry-After", "7"), AskedToWait, StepAnswer, false, 7 * time.Second},
		{"a wait of a year", answering(429, ``, "Retry-After", "31536000"), AskedToWait, StepAnswer, false, AskedWaitMost},
		{"too many requests, and no word on how long", answering(429, ``), OtherStatus, StepAnswer, false, 0},
		{"a wait that is not a number of seconds", answering(503, ``, "Retry-After", "Fri, 25 Dec 2026 10:00:00 GMT"), OtherStatus, StepAnswer, false, 0},
		{"the token refused", answering(401, ``, "WWW-Authenticate", `Bearer error="invalid_token"`), TokenRefused, StepToken, true, 0},
		{"the token refused, with more said", answering(401, ``, "WWW-Authenticate", `Bearer realm="records", error="invalid_token", error_description="unknown"`), TokenRefused, StepToken, true, 0},
		{"a 401 from something in front", answering(401, ``), OtherStatus, StepAnswer, false, 0},
		{"a 401 that asks for a password", answering(401, ``, "WWW-Authenticate", `Basic realm="x"`), OtherStatus, StepAnswer, false, 0},
		{"a 403", answering(403, ``, "WWW-Authenticate", `Bearer error="invalid_token"`), OtherStatus, StepAnswer, false, 0},
		{"a redirect", answering(302, ``, "Location", "https://elsewhere.test/v1/records"), Redirect, StepAnswer, false, 0},
		{"a redirect that keeps the method", answering(307, ``, "Location", "/v2/records"), Redirect, StepAnswer, false, 0},
		{"a fault in Cloud", answering(500, `{"sender":"beacon-1","kept":2}`), OtherStatus, StepAnswer, false, 0},
		{"not found", answering(404, ``), OtherStatus, StepAnswer, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var requests atomic.Int32
			w := newWorld(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				c.cloud.ServeHTTP(rw, r)
			}))
			got := w.send(t, `{"id":"a"}`, `{"id":"b"}`)
			if got.Kept || got.Problem.Code != c.code || got.Problem.Step != c.step || got.Problem.Lasting != c.lasting || got.Wait != c.wait {
				t.Errorf("got %+v with %+v", got, got.Problem)
			}
			// One request, whatever the answer said to do next.
			if requests.Load() != 1 {
				t.Errorf("%d requests were made", requests.Load())
			}
			if strings.ContainsAny(got.Problem.Words, "<>\n") {
				t.Errorf("text from the answer is in the words: %q", got.Problem.Words)
			}
		})
	}
}

func TestAnAnswerWithMoreHeadersThanBeaconReadsIsNotKept(t *testing.T) {
	w := newWorld(t, answering(200, `{"sender":"beacon-1","kept":1}`, "X-Pad", strings.Repeat("x", 2*AnswerHeaderBytes)))
	if got := w.send(t, `{"id":"a"}`); got.Kept {
		t.Errorf("got %+v", got)
	}
}

func TestWhoseCertificateItIs(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name  string
		setUp func(t *testing.T, w *world)
		code  string
		// or is what the system's own way of checking a certificate may say
		// in its place; macOS has one.
		or   string
		step string
	}{
		{"for another name", func(t *testing.T, w *world) {
			certificate, _ := w.authority.Certificate(now.Add(-time.Hour), now.Add(time.Hour), "other.test")
			w.serve(t, w.receiver, certificate)
		}, CertificateName, "", StepCertificate},
		{"from another authority", func(t *testing.T, w *world) {
			other, _ := cloudtest.NewAuthority()
			certificate, _ := other.Certificate(now.Add(-time.Hour), now.Add(time.Hour), "cloud.test")
			w.serve(t, w.receiver, certificate)
		}, CertificateIssuer, "", StepCertificate},
		{"from an authority the system does not know, and no file given", func(t *testing.T, w *world) {
			w.cloud.CAFile = ""
		}, CertificateIssuer, CertificateOther, StepCertificate},
		{"past its time", func(t *testing.T, w *world) {
			certificate, _ := w.authority.Certificate(now.Add(-2*time.Hour), now.Add(-time.Hour), "cloud.test")
			w.serve(t, w.receiver, certificate)
		}, CertificateTime, "", StepCertificate},
		{"an authority's file that is not there", func(t *testing.T, w *world) {
			w.cloud.CAFile = filepath.Join(w.dir, "nothing.pem")
		}, AuthorityFile, "", StepCertificate},
		{"an authority's file with no certificate in it", func(t *testing.T, w *world) {
			os.WriteFile(w.cloud.CAFile, []byte("not a certificate\n"), 0o644)
		}, AuthorityFile, "", StepCertificate},
		{"something that does not speak TLS", func(t *testing.T, w *world) {
			plain := httptest.NewServer(w.receiver)
			t.Cleanup(plain.Close)
			w.way.ConnectTo = plain.Listener.Addr().String()
		}, NotTLS, "", StepAddress},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, nil)
			c.setUp(t, w)
			got := w.send(t, `{"id":"a"}`)
			if got.Kept || (got.Problem.Code != c.code && got.Problem.Code != c.or) || got.Problem.Step != c.step || !got.Problem.Lasting {
				t.Errorf("got %+v with %+v", got, got.Problem)
			}
			// It ended before the token was sent.
			if w.receiver.Requests() != 0 || len(w.receiver.Lines()) != 0 {
				t.Error("a request reached what answered there")
			}
		})
	}
}

func TestWhereTheWayOutStopsIt(t *testing.T) {
	closed := func(t *testing.T) string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listener.Close()
		return listener.Addr().String()
	}
	for _, c := range []struct {
		name    string
		setUp   func(t *testing.T, w *world)
		code    string
		lasting bool
		words   string
	}{
		{"it is not there", func(t *testing.T, w *world) {
			w.socket = filepath.Join(w.dir, "nothing.sock")
		}, WayOutNotThere, false, "it is not there"},
		{"it passes another address", func(t *testing.T, w *world) {
			w.socket = dockertest.Socket(t, out.New("other.test:443"))
		}, WayOutAddress, true, "it refused: not the address it was given"},
		{"it was started with no address", func(t *testing.T, w *world) {
			w.socket = dockertest.Socket(t, out.New(""))
		}, WayOutNoAddress, true, ""},
		{"something else is on its socket", func(t *testing.T, w *world) {
			w.socket = dockertest.Socket(t, answering(200, ``))
		}, WayOutOther, true, ""},
		{"nothing answers at the address", func(t *testing.T, w *world) {
			w.way.ConnectTo = closed(t)
		}, NoAnswer, false, "it refused: no answer at the address"},
		{"the name is not found", func(t *testing.T, w *world) {
			w.way.ConnectTo = ""
			w.way.Dial = func(context.Context, string, string) (net.Conn, error) {
				return nil, &net.DNSError{Err: "no such host", Name: "cloud.test", IsNotFound: true}
			}
		}, NameNotFound, false, "it refused: the name was not found"},
		{"the proxy behind it is not there", func(t *testing.T, w *world) {
			w.way.Proxy = closed(t)
		}, ProxyNoAnswer, false, ""},
		{"the proxy behind it says no", func(t *testing.T, w *world) {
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
					conn.Read(make([]byte, 1024))
					fmt.Fprint(conn, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
					conn.Close()
				}
			}()
			w.way.Proxy = listener.Addr().String()
		}, ProxyRefused, false, "the proxy behind it said no: 407 Proxy Authentication Required"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, nil)
			c.setUp(t, w)
			got := w.send(t, `{"id":"a"}`)
			if got.Kept || got.Problem.Code != c.code || got.Problem.Step != StepWayOut || got.Problem.Lasting != c.lasting {
				t.Fatalf("got %+v with %+v", got, got.Problem)
			}
			if c.words != "" && got.Problem.Words != c.words {
				t.Errorf("it says %q, want %q", got.Problem.Words, c.words)
			}
			if w.receiver.Requests() != 0 {
				t.Error("a request reached Cloud")
			}
		})
	}
}

func TestTheTokensFile(t *testing.T) {
	w := newWorld(t, nil)

	os.Remove(w.cloud.TokenFile)
	if got := w.send(t, `{"id":"a"}`); got.Problem.Code != TokenUnreadable || got.Problem.Step != StepToken || got.Problem.Words != "the file cannot be read" {
		t.Errorf("with no file: %+v", got.Problem)
	}

	for name, text := range map[string]string{
		"nothing":                       "",
		"no dot":                        "beacon-1" + marker,
		"nothing before the dot":        "." + marker,
		"nothing after the dot":         "beacon-1.",
		"a space in the identity":       "beacon 1." + marker,
		"a space in the secret":         "beacon-1." + marker + " x",
		"two lines":                     "beacon-1." + marker + "\nbeacon-2." + marker,
		"a tab in the secret":           "beacon-1." + marker + "\tx",
		"a control character":           "beacon-1." + marker + "\x00",
		"what is not text":              "beacon-1." + marker + "\xff\xfe",
		"an identity of 65 characters":  strings.Repeat("a", 65) + "." + marker,
		"a secret of 513 characters":    "beacon-1." + marker + strings.Repeat("x", 513-len(marker)),
		"other signs in the identity":   "beacon/1." + marker,
		"the word Bearer in front":      "Bearer beacon-1." + marker,
		"more than a token's file ever": "beacon-1." + marker + strings.Repeat("x", 8<<10),
	} {
		w.token(t, text)
		got := w.send(t, `{"id":"a"}`)
		if got.Problem.Code != TokenMalformed || got.Problem.Words != "the file does not hold a token" || !got.Problem.Lasting {
			t.Errorf("%s: %+v", name, got.Problem)
		}
	}
	if w.receiver.Requests() != 0 {
		t.Error("a request was made with a file that holds no token")
	}

	// What is one: dots in the secret, any sign that is not a space, and
	// space around the whole.
	for name, text := range map[string]string{
		"dots in the secret":     "beacon-1.a.b.c",
		"the longest there is":   strings.Repeat("a", 64) + "." + strings.Repeat("x", 512),
		"signs":                  "b_1-X.+/=~!@#$%^&*()é",
		"space and lines around": "\n  beacon-1.abc \r\n\n",
	} {
		token, err := ParseToken(text)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if whole := token.Identity + "." + token.secret; whole != strings.TrimSpace(text) {
			t.Errorf("%s: read as %q", name, whole)
		}
	}
}

func TestATokenPrintsAsAFixedWord(t *testing.T) {
	token, err := ParseToken(goodToken)
	if err != nil {
		t.Fatal(err)
	}
	asJSON, _ := json.Marshal(struct {
		Token Token
		Again *Token
	}{token, &token})
	shown := fmt.Sprint(token, &token) + fmt.Sprintf("%v %+v %#v %s %q %x %d", token, token, token, token, token, token, token) +
		fmt.Sprintf("%v %+v %#v", &token, struct{ T Token }{token}, []Token{token}) + string(asJSON) +
		fmt.Errorf("with %w and %v", ErrNotAToken, token).Error()
	noSecret(t, shown)
	if !strings.Contains(shown, "[token]") {
		t.Errorf("printed as %s", shown)
	}
	if token.header() != "Bearer "+goodToken {
		t.Error("the header is not the whole token")
	}
}

func TestProxySettingsInBeaconsOwnEnvironmentDecideNothing(t *testing.T) {
	w := newWorld(t, nil)
	// Somewhere nothing listens: a request sent there would fail.
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(name, "http://127.0.0.1:1")
	}
	t.Setenv("NO_PROXY", "")
	if got := w.send(t, `{"id":"a"}`); !got.Kept {
		t.Errorf("got %+v with %+v", got, got.Problem)
	}
}

// waitFor waits until a condition holds, and fails the test if it never does.
func waitFor(t *testing.T, what string, holds func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if holds() {
			return
		}
	}
	t.Fatalf("waited for %s", what)
}

// running starts a sender on a new outbox, and stops it when the test ends.
type running struct {
	box    *outbox.Outbox
	status string
	log    *logged
	stop   func()
}

type logged struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func (w *world) run(t *testing.T) *running {
	t.Helper()
	return w.runWaiting(t, 10*time.Millisecond, 40*time.Millisecond)
}

// runWaiting is run with the waits after a failure said.
func (w *world) runWaiting(t *testing.T, first, most time.Duration) *running {
	t.Helper()
	box, err := outbox.Open(filepath.Join(w.dir, "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	r := &running{box: box, status: filepath.Join(w.dir, "sending.json"), log: &logged{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, Options{
			Cloud: w.cloud, Outbox: box, Socket: w.socket, StatusPath: r.status, Log: r.log,
			WaitFirst: first, WaitMost: most, LookEvery: 10 * time.Millisecond,
		})
	}()
	r.stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(func() {
		r.stop()
		box.Close()
		noSecret(t, r.log.String())
		if data, err := os.ReadFile(r.status); err == nil {
			noSecret(t, string(data))
		}
	})
	return r
}

type line struct {
	ID int `json:"id"`
}

func ids(t *testing.T, lines []string) []int {
	t.Helper()
	var got []int
	for _, text := range lines {
		var l line
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		got = append(got, l.ID)
	}
	return got
}

func inOrder(got []int, n int) bool {
	if len(got) != n {
		return false
	}
	for i, id := range got {
		if id != i {
			return false
		}
	}
	return true
}

func TestWhatWaitsIsSentAndThenWhatComes(t *testing.T) {
	w := newWorld(t, nil)
	r := w.run(t)
	for i := 0; i < 5; i++ {
		r.box.Append(line{i})
	}
	waitFor(t, "the five records that waited", func() bool { return len(w.receiver.Lines()) == 5 })
	for i := 5; i < 8; i++ {
		r.box.Append(line{i})
	}
	waitFor(t, "the three that came after", func() bool { return len(w.receiver.Lines()) == 8 })
	if got := ids(t, w.receiver.Lines()); !inOrder(got, 8) {
		t.Errorf("Cloud has %v, want 0 to 7 in order and once each", got)
	}
	waitFor(t, "the outbox to be told", func() bool {
		stats, _ := outbox.Inspect(filepath.Join(w.dir, "outbox"))
		return stats.Records == 0
	})

	status, found, err := LoadStatus(r.status)
	if err != nil || !found || status.Kept == nil || status.Problem != nil || status.Identity != "beacon-1" {
		t.Errorf("the last attempt is written down as %+v (%v)", status, err)
	}
	if said := r.log.String(); strings.Count(said, "Cloud keeps what Beacon sends, as the sender beacon-1") != 1 {
		t.Errorf("the log says:\n%s", said)
	}
}

func TestNothingIsForgottenUntilItIsKept(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	w := newWorld(t, nil)
	receiver := w.receiver
	w.serve(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(rw, "not now", http.StatusBadGateway)
			return
		}
		receiver.ServeHTTP(rw, r)
	}), mustCertificate(t, w))

	r := w.run(t)
	for i := 0; i < 4; i++ {
		r.box.Append(line{i})
	}
	waitFor(t, "the failure to be written down", func() bool {
		status, _, _ := LoadStatus(r.status)
		return status.Problem != nil && status.Problem.Code == OtherStatus && status.Since != nil
	})
	if stats, _ := outbox.Inspect(filepath.Join(w.dir, "outbox")); stats.Records != 4 {
		t.Fatalf("%d records wait while Cloud is down, want all 4", stats.Records)
	}
	// It keeps trying, and says so once.
	time.Sleep(200 * time.Millisecond)
	if said := r.log.String(); strings.Count(said, "sending does not work") != 1 {
		t.Errorf("the log says:\n%s", said)
	}

	down.Store(false)
	waitFor(t, "the records, once Cloud is back", func() bool { return len(receiver.Lines()) == 4 })
	if got := ids(t, receiver.Lines()); !inOrder(got, 4) {
		t.Errorf("Cloud has %v", got)
	}
	waitFor(t, "the recovery to be written down", func() bool {
		status, _, _ := LoadStatus(r.status)
		return status.Problem == nil && status.Since == nil && status.Kept != nil
	})
}

func mustCertificate(t *testing.T, w *world) tls.Certificate {
	t.Helper()
	certificate, err := w.authority.Certificate(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "cloud.test")
	if err != nil {
		t.Fatal(err)
	}
	return certificate
}

// An answer that is lost on the way back: Cloud has the lines, Beacon does
// not know, and sends them again. Twice does no harm; never is what must not
// happen.
func TestLinesWhoseAnswerWasLostGoAgain(t *testing.T) {
	var lose atomic.Bool
	lose.Store(true)
	w := newWorld(t, nil)
	receiver := w.receiver
	w.serve(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if lose.CompareAndSwap(true, false) {
			receiver.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(rw, "lost on the way", http.StatusBadGateway)
			return
		}
		receiver.ServeHTTP(rw, r)
	}), mustCertificate(t, w))

	r := w.run(t)
	r.box.Append(line{0})
	waitFor(t, "the line a second time", func() bool { return len(receiver.Lines()) == 2 })
	if got := receiver.Lines(); got[0] != got[1] {
		t.Errorf("Cloud has %q", got)
	}
}

func TestANewTokenIsUsedWithoutStartingAgain(t *testing.T) {
	w := newWorld(t, nil)
	w.token(t, "beacon-1."+marker+"-old")
	r := w.run(t)
	r.box.Append(line{0})
	waitFor(t, "the refusal to be written down", func() bool {
		status, _, _ := LoadStatus(r.status)
		return status.Problem != nil && status.Problem.Code == TokenRefused
	})
	if len(w.receiver.Lines()) != 0 {
		t.Fatal("Cloud kept a line sent with a token it does not know")
	}

	w.token(t, goodToken)
	waitFor(t, "the record, with the new token", func() bool { return len(w.receiver.Lines()) == 1 })
}

// A token Cloud refused is tried again slowly. Whoever writes another one
// into the file does not have to wait that out, or to start anything again.
func TestAChangedTokenEndsTheWait(t *testing.T) {
	w := newWorld(t, nil)
	w.token(t, "beacon-1."+marker+"-old")
	r := w.runWaiting(t, time.Hour, time.Hour)
	r.box.Append(line{0})
	waitFor(t, "the refusal to be written down", func() bool {
		status, _, _ := LoadStatus(r.status)
		return status.Problem != nil && status.Problem.Code == TokenRefused
	})

	// The same token written again is no reason to ask again.
	w.token(t, "beacon-1."+marker+"-old")
	time.Sleep(200 * time.Millisecond)
	if got := w.receiver.Refused(); got != 1 {
		t.Fatalf("%d requests reached Cloud with the token it refused, want the one", got)
	}

	w.token(t, goodToken)
	waitFor(t, "the record, with the new token", func() bool { return len(w.receiver.Lines()) == 1 })
}

// The same holds for the authority's file.
func TestAChangedAuthorityFileEndsTheWait(t *testing.T) {
	w := newWorld(t, nil)
	good, err := os.ReadFile(w.cloud.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	other, err := cloudtest.NewAuthority()
	if err != nil {
		t.Fatal(err)
	}
	replace := func(content []byte) {
		t.Helper()
		if err := os.WriteFile(w.cloud.CAFile+".next", content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(w.cloud.CAFile+".next", w.cloud.CAFile); err != nil {
			t.Fatal(err)
		}
	}
	replace(other.PEM)
	r := w.runWaiting(t, time.Hour, time.Hour)
	r.box.Append(line{0})
	waitFor(t, "the certificate to be refused", func() bool {
		status, _, _ := LoadStatus(r.status)
		return status.Problem != nil && status.Problem.Step == StepCertificate
	})

	replace(good)
	waitFor(t, "the record, with the authority's file mended", func() bool { return len(w.receiver.Lines()) == 1 })
}

func TestBeaconWaitsAsLongAsCloudAsks(t *testing.T) {
	var asked atomic.Int32
	var at [2]time.Time
	w := newWorld(t, nil)
	receiver := w.receiver
	w.serve(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if n := asked.Add(1); n == 1 {
			at[0] = time.Now()
			rw.Header().Set("Retry-After", "1")
			rw.WriteHeader(http.StatusTooManyRequests)
			return
		} else if n == 2 {
			at[1] = time.Now()
		}
		receiver.ServeHTTP(rw, r)
	}), mustCertificate(t, w))

	r := w.run(t)
	r.box.Append(line{0})
	waitFor(t, "the record, after the wait", func() bool { return len(receiver.Lines()) == 1 })
	// A second, though after a failure of its own it would have waited ten
	// milliseconds here.
	if waited := at[1].Sub(at[0]); waited < 900*time.Millisecond {
		t.Errorf("Beacon came back after %s, and was asked to wait a second", waited)
	}
}

func TestMoreThanFitsARequestGoesInSeveral(t *testing.T) {
	var largest atomic.Int64
	w := newWorld(t, nil)
	receiver := w.receiver
	w.serve(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.ContentLength > largest.Load() {
			largest.Store(r.ContentLength)
		}
		receiver.ServeHTTP(rw, r)
	}), mustCertificate(t, w))

	box, err := outbox.Open(filepath.Join(w.dir, "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	type padded struct {
		ID  int    `json:"id"`
		Pad string `json:"pad"`
	}
	const records = 40 // 20 KiB each: three requests' worth
	for i := 0; i < records; i++ {
		box.Append(padded{i, strings.Repeat("x", 20<<10)})
	}
	box.Close()

	w.run(t)
	waitFor(t, "all the records", func() bool { return len(receiver.Lines()) == records })
	if got := ids(t, receiver.Lines()); !inOrder(got, records) {
		t.Errorf("Cloud has them as %v", got)
	}
	if receiver.Requests() < 3 || largest.Load() > BatchBytes {
		t.Errorf("%d request(s), the largest of %d bytes; want several of %d at most", receiver.Requests(), largest.Load(), BatchBytes)
	}
}
