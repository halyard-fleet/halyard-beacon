// Package config reads beacon.yaml.
//
// Everything that is particular to one server or one project reaches Beacon
// through this file. Nothing of the kind is written into Beacon itself.
package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Config is what beacon.yaml says.
type Config struct {
	// Server names the machine Beacon stands on.
	Server string
	// Environment says what the server is for: prod, staging, dev.
	Environment string
	// ReportEvery is how often Beacon says what is running, changed or not.
	ReportEvery time.Duration
	// ServiceIDLabel is the label a project may give a service to say which
	// service it is, whatever it is called. See DefaultServiceIDLabel.
	ServiceIDLabel string
}

// DefaultReportEvery is used when beacon.yaml does not set report_every.
const DefaultReportEvery = 5 * time.Minute

// DefaultServiceIDLabel is the label read for a service's id when beacon.yaml
// does not name another. A service that carries it, with a UUID as its value,
// keeps its history when it or its project is renamed.
const DefaultServiceIDLabel = "service.id"

// Example is a beacon.yaml with everything that has to be in one.
const Example = `server: acme-prod-1
environment: prod`

// A server and an environment are names that travel, so they are kept plain.
var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

var labelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

// Load reads the file at path.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	cfg, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Parse reads the contents of a beacon.yaml.
func Parse(data []byte) (Config, error) {
	settings, err := read(data)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{ReportEvery: DefaultReportEvery, ServiceIDLabel: DefaultServiceIDLabel}
	for _, s := range settings {
		switch s.key {
		case "server":
			cfg.Server = s.value
		case "environment":
			cfg.Environment = s.value
		case "report_every":
			every, err := time.ParseDuration(s.value)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: report_every is a length of time such as 5m or 30s, not %q", s.line, s.value)
			}
			if every < 10*time.Second || every > 24*time.Hour {
				return Config{}, fmt.Errorf("line %d: report_every is between 10s and 24h, not %s", s.line, s.value)
			}
			cfg.ReportEvery = every
		case "service_id_label":
			if !labelRe.MatchString(s.value) {
				return Config{}, fmt.Errorf("line %d: service_id_label is a label's name, not %q", s.line, s.value)
			}
			// This is the one label the project chooses to let through the
			// filter. The ones Docker and Compose write are not for choosing:
			// some of them hold paths on the host.
			if strings.HasPrefix(s.value, "com.docker.") {
				return Config{}, fmt.Errorf("line %d: service_id_label is a label of your own; %q is written by Docker", s.line, s.value)
			}
			cfg.ServiceIDLabel = s.value
		default:
			return Config{}, fmt.Errorf("line %d: there is no setting called %q", s.line, s.key)
		}
	}
	for _, required := range []struct{ key, value string }{
		{"server", cfg.Server},
		{"environment", cfg.Environment},
	} {
		if required.value == "" {
			return Config{}, fmt.Errorf("%s is not set", required.key)
		}
		if !nameRe.MatchString(required.value) {
			return Config{}, fmt.Errorf("%s is %q: use letters, digits, dots, dashes and underscores, 64 at most", required.key, required.value)
		}
	}
	return cfg, nil
}
