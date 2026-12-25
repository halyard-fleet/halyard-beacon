// Package view is what Halyard Beacon may see of a server: the few fields the
// filter lets through, and nothing else. The filter writes these types and
// Beacon reads them, so neither side can ask for or hand over more than is
// written here.
package view

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// ServerName is sent by the filter with every answer, so that a caller can
// tell the filter from the Docker socket itself.
const ServerName = "halyard-beacon-filter"

// HeaderLeavesOut is sent by the filter with the container list when
// beacon.yaml tells it to keep part of the server back. Its value is the
// setting's [Mark].
const HeaderLeavesOut = "Halyard-Leaves-Out"

// Mark stands for what beacon.yaml says to keep back: the names in leave_out,
// or the names in report_only. It is empty when there are none, the same for
// the same names in any order, and another for other names.
//
// It is made from those names and from nothing on the server. So it tells
// Beacon that part of the server is left out, and when the setting changes,
// while saying nothing about that part: not whether anything there runs, nor
// when that changes.
func Mark(leaveOut, reportOnly []string) string {
	if len(leaveOut) == 0 && len(reportOnly) == 0 {
		return ""
	}
	sum := sha256.New()
	for _, setting := range []struct {
		name  string
		names []string
	}{{"leave_out", leaveOut}, {"report_only", reportOnly}} {
		names := append([]string(nil), setting.names...)
		sort.Strings(names)
		for _, name := range names {
			sum.Write([]byte(setting.name + " " + name + "\n"))
		}
	}
	return hex.EncodeToString(sum.Sum(nil))[:16]
}

// The labels that pass the filter. Compose writes the first three on every
// container it starts. The last two are the standard OCI image labels, which
// a container inherits from its image.
const (
	LabelComposeProject = "com.docker.compose.project"
	LabelComposeService = "com.docker.compose.service"
	LabelComposeOneOff  = "com.docker.compose.oneoff"
	LabelRevision       = "org.opencontainers.image.revision"
	LabelSource         = "org.opencontainers.image.source"
)

// Labels lists every label that passes the filter. Any other label is dropped
// there: Compose alone writes host paths into labels, and a project may have
// put anything in its own.
var Labels = []string{
	LabelComposeProject,
	LabelComposeService,
	LabelComposeOneOff,
	LabelRevision,
	LabelSource,
}

// Health of a container, as Docker's own health check reports it. Empty means
// the container has no health check.
const (
	HealthHealthy   = "healthy"
	HealthUnhealthy = "unhealthy"
	HealthStarting  = "starting"
)

// Container is one container on the server.
type Container struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	ImageID string `json:"image_id"`
	// State is Docker's: running, exited, created, restarting, paused, dead.
	State  string `json:"state"`
	Health string `json:"health,omitempty"`
	// ExitCode is set for a container that has exited.
	ExitCode *int `json:"exit_code,omitempty"`
	// Created is when the container was created, in seconds since 1970.
	Created int64             `json:"created"`
	Labels  map[string]string `json:"labels,omitempty"`
	// ServiceID is the id the project gave the container's service, read
	// from the one label the filter was told to read it from. It is always a
	// UUID in lower case. ServiceIDRefused says the label is there and its
	// value is not a UUID, and so did not pass.
	ServiceID        string `json:"service_id,omitempty"`
	ServiceIDRefused bool   `json:"service_id_refused,omitempty"`
	// SourceHeldCredentials says the image's source label had a user name or
	// a password in its address, which did not pass.
	SourceHeldCredentials bool `json:"source_held_credentials,omitempty"`
}

// What an Event says happened.
const (
	ActionStart  = "start"
	ActionDie    = "die"
	ActionHealth = "health"
)

// Event is one thing that happened to a container.
type Event struct {
	// Time is when Docker saw it, in seconds since 1970; TimeNano is the same
	// moment in nanoseconds.
	Time     int64  `json:"time"`
	TimeNano int64  `json:"time_nano"`
	Action   string `json:"action"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Image    string `json:"image"`
	// Health is set when Action is ActionHealth.
	Health string `json:"health,omitempty"`
	// ExitCode is set when Action is ActionDie.
	ExitCode *int              `json:"exit_code,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	// ServiceID is as in Container.
	ServiceID string `json:"service_id,omitempty"`
}

// Service names the service a container belongs to, as "project/service".
// It reports false for a container Beacon does not follow: one that belongs to
// no Compose service, or one started by `docker compose run`.
func Service(labels map[string]string) (string, bool) {
	project, service := labels[LabelComposeProject], labels[LabelComposeService]
	if project == "" || service == "" {
		return "", false
	}
	if strings.EqualFold(labels[LabelComposeOneOff], "true") {
		return "", false
	}
	return project + "/" + service, true
}

// Service names the service the container belongs to. See [Service].
func (c Container) Service() (string, bool) { return Service(c.Labels) }

// Service names the service the event is about. See [Service].
func (e Event) Service() (string, bool) { return Service(e.Labels) }
