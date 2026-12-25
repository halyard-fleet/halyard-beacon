// Package send takes Beacon's records to Halyard Cloud.
//
// It has no network. Each request asks the way out, over a Unix socket, for
// a connection to the one address beacon.yaml names, and speaks TLS to Cloud
// inside that connection: the way out carries bytes it cannot read.
//
// The convention is one request:
//
//	POST /v1/records
//	Authorization: Bearer <identity>.<secret>
//	Content-Type: application/x-ndjson
//
// with the records as they are on disk, one JSON object a line, oldest
// first. Cloud's answer is taken as "kept" in one case only: status 200, the
// sender's own identity in it, and a count equal to the lines sent. In every
// other case the same lines go again later. Nothing Cloud answers makes
// Beacon do anything else: it follows no redirect and takes no order.
package send

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/out"
)

// The limits a sender works within.
const (
	// RequestWithin is how long one request may take, from asking the way out
	// to the end of the answer.
	RequestWithin = 30 * time.Second
	// WaitFirst and WaitMost are how long Beacon waits after a failure: the
	// first time, and at most. In between, each wait is twice the one before.
	WaitFirst = 5 * time.Second
	WaitMost  = 5 * time.Minute
	// AskedWaitMost is the longest wait Cloud can ask for. Without it one
	// answer could silence a Beacon for a year.
	AskedWaitMost = time.Hour
	// AnswerBytes is how much of an answer's body Beacon reads, and
	// AnswerHeaderBytes how much of its headers. A longer answer counts as
	// nothing kept.
	AnswerBytes       = 4 << 10
	AnswerHeaderBytes = 16 << 10
	// BatchBytes is how much Beacon puts in one request. The convention
	// allows 1 MiB; a single line longer than this goes alone.
	BatchBytes = 256 << 10
)

// Path is where records are sent, under Cloud's address.
const Path = "/v1/records"

// The steps of sending, as a check names them.
const (
	StepToken       = "the token"
	StepWayOut      = "the way out"
	StepAddress     = "the address"
	StepCertificate = "the certificate"
	StepIdentity    = "the identity"
	StepAnswer      = "the answer"
)

// What went wrong, in one word each. A Problem's Code is one of these; the
// doctor goes by it to say what to do.
const (
	TokenUnreadable   = "token-unreadable"
	TokenMalformed    = "token-malformed"
	TokenRefused      = "token-refused"
	AuthorityFile     = "authority-file"
	WayOutNotThere    = "way-out-not-there"
	WayOutOther       = "way-out-other"
	WayOutAddress     = "way-out-address"
	WayOutNoAddress   = "way-out-no-address"
	WayOutBusy        = "way-out-busy"
	NameNotFound      = "name-not-found"
	NoAnswer          = "no-answer"
	ProxyNoAnswer     = "proxy-no-answer"
	ProxyRefused      = "proxy-refused"
	ProxyPassword     = "proxy-password"
	NotTLS            = "not-tls"
	Handshake         = "handshake"
	CertificateName   = "certificate-name"
	CertificateIssuer = "certificate-authority"
	CertificateTime   = "certificate-time"
	CertificateOther  = "certificate-other"
	IdentityMissing   = "identity-missing"
	IdentityOther     = "identity-other"
	KeptOther         = "kept-other"
	AskedToWait       = "asked-to-wait"
	Redirect          = "redirect"
	OtherStatus       = "other-status"
	AnswerUnreadable  = "answer-unreadable"
	NoAnswerInTime    = "no-answer-in-time"
	ConnectionEnded   = "connection-ended"
)

// A problem's words are one line of plain text, this long at most.
const wordsAtMost = 200

// Problem is why a request did not end with the lines kept.
type Problem struct {
	// Step is where it went wrong, and Words what happened there. Together
	// they are what Beacon's log, the health check and the doctor say.
	Step  string `json:"step"`
	Words string `json:"words"`
	// Code is one of the words above.
	Code string `json:"code"`
	// Lasting marks a problem that will not clear by itself: somebody has to
	// change something on this server or in Cloud.
	Lasting bool `json:"lasting,omitempty"`
}

func (p *Problem) String() string { return p.Step + ": " + p.Words }

func problem(step, code, words string, lasting bool) *Problem {
	return &Problem{Step: step, Code: code, Words: out.Plain(words, wordsAtMost), Lasting: lasting}
}

// Outcome is how one request ended.
type Outcome struct {
	// Kept is true when Cloud has every line of the request.
	Kept bool
	// Identity is the identity Beacon sent as: the one in its token, where
	// the token could be read.
	Identity string
	// Wait is how long Cloud asked Beacon to wait, cut to AskedWaitMost.
	Wait time.Duration
	// Problem is set whenever Kept is not.
	Problem *Problem
}

