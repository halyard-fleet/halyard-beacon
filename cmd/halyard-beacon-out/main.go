// Command halyard-beacon-out is Beacon's way out: the one piece of it that
// has a network.
//
// It passes a connection to the address beacon.yaml names for Cloud and
// refuses every other. It holds no record and no token, and cannot read the
// ones it carries. See package out.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/out"
)

func main() {
	listen := flag.String("listen", "/run/halyard-beacon-out/out.sock", "the Unix socket Beacon asks for its connection on")
	configPath := flag.String("config", "/etc/halyard-beacon/beacon.yaml", "where beacon.yaml is")
	passwordFile := flag.String("proxy-password", "/etc/halyard-beacon/out/proxy-password", "the file the password of the proxy behind is read from, where that proxy wants one")
	checkOnly := flag.Bool("check", false, "ask the way out that is already listening whether it answers, and exit; made for a container's health check")
	flag.Parse()

	if *checkOnly {
		if err := check(*listen); err != nil {
			fmt.Fprintln(os.Stderr, "halyard-beacon-out:", err)
			os.Exit(1)
		}
		fmt.Println("listening, and refusing what it was not given")
		return
	}

	// The one address is read here, from the file, and not asked of Beacon:
	// Beacon cannot choose where its connection goes.
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "halyard-beacon-out:", err)
		os.Exit(1)
	}
	way := out.New(cfg.Cloud.HostPort)
	way.ConnectTo = cfg.Cloud.ConnectTo
	if way.Proxy, way.ProxyUser, err = proxyBehind(cfg.Cloud.HostPort, *passwordFile); err != nil {
		fmt.Fprintln(os.Stderr, "halyard-beacon-out:", err)
		os.Exit(1)
	}
	way.ProxyPasswordFile = *passwordFile
	if err := run(*listen, way); err != nil {
		fmt.Fprintln(os.Stderr, "halyard-beacon-out:", err)
		os.Exit(1)
	}
}

// proxyBehind reads the ordinary proxy setting from this program's own
// environment: HTTPS_PROXY, and NO_PROXY for when not to use it. It returns
// the proxy as "host:port" and the user name it wants.
//
// A password is never taken from there. Whoever may look at the containers
// on the server can read a container's environment.
func proxyBehind(passes, passwordFile string) (proxy, user string, err error) {
	if passes == "" {
		return "", "", nil
	}
	const setting = "the proxy setting in the environment (HTTPS_PROXY)"
	// Go's own reading of those variables, as every program built with it
	// has. Its error is not shown: it repeats the setting, password and all.
	u, err := http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: "https", Host: passes}})
	switch {
	case err != nil:
		return "", "", fmt.Errorf("%s cannot be read as an address", setting)
	case u == nil:
		return "", "", nil
	case u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "":
		// A proxy's address is a host and a port. Go makes something of
		// nearly any text, and what it makes of one with more in it is not
		// what was meant.
		return "", "", fmt.Errorf("%s cannot be read as an address", setting)
	case u.Scheme != "http":
		return "", "", fmt.Errorf("%s is %s://...; the way out leaves through a proxy that is asked over http, as http://host:port", setting, u.Scheme)
	}
	if _, has := u.User.Password(); has {
		return "", "", fmt.Errorf("%s carries a password. A password is read from a file and never from the environment: "+
			"write it to %s as this container sees it, leave the user name in the address and take the password out, "+
			"and replace the password, since it has been where others can read it", setting, passwordFile)
	}
	if user = u.User.Username(); user != "" {
		if _, err := os.ReadFile(passwordFile); err != nil {
			return "", "", fmt.Errorf("%s names the user %q, and that user's password cannot be read from %s: %v", setting, user, passwordFile, errors.Unwrap(err))
		}
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	return net.JoinHostPort(u.Hostname(), port), user, nil
}

func run(listen string, way *out.WayOut) error {
	if err := removeStaleSocket(listen); err != nil {
		return err
	}
	listener, err := net.Listen("unix", listen)
	if err != nil {
		return err
	}
	// Beacon reaches this socket through a directory the two share with
	// nobody else. What is behind the socket is one address.
	if err := os.Chmod(listen, 0o666); err != nil {
		return err
	}

	server := &http.Server{
		Handler:           way,
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		server.Close()
	}()

	switch {
	case way.Passes == "":
		fmt.Fprintf(os.Stderr, "halyard-beacon-out: listening on %s; beacon.yaml names no Cloud, so nothing is passed\n", listen)
	default:
		line := fmt.Sprintf("halyard-beacon-out: listening on %s; passing connections to %s and to nothing else", listen, way.Passes)
		if way.ConnectTo != "" {
			line += ", which is reached at " + way.ConnectTo + " with no name looked up"
		}
		if way.Proxy != "" {
			line += ", through the proxy at " + way.Proxy
		}
		fmt.Fprintln(os.Stderr, line)
		go endWithoutNetwork(ctx, way.Proxy)
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// endWithoutNetwork ends this program when it has nothing left to leave
// through; see out.LostItsNetwork. Whatever started it starts it again.
func endWithoutNetwork(ctx context.Context, proxy string) {
	var answers func() bool
	if proxy != "" {
		answers = func() bool {
			conn, err := net.DialTimeout("tcp", proxy, 3*time.Second)
			if err == nil {
				conn.Close()
			}
			return err == nil
		}
	}
	every := time.NewTicker(20 * time.Second)
	defer every.Stop()
	for missed := 0; ; {
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		}
		interfaces, err := net.Interfaces()
		if err != nil {
			continue
		}
		if !out.LostItsNetwork(interfaces, answers) {
			missed = 0
			continue
		}
		// Twice in a row, so that a proxy that is slow once does not end it.
		if missed++; missed == 2 {
			fmt.Fprintln(os.Stderr, "halyard-beacon-out: this container has no network but loopback, and nothing to leave through there; ending, so that it is started again where the network is")
			os.Exit(1)
		}
	}
}

// check asks the running way out for an address it was not given. A refusal
// means it is up and is the way out.
func check(listen string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := out.Dial(ctx, listen, "halyard-beacon-check.invalid:443")
	var refusal *out.Refusal
	switch {
	case err == nil:
		conn.Close()
		return errors.New("the way out passed an address it was not given")
	case !errors.As(err, &refusal):
		return fmt.Errorf("nothing answers on %s: %w", listen, err)
	case refusal.NotThere:
		return fmt.Errorf("nothing answers on %s", listen)
	case refusal.NotTheWayOut:
		return fmt.Errorf("what answers on %s is not the way out", listen)
	case refusal.Reason != out.NotTheAddress && refusal.Reason != out.NoAddress:
		return fmt.Errorf("the way out answered %q to an address it was not given", refusal.Reason)
	}
	return nil
}

// removeStaleSocket removes the socket a previous run left behind, and
// nothing that is not a socket.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	return os.Remove(path)
}
