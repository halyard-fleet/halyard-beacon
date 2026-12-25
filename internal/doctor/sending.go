package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/out"
	"halyard/beacon/internal/send"
)

// An address the doctor asks the way out for, to see it refused. No such name
// can exist: RFC 2606 keeps .invalid for that. The way out refuses by
// comparing, before it looks anything up, so the question never leaves the
// server.
const notGiven = "halyard-beacon-doctor.invalid:443"

const startAgain = "it reads beacon.yaml once, when it starts; start the containers again\nfrom a checkout of Beacon: make restart"

// sending says how this Beacon is set up to send, and how its last attempt
// went. It asks nothing of Cloud: `halyard-beacon wire` does.
func (r *report) sending(ctx context.Context, cfg config.Config, o Options) {
	if !cfg.Cloud.Sends() {
		r.line("warn", 0, "Beacon is not sending: beacon.yaml names no Cloud",
			"its records wait on this server, and the oldest are dropped once 64 MB of them wait",
			"to send them, name Cloud in beacon.yaml and give Beacon its token:\n"+
				"cloud:\n  address: https://cloud.example.org")
		return
	}
	r.setUp(ctx, cfg.Cloud, o)
	if o.DataDir == "" {
		return
	}

	status, found, err := send.LoadStatus(filepath.Join(o.DataDir, "sending.json"))
	switch {
	case err != nil:
		r.line("FAIL", 0, "how the last attempt to send went cannot be read", err.Error())
	case !found:
		r.line("warn", 0, "Beacon has not tried to send yet",
			"it tries as soon as a record waits; `halyard-beacon wire` tries now")
	case status.Problem == nil && status.Kept != nil:
		r.line("ok", 0, "Cloud kept what Beacon sent",
			fmt.Sprintf("last at %s, as the sender %s", status.Kept.Format(time.RFC3339), status.Identity))
	case status.Problem != nil:
		details := []string{"at the last attempt, " + status.Attempt.Format(time.RFC3339)}
		if status.Since != nil {
			details[0] += "; like this since " + status.Since.Format(time.RFC3339)
		}
		if status.Kept != nil {
			details = append(details, "Cloud last kept what was sent at "+status.Kept.Format(time.RFC3339))
		}
		details = append(details, "the records wait, and go when it works again")
		if do := whatToDo(status.Problem.Code, cfg.Cloud); do != "" {
			details = append(details, do)
		}
		// What will not clear by itself is a problem here. Cloud out of reach
		// is what the records on disk are for.
		mark := "warn"
		if status.Problem.Lasting {
			mark = "FAIL"
		}
		r.line(mark, 0, "sending does not work: "+status.Problem.String(), details...)
	}
}

// setUp checks what sending needs on this server, as far as it can be seen
// without asking Cloud. It reports whether there is anything to try.
func (r *report) setUp(ctx context.Context, cloud config.Cloud, o Options) bool {
	details := []string{"through the way out, which passes a connection to " + cloud.HostPort + " and to nothing else"}
	if cloud.ConnectTo != "" {
		details = append(details, "that address is reached at "+cloud.ConnectTo+", and no name is looked up")
	}
	if cloud.CAFile != "" {
		details = append(details, "its certificate has to be from the authority in "+cloud.CAFile)
	} else {
		details = append(details, "its certificate has to be from an authority this Beacon's image carries")
	}
	r.line("ok", 0, "records go to "+cloud.Address, details...)

	ready := true
	switch token, err := send.ReadToken(cloud.TokenFile); {
	case errors.Is(err, send.ErrNotAToken):
		r.line("FAIL", 0, "the token: the file does not hold a token", cloud.TokenFile, whatToDo(send.TokenMalformed, cloud))
		ready = false
	case err != nil:
		r.line("FAIL", 0, "the token: the file cannot be read", cloud.TokenFile, whatToDo(send.TokenUnreadable, cloud))
		ready = false
	default:
		r.line("ok", 0, "the token's file holds a token",
			"Beacon sends as "+token.Identity+": the part of the token before its first dot, which is not a secret")
	}
	return r.wayOut(ctx, cloud, o.OutSocket) && ready
}