// Send makes one request: body is lines whole lines, each with its line end.
// With no lines it is a check, which writes nothing in Cloud.
//
// The token and the authority's file are read here, for each request, so
// that a new one is used without Beacon being started again.
func Send(ctx context.Context, cloud config.Cloud, socket string, body []byte, lines int) Outcome {
	token, err := ReadToken(cloud.TokenFile)
	switch {
	case errors.Is(err, ErrNotAToken):
		return Outcome{Problem: problem(StepToken, TokenMalformed, "the file does not hold a token", true)}
	case err != nil:
		return Outcome{Problem: problem(StepToken, TokenUnreadable, "the file cannot be read", true)}
	}
	outcome := Outcome{Identity: token.Identity}

	var authorities *x509.CertPool // nil: the ones this program finds on its system
	if cloud.CAFile != "" {
		data, err := os.ReadFile(cloud.CAFile)
		authorities = x509.NewCertPool()
		if err != nil || !authorities.AppendCertsFromPEM(data) {
			outcome.Problem = problem(StepCertificate, AuthorityFile, "the authority's file (ca_file) cannot be read, or holds no certificate", true)
			return outcome
		}
	}

	ctx, cancel := context.WithTimeout(ctx, RequestWithin)
	defer cancel()
	// Where the connection failed, as the function that opens it saw it. The
	// client hands back its own error, which says less.
	var failed atomic.Pointer[Problem]
	client := &http.Client{
		Transport: &http.Transport{
			// Nothing in Beacon's own environment decides where it goes.
			Proxy: nil,
			DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				// Always the address from beacon.yaml, whatever is asked for.
				conn, err := out.Dial(ctx, socket, cloud.HostPort)
				if err != nil {
					failed.Store(wayOutProblem(ctx, err))
					return nil, err
				}
				secure := tls.Client(conn, &tls.Config{
					ServerName: cloud.Host,
					RootCAs:    authorities,
					MinVersion: tls.VersionTLS12,
					NextProtos: []string{"http/1.1"},
				})
				if err := secure.HandshakeContext(ctx); err != nil {
					conn.Close()
					failed.Store(handshakeProblem(ctx, err, cloud.CAFile != ""))
					return nil, err
				}
				return secure, nil
			},
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: AnswerHeaderBytes,
		},
		// No redirect is followed: the answer is taken as it is.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+cloud.HostPort+Path, bytes.NewReader(body))
	if err != nil {
		outcome.Problem = problem(StepAddress, ConnectionEnded, "the request could not be made", true)
		return outcome
	}
	// The one place the token goes: a header, inside TLS.
	request.Header.Set("Authorization", token.header())
	request.Header.Set("Content-Type", "application/x-ndjson")
	request.Header.Set("User-Agent", "halyard-beacon")

	answer, err := client.Do(request)
	if err != nil {
		switch {
		case failed.Load() != nil:
			outcome.Problem = failed.Load()
		case ctx.Err() != nil:
			outcome.Problem = problem(StepAnswer, NoAnswerInTime, fmt.Sprintf("none within %s", RequestWithin), false)
		default:
			outcome.Problem = problem(StepAnswer, ConnectionEnded, "the connection ended before an answer came", false)
		}
		return outcome
	}
	defer answer.Body.Close()
	said, err := io.ReadAll(io.LimitReader(answer.Body, AnswerBytes+1))
	if err != nil && ctx.Err() != nil {
		outcome.Problem = problem(StepAnswer, NoAnswerInTime, fmt.Sprintf("not whole within %s", RequestWithin), false)
		return outcome
	}

	switch status := answer.StatusCode; {
	case status == http.StatusOK:
		outcome.Problem = kept(said, len(said) > AnswerBytes, token.Identity, lines)
		outcome.Kept = outcome.Problem == nil
	case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
		seconds, err := strconv.Atoi(strings.TrimSpace(answer.Header.Get("Retry-After")))
		if err != nil || seconds < 0 {
			outcome.Problem = otherStatus(status)
			break
		}
		outcome.Wait = min(time.Duration(seconds)*time.Second, AskedWaitMost)
		outcome.Problem = problem(StepAnswer, AskedToWait, fmt.Sprintf("Cloud asked Beacon to wait %s", outcome.Wait), false)
	case status == http.StatusUnauthorized && saysInvalidToken(answer.Header):
		outcome.Problem = problem(StepToken, TokenRefused, "refused", true)
	case status >= 300 && status < 400:
		outcome.Problem = problem(StepAnswer, Redirect, fmt.Sprintf("a redirect (%d), which is not followed: nothing is taken as kept", status), false)
	default:
		outcome.Problem = otherStatus(status)
	}
	return outcome
}

func otherStatus(status int) *Problem {
	return problem(StepAnswer, OtherStatus, fmt.Sprintf("status %d, and not as Cloud's receiver gives it: nothing is taken as kept", status), false)
}

