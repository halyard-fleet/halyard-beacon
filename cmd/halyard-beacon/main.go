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
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/doctor"
	"halyard/beacon/internal/outbox"
	"halyard/beacon/internal/view"
	"halyard/beacon/internal/watch"
)

const usage = `usage: halyard-beacon <command> [flags]

  run      follow the server and keep a record of what changes on it
  doctor   say what state Beacon is in on this server, and what to do about it
  health   say in one line whether a running Beacon is still looking at the
           server; made for a container's health check

All take the same flags; "halyard-beacon run -h" lists them.
`

// places are where Beacon finds things. The defaults are where a container
// would have them, so a Beacon installed the usual way is given no flags.
type places struct {
	config, filter, data string
}

func flags(command string, args []string) places {
	var p places
	set := flag.NewFlagSet(command, flag.ExitOnError)
	set.StringVar(&p.config, "config", "/etc/halyard-beacon/beacon.yaml", "where beacon.yaml is")
	set.StringVar(&p.filter, "filter", "/run/halyard-beacon/filter.sock", "the socket halyard-beacon-filter listens on")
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
		p := flags(command, os.Args[2:])
		problems := doctor.Run(context.Background(), os.Stdout, doctor.Options{
			ConfigPath:    p.config,
			DataDir:       p.data,
			FilterSocket:  p.filter,
			DockerSockets: doctor.DefaultDockerSockets,
		})
		if problems > 0 {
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
	fmt.Println("looking at the server; last at", last)
	return nil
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
	return watch.Run(ctx, watch.Options{
		Config:    cfg,
		Client:    view.NewClient(p.filter),
		Outbox:    box,
		StatePath: filepath.Join(p.data, "state.json"),
		Beacon:    id,
		Log:       os.Stderr,
	})
}
