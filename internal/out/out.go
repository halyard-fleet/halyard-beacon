// Package out is Beacon's way out: the one piece of it that has a network.
//
// It listens on a Unix socket, which only Beacon can reach, and does one
// thing. Asked for a connection to the address it was started with, it opens
// one and carries bytes both ways. Asked for anything else, it refuses. What
// it carries is TLS between Beacon and Cloud, so it reads no record and no
// token, and can change none.
//
// It is asked the ordinary way a proxy is, with CONNECT, and it can itself
// leave through an installer's proxy. So "one address" holds whatever that
// proxy would pass.
//
// This is the part of Beacon to read before giving it a network: the
// address is compared in ServeHTTP, and nothing but open decides where a
// connection goes.
package out

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// ServerName is the Server header of every answer the way out writes, so that
// Beacon can tell it from anything else that might answer on a socket.
const ServerName = "halyard-beacon-out"

// The headers of a refusal.
const (
	// HeaderRefused says why no connection was passed: one of the reasons
	// below.
	HeaderRefused = "Halyard-Refused"
	// HeaderProxySaid is the first line of what the proxy behind answered.
	HeaderProxySaid = "Halyard-Proxy-Said"
	// HeaderPasses is a mark of the address the way out was started with;
	// see Mark. It is on every answer.
	HeaderPasses = "Halyard-Passes"
	// HeaderThrough names the proxy the way out leaves through, where it has
	// one. It is on every answer.
	HeaderThrough = "Halyard-Leaves-Through"
)

// Why a connection was not passed.
const (
	// NotTheAddress: asked for an address other than the one it passes.
	NotTheAddress = "address"
	// NoAddress: started with a beacon.yaml that names no Cloud, so it passes
	// nothing.
	NoAddress = "no-address"
	// NotConnect: asked for something other than a connection.
	NotConnect = "not-connect"
	// Busy: as many connections as it carries at one time are open.
	Busy = "busy"
	// NameNotFound: the name in the address could not be looked up.
	NameNotFound = "name"
	// NoAnswer: nothing answered at the address.
	NoAnswer = "no-answer"
	// ProxyNoAnswer: nothing answered where the proxy behind should be.
	ProxyNoAnswer = "proxy-no-answer"
	// ProxyRefused: the proxy behind answered, and not with a connection.
	ProxyRefused = "proxy-refused"
	// ProxyPassword: the proxy behind wants a password, and its file cannot
	// be read.
	ProxyPassword = "proxy-password"
)

// The limits the way out works within.
const (
	// AtOneTime is how many connections it carries at once.
	AtOneTime = 4
	// OpenWithin is how long it gives the connection behind it to open.
	OpenWithin = 10 * time.Second
	// CarryFor is the longest it carries one connection. Beacon gives one
	// request thirty seconds.
	CarryFor = 2 * time.Minute
)

// Mark stands for the address a way out passes, and for where it connects in
// place of looking the name up. Beacon's doctor compares the mark of the
// beacon.yaml it reads with the mark of the way out that is running, which
// read the file when it started.
func Mark(passes, connectTo string) string {
	if passes == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("passes " + passes + "\nconnect_to " + connectTo + "\n"))
	return hex.EncodeToString(sum[:])[:16]
}

// WayOut is the way out. Its fields are set before it serves and not after.
type WayOut struct {
	// Passes is the one address a connection is passed to, as "name:port".
	// Empty, nothing is passed.
	Passes string
	// ConnectTo, when set, is the IP and port connected to for that address,
	// so that no name is looked up.
	ConnectTo string
	// Proxy is the installer's proxy behind the way out, as "host:port".
	// Empty, the way out connects by itself.
	Proxy string
	// ProxyUser is the user name that proxy wants, and ProxyPasswordFile the
	// file its password is read from, for each connection.
	ProxyUser         string
	ProxyPasswordFile string
	// Dial opens a connection. It is net.Dialer's unless a test sets it.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)

	open chan struct{} // one entry for each connection carried now
}