// kept reads a 200 answer. It returns nil when the answer says that this
// sender's lines were all kept.
func kept(body []byte, tooLong bool, identity string, lines int) *Problem {
	var answer struct {
		Sender *string `json:"sender"`
		Kept   *int    `json:"kept"`
	}
	if tooLong || json.Unmarshal(body, &answer) != nil {
		return problem(StepAnswer, AnswerUnreadable, "status 200 with a body that is not Cloud's answer: nothing is taken as kept", false)
	}
	switch {
	case answer.Sender == nil || *answer.Sender == "":
		return problem(StepIdentity, IdentityMissing, "the answer carries none", true)
	case *answer.Sender != identity && IsIdentity(*answer.Sender):
		return problem(StepIdentity, IdentityOther, fmt.Sprintf("the answer carries %s, and the token's is %s", *answer.Sender, identity), true)
	case *answer.Sender != identity:
		return problem(StepIdentity, IdentityOther, fmt.Sprintf("the answer carries another, which is not written as one; the token's is %s", identity), true)
	case answer.Kept == nil:
		return problem(StepAnswer, KeptOther, "it does not say how many lines were kept", false)
	case *answer.Kept != lines:
		return problem(StepAnswer, KeptOther, fmt.Sprintf("Cloud says it kept %d of the %d line(s) sent", *answer.Kept, lines), false)
	}
	return nil
}

var invalidToken = regexp.MustCompile(`(?i)\berror\s*=\s*"?invalid_token\b`)

// saysInvalidToken reports whether a 401 came from Cloud's receiver, which
// says so in the standard header. A 401 without it came from something in
// front, and says nothing about the token.
func saysInvalidToken(header http.Header) bool {
	for _, value := range header.Values("WWW-Authenticate") {
		if len(value) >= 6 && strings.EqualFold(value[:6], "Bearer") && invalidToken.MatchString(value) {
			return true
		}
	}
	return false
}

// wayOutProblem says why the way out gave no connection.
func wayOutProblem(ctx context.Context, err error) *Problem {
	var refusal *out.Refusal
	if !errors.As(err, &refusal) {
		if ctx.Err() != nil {
			return problem(StepWayOut, NoAnswerInTime, "it did not answer in time", false)
		}
		return problem(StepWayOut, WayOutNotThere, "it is not there", false)
	}
	switch {
	case refusal.NotThere:
		return problem(StepWayOut, WayOutNotThere, "it is not there", false)
	case refusal.NotTheWayOut:
		return problem(StepWayOut, WayOutOther, "what answers on its socket is not the way out", true)
	}
	switch refusal.Reason {
	case out.NotTheAddress:
		return problem(StepWayOut, WayOutAddress, "it refused: not the address it was given", true)
	case out.NoAddress:
		return problem(StepWayOut, WayOutNoAddress, "it refused: it was started when beacon.yaml named no Cloud", true)
	case out.NameNotFound:
		return problem(StepWayOut, NameNotFound, "it refused: the name was not found", false)
	case out.NoAnswer:
		return problem(StepWayOut, NoAnswer, "it refused: no answer at the address", false)
	case out.Busy:
		return problem(StepWayOut, WayOutBusy, "it refused: it carries as many connections as it may", false)
	case out.ProxyNoAnswer:
		return problem(StepWayOut, ProxyNoAnswer, "the proxy behind it does not answer", false)
	case out.ProxyPassword:
		return problem(StepWayOut, ProxyPassword, "it cannot read the password of the proxy behind it", true)
	case out.ProxyRefused:
		return problem(StepWayOut, ProxyRefused, "the proxy behind it said no: "+refusal.ProxySaid, false)
	}
	return problem(StepWayOut, WayOutOther, "it refused, and did not say why in words Beacon knows", false)
}

// handshakeProblem says why TLS did not start with what answered.
func handshakeProblem(ctx context.Context, err error, ownAuthority bool) *Problem {
	var (
		name    x509.HostnameError
		issuer  x509.UnknownAuthorityError
		invalid x509.CertificateInvalidError
		notTLS  tls.RecordHeaderError
		// What the certificate was refused for, where the system's own way of
		// checking one gives no reason Go has a name for.
		refused *tls.CertificateVerificationError
	)
	switch {
	case errors.As(err, &name):
		return problem(StepCertificate, CertificateName, "it is for another name", true)
	case errors.As(err, &issuer) && ownAuthority:
		return problem(StepCertificate, CertificateIssuer, "it is not from the authority Beacon was given (ca_file)", true)
	case errors.As(err, &issuer):
		return problem(StepCertificate, CertificateIssuer, "it is from an authority Beacon was not given", true)
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return problem(StepCertificate, CertificateTime, "it is not valid at this server's time", true)
	case errors.As(err, &invalid), errors.As(err, &refused):
		return problem(StepCertificate, CertificateOther, "it is not one Beacon accepts", true)
	case errors.As(err, &notTLS):
		return problem(StepAddress, NotTLS, "what answers there does not speak TLS", true)
	case ctx.Err() != nil:
		return problem(StepAddress, NoAnswerInTime, "what answers there did not start TLS in time", false)
	}
	return problem(StepAddress, Handshake, "TLS could not be started with what answers there", false)
}
