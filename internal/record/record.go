// Package record is what Beacon says about a server.
//
// A record states a fact and passes no judgement. "deployed" means a service
// started running another version, not that the deployment went well; whether
// it did is for whoever reads the records to work out. No record holds text
// from inside a container.
package record

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// Format is the version of the record format this Beacon writes: the fields
// there are and what they mean. It is on every record, because a Beacon can
// send what an older Beacon wrote and kept. It goes up when a field changes
// its meaning or is taken away, not when one is added.
const Format = 1

// The kinds of record.
const (
	// KindRunning says what is on the server. It is sent at a steady interval,
	// changed or not, so that silence is never read as a quiet server.
	KindRunning = "running"
	// KindDeployed says a service started running another version.
	KindDeployed = "deployed"
	// KindRecreated says a service got a new container on the version it
	// already ran, which is what a change of its configuration looks like.
	KindRecreated = "recreated"
	// KindRestarted says a container that had ended started again.
	KindRestarted = "restarted"
	// KindExited says a container ended.
	KindExited = "exited"
	// KindHealthy and KindUnhealthy say a container's health check changed
	// its answer.
	KindHealthy   = "healthy"
	KindUnhealthy = "unhealthy"
	// KindGap says Beacon was not watching from one time to another. What
	// happened in between is in no record, or in one marked inferred.
	KindGap = "gap"
	// KindLost says Beacon dropped records it could not send in time, to keep
	// the server's disk from filling: how many, and from when to when.
	KindLost = "lost"
)

// Version is what a service runs.
type Version struct {
	// Image is the image as the container names it, tag included.
	Image string `json:"image"`
	// ImageID identifies the image's contents, whatever it is called.
	ImageID string `json:"image_id,omitempty"`
	// Revision is the commit the image was built from, as its
	// org.opencontainers.image.revision label says; Source is the repository,
	// from org.opencontainers.image.source.
	Revision string `json:"revision,omitempty"`
	Source   string `json:"source,omitempty"`
}

// Same reports whether two versions are the same image.
func (v Version) Same(other Version) bool {
	if v.ImageID != "" && other.ImageID != "" {
		return v.ImageID == other.ImageID
	}
	return v.Image == other.Image && v.Revision == other.Revision
}

// Record is one thing Beacon says.
type Record struct {
	// V is the version of the format the record was written in; see Format.
	V int `json:"v"`
	// ID is the record's own, so that one sent twice is one record.
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	Time        time.Time `json:"time"`
	Server      string    `json:"server"`
	Environment string    `json:"environment"`
	// Beacon is the id this Beacon gave itself the first time it ran. It
	// stays when the server is renamed.
	Beacon string `json:"beacon"`

	// Service is "project/service", and Container the container's id.
	// ServiceID is the id the project gave the service, where it gave one:
	// it stays when the service or its project is renamed.
	Service   string   `json:"service,omitempty"`
	ServiceID string   `json:"service_id,omitempty"`
	Container string   `json:"container,omitempty"`
	Version   *Version `json:"version,omitempty"`
	// Before is the version a deployed service ran until then. A service seen
	// for the first time has none.
	Before   *Version `json:"before,omitempty"`
	ExitCode *int     `json:"exit_code,omitempty"`
	// Inferred marks what Beacon did not see happen and worked out from the
	// container list afterwards. Its time is when Beacon noticed.
	Inferred bool `json:"inferred,omitempty"`

	// Services is what a running record lists.
	Services []Running `json:"services,omitempty"`
	// LeavesOut is on the running records of a Beacon whose beacon.yaml says
	// to leave part of the server out, or to report only part of it. It says
	// that there is such a setting and never what it names, and it is the
	// same whatever is on the server.
	LeavesOut bool `json:"leaves_out,omitempty"`
	// ReportEvery is on a running record: how many seconds this Beacon lets
	// pass between two of them, so that a reader knows how long a silence is
	// too long.
	ReportEvery int `json:"report_every,omitempty"`
	// From is when a gap began; Time is when it ended. On a lost record From
	// and To are the times of the oldest and the newest record dropped, and
	// Records is how many there were.
	From    *time.Time `json:"from,omitempty"`
	To      *time.Time `json:"to,omitempty"`
	Records int        `json:"records,omitempty"`
}

// Running is one container in a running record.
type Running struct {
	Service   string  `json:"service"`
	ServiceID string  `json:"service_id,omitempty"`
	Container string  `json:"container"`
	Version   Version `json:"version"`
	// State is Docker's: running, exited, restarting, paused, dead.
	State    string `json:"state"`
	Health   string `json:"health,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
	// Since is when the container last started, where Beacon saw it start.
	Since *time.Time `json:"since,omitempty"`
}

// NewUUID returns a random UUID, for something that has to be told apart
// from everything else for good.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // as in NewID
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80 // version 4, RFC 4122
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// NewID returns an id for a record.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // the system has no randomness to give; nothing sensible is left to do
	}
	return hex.EncodeToString(b[:])
}