// New returns a way out that passes connections to one address.
func New(passes string) *WayOut {
	return &WayOut{Passes: passes, open: make(chan struct{}, AtOneTime)}
}

func (w *WayOut) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	h := rw.Header()
	h.Set("Server", ServerName)
	h.Set("Connection", "close")
	if mark := Mark(w.Passes, w.ConnectTo); mark != "" {
		h.Set(HeaderPasses, mark)
	}
	if w.Proxy != "" {
		h.Set(HeaderThrough, w.Proxy)
	}
	refuse := func(status int, reason string) {
		h.Set(HeaderRefused, reason)
		h.Set("Content-Type", "text/plain; charset=utf-8")
		rw.WriteHeader(status)
		fmt.Fprintln(rw, reason)
	}

	// The whole of the decision. What was asked for is compared with the one
	// address as text, before any name is looked up, so asking for another
	// address makes nothing leave this server.
	switch {
	case r.Method != http.MethodConnect:
		refuse(http.StatusMethodNotAllowed, NotConnect)
		return
	case w.Passes == "":
		refuse(http.StatusForbidden, NoAddress)
		return
	case strings.ToLower(r.Host) != w.Passes:
		refuse(http.StatusForbidden, NotTheAddress)
		return
	}

	select {
	case w.open <- struct{}{}:
		defer func() { <-w.open }()
	default:
		refuse(http.StatusServiceUnavailable, Busy)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), OpenWithin)
	behind, reason, said := w.connect(ctx)
	cancel()
	if reason != "" {
		if said != "" {
			h.Set(HeaderProxySaid, said)
		}
		refuse(http.StatusBadGateway, reason)
		return
	}
	defer behind.Close()

	hijacker, ok := rw.(http.Hijacker)
	if !ok {
		refuse(http.StatusInternalServerError, NotConnect)
		return
	}
	front, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer front.Close()

	until := time.Now().Add(CarryFor)
	front.SetDeadline(until)
	behind.SetDeadline(until)
	answer := "HTTP/1.1 200 Connection established\r\nServer: " + ServerName + "\r\n"
	if mark := Mark(w.Passes, w.ConnectTo); mark != "" {
		answer += HeaderPasses + ": " + mark + "\r\n"
	}
	if _, err := io.WriteString(front, answer+"\r\n"); err != nil {
		return
	}
	// The connection ends for both when it ends for either.
	ended := make(chan struct{}, 2)
	go func() {
		// What Beacon sent before it had the answer is already read.
		io.Copy(behind, buffered.Reader)
		ended <- struct{}{}
	}()
	go func() {
		io.Copy(front, behind)
		ended <- struct{}{}
	}()
	<-ended
}

// connect opens the connection behind the way out: to the one address, or to
// the proxy behind and through it to the one address. Where it goes is never
// taken from what was asked.
func (w *WayOut) connect(ctx context.Context) (conn net.Conn, reason, said string) {
	to := w.Passes
	if w.ConnectTo != "" {
		to = w.ConnectTo
	}
	dial := w.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}

	if w.Proxy == "" {
		conn, err := dial(ctx, "tcp", to)
		if err != nil {
			var lookup *net.DNSError
			if errors.As(err, &lookup) {
				return nil, NameNotFound, ""
			}
			return nil, NoAnswer, ""
		}
		return conn, "", ""
	}

	ask := "CONNECT " + to + " HTTP/1.1\r\nHost: " + to + "\r\n"
	if w.ProxyUser != "" {
		password, err := os.ReadFile(w.ProxyPasswordFile)
		if err != nil {
			return nil, ProxyPassword, ""
		}
		credentials := w.ProxyUser + ":" + strings.TrimRight(string(password), "\r\n")
		ask += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(credentials)) + "\r\n"
	}
	conn, err := dial(ctx, "tcp", w.Proxy)
	if err != nil {
		return nil, ProxyNoAnswer, ""
	}
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	if _, err := io.WriteString(conn, ask+"\r\n"); err != nil {
		conn.Close()
		return nil, ProxyNoAnswer, ""
	}
	reader := bufio.NewReader(conn)
	answer, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		return nil, ProxyRefused, "an answer that is not a proxy's"
	}
	if answer.StatusCode != http.StatusOK {
		conn.Close()
		return nil, ProxyRefused, Plain(answer.Status, 80)
	}
	conn.SetDeadline(time.Time{})
	return &buffered{Conn: conn, reader: reader}, "", ""
}