// wayOut checks that the way out answers, that it is the way out, and that
// it refuses an address it was not given.
func (r *report) wayOut(ctx context.Context, cloud config.Cloud, socket string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := out.Dial(ctx, socket, notGiven)
	var refusal *out.Refusal
	switch {
	case err == nil:
		conn.Close()
		r.line("FAIL", 0, "the way out passed an address it was not given",
			"it was asked for "+notGiven+", which is nobody's",
			"use the halyard-beacon-out this Beacon was released with")
	case !errors.As(err, &refusal) || refusal.NotThere:
		r.line("FAIL", 0, "the way out: nothing answers at "+socket,
			"it is the one piece of Beacon with a network; without it nothing is sent",
			whatToDo(send.WayOutNotThere, cloud))
	case refusal.NotTheWayOut:
		r.line("FAIL", 0, "what answers at "+socket+" is not the way out",
			"point Beacon at the socket halyard-beacon-out listens on")
	case refusal.Reason == out.NoAddress:
		r.line("FAIL", 0, "the way out was started when beacon.yaml named no Cloud, and passes nothing", startAgain)
	case refusal.Reason != out.NotTheAddress:
		r.line("FAIL", 0, fmt.Sprintf("the way out answered %q when asked for an address it was not given", refusal.Reason),
			"use the halyard-beacon-out this Beacon was released with")
	case refusal.Passes != out.Mark(cloud.HostPort, cloud.ConnectTo):
		r.line("FAIL", 0, "the way out passes another address than beacon.yaml names now",
			"nothing is sent until the two agree", startAgain)
	default:
		leaves := "it connects by itself"
		if refusal.Through != "" {
			leaves = "it leaves through the proxy at " + refusal.Through
		}
		r.line("ok", 0, "the way out answers at "+socket+", and refuses an address it was not given", leaves)
		return true
	}
	return false
}

// ownNetwork checks that Beacon itself has no network: the container that
// holds the records is meant to have none, so that the way out is the only
// way anything leaves.
func (r *report) ownNetwork(o Options) {
	if o.Interfaces == nil {
		return
	}
	interfaces, err := o.Interfaces()
	if err != nil {
		r.line("warn", 0, "whether Beacon has a network of its own cannot be seen", err.Error())
		return
	}
	var up []string
	for _, i := range interfaces {
		if i.Flags&net.FlagUp != 0 && i.Flags&net.FlagLoopback == 0 {
			up = append(up, i.Name)
		}
	}
	if len(up) == 0 {
		r.line("ok", 0, "Beacon has no network of its own")
		return
	}
	r.line("FAIL", 0, "Beacon has a network of its own: "+strings.Join(up, ", "),
		"what holds the records is meant to have none, so that the way out is the only way anything leaves",
		"give Beacon's container no network, as deploy/compose.yaml does with network_mode: none")
}

