package send

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"halyard/beacon/internal/config"
	"halyard/beacon/internal/outbox"
)

// Options are what Run works with.
type Options struct {
	// Cloud says where the records go.
	Cloud config.Cloud
	// Outbox holds the records.
	Outbox *outbox.Outbox
	// Socket is the socket the way out listens on.
	Socket string
	// StatusPath is the file the last attempt is written down in, for the
	// health check and the doctor to read.
	StatusPath string
	// Log gets a line when sending starts to work or stops working, and not
	// one for every request.
	Log io.Writer

	// WaitFirst, WaitMost and LookEvery take the place of the constants of
	// those names where a test sets them.
	WaitFirst, WaitMost, LookEvery time.Duration
}

// LookEvery is how often, while Beacon waits after an attempt that failed, it
// looks whether the files it sends with were changed.
const LookEvery = 5 * time.Second

// Status is how the last attempt to send ended.
type Status struct {
	// Attempt is when it was made.
	Attempt time.Time `json:"attempt"`
	// Kept is the last time Cloud kept what was sent, if it ever did.
	Kept *time.Time `json:"kept,omitempty"`
	// Identity is the identity Beacon sent as.
	Identity string `json:"identity,omitempty"`
	// Problem is what went wrong at the last attempt, and Since when that
	// began. Both are absent when it went well.
	Problem *Problem   `json:"problem,omitempty"`
	Since   *time.Time `json:"since,omitempty"`
}

// LoadStatus reads how the last attempt ended. It reports false when Beacon
// has made none yet.
func LoadStatus(path string) (Status, bool, error) {
	var status Status
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return status, false, nil
	}
	if err != nil {
		return status, false, err
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return status, false, fmt.Errorf("%s cannot be read: %w", path, err)
	}
	return status, true, nil
}

// Run sends what is in the outbox until ctx ends, and what is put there
// afterwards as it comes. It needs no looking after. Whatever goes wrong,
// the records stay where they are and the same lines go again, after a wait
// that grows up to a limit and never past it: nothing makes Beacon stop
// trying, so a problem that is mended is over without anybody touching
// Beacon.
//
// A wait after a failure ends early when the token's file or the authority's
// is changed: whoever just mended one of them sees at once whether it worked.
func Run(ctx context.Context, o Options) {
	if o.WaitFirst == 0 {
		o.WaitFirst, o.WaitMost = WaitFirst, WaitMost
	}
	if o.LookEvery == 0 {
		o.LookEvery = LookEvery
	}
	status, _, _ := LoadStatus(o.StatusPath)
	s := &sender{Options: o, status: status}

	wait := time.Duration(0)
	for ctx.Err() == nil {
		batch, err := o.Outbox.Next(BatchBytes)
		if err != nil {
			s.log("the records that wait cannot be read: %v", err)
			wait = s.longer(wait)
			sleep(ctx, wait)
			continue
		}
		if batch.Lines == 0 {
			select {
			case <-ctx.Done():
			case <-o.Outbox.Appended():
			case <-time.After(time.Minute):
			}
			continue
		}

		with := s.files()
		outcome := Send(ctx, o.Cloud, o.Socket, batch.Body, batch.Lines)
		if ctx.Err() != nil {
			return // stopped in the middle: it says nothing about sending
		}
		s.note(outcome, batch.Lines)
		switch {
		case outcome.Kept:
			if err := o.Outbox.Forget(batch.End); err != nil {
				s.log("what was sent could not be written down as sent, and goes again: %v", err)
			}
			wait = 0
			continue
		case outcome.Wait > 0:
			// Cloud said how long, and is not asked again before.
			sleep(ctx, outcome.Wait)
			continue
		case outcome.Problem != nil && outcome.Problem.Code == TokenRefused:
			// Slowly: Cloud knows this token is wrong, and asking often
			// changes nothing. Another token is another matter.
			wait = o.WaitMost
		default:
			wait = s.longer(wait)
		}
		s.waitWith(ctx, wait, with)
	}
}

// files is a digest of the files Beacon sends with, the token's and the
// authority's, as they are now. It is held in memory and written nowhere.
func (s *sender) files() [sha256.Size]byte {
	digest := sha256.New()
	for _, path := range []string{s.Cloud.TokenFile, s.Cloud.CAFile} {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			data = []byte("unreadable")
		}
		fmt.Fprintf(digest, "%d:", len(data))
		digest.Write(data)
	}
	return [sha256.Size]byte(digest.Sum(nil))
}

// waitWith waits for d, or until the files Beacon sends with are other than
// they were at the attempt that failed.
func (s *sender) waitWith(ctx context.Context, d time.Duration, with [sha256.Size]byte) {
	until := time.Now().Add(d)
	for ctx.Err() == nil {
		left := time.Until(until)
		if left <= 0 || s.files() != with {
			return
		}
		sleep(ctx, min(left, s.LookEvery))
	}
}

type sender struct {
	Options
	status Status
}

func (s *sender) longer(wait time.Duration) time.Duration {
	if wait == 0 {
		return s.WaitFirst
	}
	return min(wait*2, s.WaitMost)
}

// note writes down how an attempt ended, and says so in the log when it is
// not how the one before ended.
func (s *sender) note(outcome Outcome, lines int) {
	now := time.Now().UTC()
	before := s.status
	s.status.Attempt = now
	if outcome.Identity != "" {
		s.status.Identity = outcome.Identity
	}
	switch {
	case outcome.Kept:
		s.status.Kept, s.status.Problem, s.status.Since = &now, nil, nil
		if before.Kept == nil || before.Problem != nil || before.Identity != s.status.Identity {
			s.log("Cloud keeps what Beacon sends, as the sender %s", s.status.Identity)
		}
	default:
		s.status.Problem = outcome.Problem
		if before.Problem == nil || before.Since == nil {
			s.status.Since = &now
		}
		if before.Problem == nil || *before.Problem != *outcome.Problem {
			s.log("sending does not work, and what waits is kept until it does: %s", outcome.Problem)
		}
	}
	data, err := json.Marshal(s.status)
	if err == nil {
		err = outbox.WriteFile(s.StatusPath, data)
	}
	if err != nil {
		s.log("how sending went could not be written down: %v", err)
	}
}

func (s *sender) log(format string, args ...any) {
	fmt.Fprintf(s.Log, "%s %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
