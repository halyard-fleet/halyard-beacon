// Command halyard-beacon says what runs on a server.
//
// It reads the server through halyard-beacon-filter and never touches the
// Docker socket itself.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/doctor"
	"halyard/beacon/internal/outbox"
	"halyard/beacon/internal/send"
	"halyard/beacon/internal/view"
	"halyard/beacon/internal/watch"
)

const usage = `usage: halyard-beacon <command> [flags]

  run      follow the server, keep a record of what changes on it, and send
           the records to Halyard Cloud where beacon.yaml names one
  doctor   say what state Beacon is in on this server, and what to do about it
  wire     try the path to Halyard Cloud now, a step at a time, and say where
           it stops; it sends no record
  health   say in one line whether a running Beacon is still looking at the
           server; made for a container's health check

All take the same flags; "halyard-beacon run -h" lists them.
`

// places are where Beacon finds things. The defaults are where a container
// would have them, so a Beacon installed the usual way is given no flags.
type places struct {
	config, filter, out, data string
}

func (p places) doctor() doctor.Options {
	return doctor.Options{
		ConfigPath:    p.config,
		DataDir:       p.data,
		FilterSocket:  p.filter,
		OutSocket:     p.out,
		DockerSockets: doctor.DefaultDockerSockets,
		Interfaces:    net.Interfaces,
	}
}

func flags(command string, args []string) places {
	var p places
	set := flag.NewFlagSet(command, flag.ExitOnError)
	set.StringVar(&p.config, "config", "/etc/halyard-beacon/beacon.yaml", "where beacon.yaml is")
	set.StringVar(&p.filter, "filter", "/run/halyard-beacon/filter.sock", "the socket halyard-beacon-filter listens on")
	set.StringVar(&p.out, "out", "/run/halyard-beacon-out/out.sock", "the socket halyard-beacon-out listens on")
	set.StringVar(&p.data, "data", "/var/lib/halyard-beacon", "the directory Beacon keeps its records in")
	set.Parse(args)
	return p
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch command := os.Args[1]; command {
	case "run":
		if err := run(flags(command, os.Args[2:])); err != nil {
			fmt.Fprintln(os.Stderr, "halyard-beacon:", err)
			fmt.Fprintln(os.Stderr, "halyard-beacon: `halyard-beacon doctor` says what is missing")
			os.Exit(1)
		}
	case "doctor":
		if doctor.Run(context.Background(), os.Stdout, flags(command, os.Args[2:]).doctor()) > 0 {
			os.Exit(1)
		}
	case "wire":
		if doctor.Wire(context.Background(), os.Stdout, flags(command, os.Args[2:]).doctor()) > 0 {
			os.Exit(1)
		}
	case "health":
		if err := health(flags(command, os.Args[2:])); err != nil {
			fmt.Fprintln(os.Stderr, "halyard-beacon:", err)
			os.Exit(1)
		}
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "halyard-beacon: no command %q\n\n%s", command, usage)
		os.Exit(2)
	}
}

// health is what Beacon's container is asked at intervals. It reads what the
// running Beacon wrote down and talks to nothing.
//
// It fails for one thing: Beacon not looking at the server. How sending goes
// is said in words and never changes the answer. Cloud out of reach is what
// the records on disk are for, starting Beacon again mends none of it, and a
// deployment tool that reads "unhealthy" must not be stopped by a token.
func health(p places) error {
	cfg, err := config.Load(p.config)
	if err != nil {
		return err
	}
	state, err := watch.LoadState(filepath.Join(p.data, "state.json"))
	if err != nil {
		return err
	}
	if state.LastSeen.IsZero() {
		return errors.New("has not looked at the server yet")
	}
	last := state.LastSeen.UTC().Format(time.RFC3339)
	if !state.Watching(cfg.ReportEvery, time.Now()) {
		return fmt.Errorf("has not looked at the server since %s", last)
	}
	fmt.Println("looking at the server; last at " + last + "; " + sending(cfg, p))
	return nil
}

// sending is the part of the health check's line about sending.
func sending(cfg config.Config, p places) string {
	if !cfg.Cloud.Sends() {
		return "not sending: beacon.yaml names no Cloud"
	}
	status, found, err := send.LoadStatus(filepath.Join(p.data, "sending.json"))
	switch {
	case err != nil || !found:
		return "nothing sent yet"
	case status.Problem != nil && status.Since != nil:
		return fmt.Sprintf("sending does not work since %s (%s)", status.Since.Format(time.RFC3339), status.Problem)
	case status.Problem != nil:
		return fmt.Sprintf("sending does not work (%s)", status.Problem)
	case status.Kept != nil:
		return "Cloud kept what was sent, last at " + status.Kept.Format(time.RFC3339)
	}
	return "nothing sent yet"
}

func run(p places) error {
	cfg, err := config.Load(p.config)
	if err != nil {
		return err
	}
	id, err := watch.Identity(p.data)
	if err != nil {
		return err
	}
	box, err := outbox.Open(filepath.Join(p.data, "outbox"))
	if err != nil {
		return err
	}
	defer box.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(os.Stderr, "halyard-beacon: %s on %s (%s), keeping records in %s\n", id, cfg.Server, cfg.Environment, p.data)

	// Sending is a second thing Beacon does, beside watching. Neither waits
	// for the other: with Cloud out of reach the records are written all the
	// same.
	var sender sync.WaitGroup
	if cfg.Cloud.Sends() {
		fmt.Fprintf(os.Stderr, "halyard-beacon: sending to %s, through the way out at %s\n", cfg.Cloud.Address, p.out)
		sender.Add(1)
		go func() {
			defer sender.Done()
			send.Run(ctx, send.Options{
				Cloud:      cfg.Cloud,
				Outbox:     box,
				Socket:     p.out,
				StatusPath: filepath.Join(p.data, "sending.json"),
				Log:        os.Stderr,
			})
		}()
	} else {
		fmt.Fprintln(os.Stderr, "halyard-beacon: not sending: beacon.yaml names no Cloud")
	}
	defer sender.Wait()
	return watch.Run(ctx, watch.Options{
		Config:    cfg,
		Client:    view.NewClient(p.filter),
		Outbox:    box,
		StatePath: filepath.Join(p.data, "state.json"),
		Beacon:    id,
		Log:       os.Stderr,
	})
}