// whatToDo is the line under a problem with sending that says how to mend it.
func whatToDo(code string, cloud config.Cloud) string {
	switch code {
	case send.TokenUnreadable:
		return "write the token Cloud made for this server into that file, in a directory Beacon's container is given,\n" +
			"and let the user Beacon runs as read it (65532 in its container)"
	case send.TokenMalformed:
		return "the file holds the token as Cloud wrote it and nothing else: an identity, a dot and a secret, on one line"
	case send.TokenRefused:
		return "Cloud does not know this token: make a new one there for this server and write it into " + cloud.TokenFile + "\n" +
			"Beacon reads the file for every request, so nothing has to be started again"
	case send.AuthorityFile:
		return "cloud.ca_file names a file with the authority's certificate in it, as PEM, in a directory Beacon's container is given"
	case send.WayOutNotThere:
		return "start it, and see what it says: docker compose -f deploy/compose.yaml logs out"
	case send.WayOutAddress, send.WayOutNoAddress:
		return "the way out passes the address it read when it started; " + startAgain
	case send.NameNotFound:
		return "the name is looked up where the way out runs: check the name in cloud.address,\n" +
			"or say where it is reached in cloud.connect_to"
	case send.NoAnswer:
		return "check that " + cloud.HostPort + " can be reached from this server, and that nothing on the way closes it"
	case send.ProxyNoAnswer:
		return "the way out leaves through the proxy its environment names (HTTPS_PROXY): check that address,\n" +
			"and that the proxy can be reached from the way out's network"
	case send.ProxyRefused:
		return "the way out leaves through the proxy its environment names (HTTPS_PROXY): check what the proxy lets through\n" +
			"where it wants a user and a password (407), the user's name goes in that address, as http://user@host:port,\n" +
			"and the password in a file, /etc/halyard-beacon/out/proxy-password on the server"
	case send.ProxyPassword:
		return "the password is read from a file the way out's container is given: /etc/halyard-beacon/out/proxy-password on the server"
	case send.NotTLS:
		return "cloud.address is where Cloud's receiver answers over TLS: check the name and the port"
	case send.CertificateName:
		return "check the name in cloud.address: it has to be the name Cloud's certificate is for"
	case send.CertificateIssuer, send.CertificateOther:
		if cloud.CAFile != "" {
			return "cloud.ca_file names the one authority Beacon accepts: check that Cloud's certificate is from it"
		}
		return "Beacon accepts the authorities its image carries; where Cloud has one of its own, name its certificate in cloud.ca_file"
	case send.CertificateTime:
		return "check this server's clock, and until when Cloud's certificate is good"
	case send.IdentityMissing, send.IdentityOther:
		return "what answers at cloud.address is not the Cloud this token is from: check the address, and that the token is this server's"
	case send.Redirect:
		return "if Cloud has moved, write where it is now in cloud.address"
	}
	return ""
}

// Wire tries the whole path to Cloud now, a step at a time, and says at which
// step it stops. It sends a request with no lines, which writes nothing in
// Cloud. It returns how many problems it found.
func Wire(ctx context.Context, w io.Writer, o Options) int {
	r := &report{out: w}
	fmt.Fprint(w, "Halyard Beacon wire\n\n")
	if cfg, ok := r.config(o.ConfigPath); ok {
		r.wire(ctx, cfg.Cloud, o)
	}
	fmt.Fprintln(w)
	if r.problems == 0 {
		fmt.Fprintln(w, "Records can be sent.")
	} else {
		fmt.Fprintf(w, "%d problem(s) found.\n", r.problems)
	}
	return r.problems
}

func (r *report) wire(ctx context.Context, cloud config.Cloud, o Options) {
	if !cloud.Sends() {
		r.line("FAIL", 0, "beacon.yaml names no Cloud, so there is nothing to try",
			"name it, and give Beacon its token:\ncloud:\n  address: https://cloud.example.org")
		return
	}
	ready := r.setUp(ctx, cloud, o)
	r.ownNetwork(o)
	if !ready {
		r.line("warn", 0, "Cloud was not asked: what is above comes first")
		return
	}

	outcome := send.Send(ctx, cloud, o.OutSocket, nil, 0)
	if !outcome.Kept {
		details := []string{"a request with no lines was sent to " + cloud.Address + ", and this is where it stopped"}
		if do := whatToDo(outcome.Problem.Code, cloud); do != "" {
			details = append(details, do)
		}
		r.line("FAIL", 0, outcome.Problem.String(), details...)
		return
	}
	r.line("ok", 0, "Cloud answers at "+cloud.HostPort+", with a certificate for "+cloud.Host)
	r.line("ok", 0, "Cloud accepts the token, and knows this sender as "+outcome.Identity,
		"asked with a request that holds no lines, which writes nothing there")
}