// buffered is a connection some of whose bytes were already read into a
// buffer, while the answer in front of them was read.
type buffered struct {
	net.Conn
	reader *bufio.Reader
}

func (b *buffered) Read(p []byte) (int, error) { return b.reader.Read(p) }

// Plain returns text from somewhere else as it can be shown in one line:
// printable ASCII only, and no longer than most.
func Plain(text string, most int) string {
	var plain strings.Builder
	for _, r := range text {
		if plain.Len() == most {
			break
		}
		if r < ' ' || r > '~' {
			r = '?'
		}
		plain.WriteRune(r)
	}
	return plain.String()
}

// Refusal is why Dial got no connection.
type Refusal struct {
	// NotThere: nothing answered on the socket. NotTheWayOut: something did,
	// and it is not the way out.
	NotThere     bool
	NotTheWayOut bool
	// Reason is one of the reasons above, and ProxySaid what the proxy behind
	// answered, where it was the one that refused.
	Reason    string
	ProxySaid string
	// Passes and Through are the way out's own headers: the mark of the
	// address it passes, and the proxy it leaves through.
	Passes  string
	Through string
}

func (r *Refusal) Error() string {
	switch {
	case r.NotThere:
		return "the way out does not answer"
	case r.NotTheWayOut:
		return "what answers is not the way out"
	}
	return "the way out refused: " + r.Reason
}

// Dial asks the way out that listens on socket for a connection to address,
// "name:port". The connection it returns reaches that address and nothing
// else. An error is a *Refusal, or ctx's own error.
func Dial(ctx context.Context, socket, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Refusal{NotThere: true}
	}
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	if _, err := io.WriteString(conn, "CONNECT "+address+" HTTP/1.1\r\nHost: "+address+"\r\n\r\n"); err != nil {
		conn.Close()
		return nil, ended(ctx, &Refusal{NotThere: true})
	}
	reader := bufio.NewReader(conn)
	answer, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		return nil, ended(ctx, &Refusal{NotTheWayOut: true})
	}
	if answer.Header.Get("Server") != ServerName {
		conn.Close()
		return nil, &Refusal{NotTheWayOut: true}
	}
	if answer.StatusCode != http.StatusOK {
		conn.Close()
		return nil, &Refusal{
			Reason:    Plain(answer.Header.Get(HeaderRefused), 32),
			ProxySaid: Plain(answer.Header.Get(HeaderProxySaid), 80),
			Passes:    Plain(answer.Header.Get(HeaderPasses), 32),
			Through:   Plain(answer.Header.Get(HeaderThrough), 255),
		}
	}
	conn.SetDeadline(time.Time{})
	return &buffered{Conn: conn, reader: reader}, nil
}

// ended returns ctx's error when ctx is why something failed, and otherwise
// the refusal.
func ended(ctx context.Context, refusal *Refusal) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return refusal
}

// LostItsNetwork reports whether a way out has nothing left to leave through:
// no interface but loopback, and no proxy behind it that answers there.
//
// It is for a way out that shares another container's network, a tunnel's.
// When that container is started again, the way out is left behind with
// loopback only, and runs on without ever reaching anything. It ends itself
// then, so that it is started again where the network is.
func LostItsNetwork(interfaces []net.Interface, proxyAnswers func() bool) bool {
	for _, i := range interfaces {
		if i.Flags&net.FlagLoopback == 0 && i.Flags&net.FlagUp != 0 {
			return false
		}
	}
	return proxyAnswers == nil || !proxyAnswers()
}
