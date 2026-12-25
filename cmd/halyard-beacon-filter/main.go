// Command halyard-beacon-filter stands between Halyard Beacon and the Docker
// socket. See package filter for what it lets through.
//
// It listens on a Unix socket and nowhere else, so it can run with no network
// at all: what can reach the Docker socket cannot reach the network.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/filter"
	"halyard/beacon/internal/view"
)

func main() {
	docker := flag.String("docker", "/var/run/docker.sock", "the Docker socket to stand in front of")
	listen := flag.String("listen", "/run/halyard-beacon/filter.sock", "the Unix socket Beacon reads from")
	configPath := flag.String("config", "/etc/halyard-beacon/beacon.yaml", "where beacon.yaml is")
	checkOnly := flag.Bool("check", false, "ask the filter that is already listening whether it can read Docker, and exit; made for a container's health check")
	flag.Parse()

	if *checkOnly {
		if err := check(*listen); err != nil {
			fmt.Fprintln(os.Stderr, "halyard-beacon-filter:", err)
			os.Exit(1)
		}
		fmt.Println("listening, and Docker answers")
		return
	}

	// The filter takes two things from beacon.yaml: which label a service's id
	// is read from, and what on the server to keep back. They are read here
	// and not asked of Beacon, so that Beacon cannot choose what passes.
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "halyard-beacon-filter:", err)
		os.Exit(1)
	}
	if err := run(*docker, *listen, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "halyard-beacon-filter:", err)
		os.Exit(1)
	}
}

func run(docker, listen string, cfg config.Config) error {
	if err := removeStaleSocket(listen); err != nil {
		return err
	}
	listener, err := net.Listen("unix", listen)
	if err != nil {
		return err
	}
	// Beacon runs as another user and reaches this socket through a directory
	// the two share with nobody else. What is behind the socket is exactly
	// what Beacon is meant to have.
	if err := os.Chmod(listen, 0o666); err != nil {
		return err
	}

	handler := filter.New(docker)
	handler.IDLabel = cfg.ServiceIDLabel
	handler.LeaveOut, handler.ReportOnly = cfg.LeaveOut, cfg.ReportOnly
	handler.Log = os.Stderr
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		server.Close()
	}()

	fmt.Fprintf(os.Stderr, "halyard-beacon-filter: in front of %s, listening on %s, reading a service's id from the label %s\n", docker, listen, cfg.ServiceIDLabel)
	switch {
	case len(cfg.ReportOnly) > 0:
		fmt.Fprintf(os.Stderr, "halyard-beacon-filter: showing only what beacon.yaml names in report_only: %s\n", strings.Join(cfg.ReportOnly, ", "))
	case len(cfg.LeaveOut) > 0:
		fmt.Fprintf(os.Stderr, "halyard-beacon-filter: keeping back what beacon.yaml names in leave_out: %s\n", strings.Join(cfg.LeaveOut, ", "))
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// check asks the running filter for the container list, as Beacon would. An
// answer means the filter is up and Docker is behind it.
func check(listen string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	answer, err := view.NewClient(listen).Ask(ctx, http.MethodGet, "/containers")
	switch {
	case err != nil:
		return fmt.Errorf("nothing answers on %s: %w", listen, err)
	case answer.Server != view.ServerName:
		return fmt.Errorf("what answers on %s is not the filter", listen)
	case answer.Status != http.StatusOK:
		return fmt.Errorf("the filter cannot read Docker (it answered %d)", answer.Status)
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
