// Command standin stands in for Halyard Cloud's receiver where an install of
// Beacon is tried without a Cloud, as the check of every pull request does.
//
// It makes what such an install is given: a token, and the certificate of an
// authority of its own. Then it answers at /v1/records as the convention
// says, and writes down every line it keeps. It is not Cloud: it knows one
// token and judges nothing. Every start makes a new token and a new
// authority, and nothing of an earlier run is taken up again.
//
//	standin --dir ./work --name cloud.test
//
// In the directory it writes
//
//	token            the one token it accepts
//	ca.pem           the authority its certificate is from
//	other-ca.pem     another authority, which its certificate is not from
//	received.ndjson  every line it kept, in the order they came
package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"halyard/beacon/internal/cloudtest"
)

// Marker is in the secret of every token a stand-in makes, so that a check
// can look for it where no token may ever be.
const Marker = "STANDIN-SECRET"

func main() {
	listen := flag.String("listen", ":443", "the address to listen on")
	dir := flag.String("dir", ".", "the directory the token and the authority's certificate are written to, and what was received is kept in")
	names := flag.String("name", "cloud.test", "the names and IP addresses its certificate is for, with commas between")
	identity := flag.String("identity", "standin", "the identity in the token it makes")
	flag.Parse()
	if err := run(*listen, *dir, strings.Split(*names, ","), *identity); err != nil {
		fmt.Fprintln(os.Stderr, "standin:", err)
		os.Exit(1)
	}
}

func run(listen, dir string, names []string, identity string) error {
	authority, err := cloudtest.NewAuthority()
	if err != nil {
		return err
	}
	other, err := cloudtest.NewAuthority()
	if err != nil {
		return err
	}
	certificate, err := authority.Certificate(time.Now().Add(-time.Hour), time.Now().Add(23*time.Hour), names...)
	if err != nil {
		return err
	}
	random := make([]byte, 24)
	if _, err := rand.Read(random); err != nil {
		return err
	}
	token := identity + "." + Marker + "-" + hex.EncodeToString(random)

	received, err := os.OpenFile(filepath.Join(dir, "received.ndjson"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer received.Close()
	receiver := &cloudtest.Receiver{Token: token, Kept: func(line []byte) {
		received.Write(append(append([]byte(nil), line...), '\n'))
	}}

	listener, err := tls.Listen("tcp", listen, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12})
	if err != nil {
		return err
	}
	// The files last: whoever waits for the token finds a receiver that
	// already listens.
	for _, file := range []struct {
		name    string
		content []byte
		mode    os.FileMode
	}{
		{"ca.pem", authority.PEM, 0o644},
		{"other-ca.pem", other.PEM, 0o644},
		{"token", []byte(token + "\n"), 0o600},
	} {
		if err := os.WriteFile(filepath.Join(dir, file.name), file.content, file.mode); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "standin: standing in for Halyard Cloud on %s, as %s, for the sender %s; its files are in %s\n",
		listen, strings.Join(names, ", "), identity, dir)
	server := &http.Server{Handler: receiver, ReadHeaderTimeout: 10 * time.Second}
	return server.Serve(listener)
}
