// Package config reads beacon.yaml.
//
// Everything that is particular to one server or one project reaches Beacon
// through this file. Nothing of the kind is written into Beacon itself.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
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
	// LeaveOut names what on the server Beacon is not shown. ReportOnly, when
	// it is set, names what alone Beacon is shown. A name is a Compose
	// project, or one service of one as "project/service", written as it is:
	// there are no patterns. A file sets one of the two or neither. The
	// filter is what keeps things back; see package filter.
	LeaveOut   []string
	ReportOnly []string
	// Cloud says where the records go. A file without it is a Beacon that
	// keeps its records and sends none.
	Cloud Cloud
}

// Cloud is the "cloud:" group of beacon.yaml.
type Cloud struct {
	// Address is where Halyard Cloud is, as written: https, a name and, where
	// it is not 443, a port. Empty when the file names none.
	Address string
	// Host is the name in the address, which the certificate must be for, and
	// HostPort the name with its port: what the way out is asked for, and the
	// one thing it passes.
	Host     string
	HostPort string
	// ConnectTo, when set, is an IP and a port the way out connects to in
	// place of looking the name up. The name is then for the certificate only.
	ConnectTo string
	// TokenFile holds the token Cloud gave this Beacon; see DefaultTokenFile.
	TokenFile string
	// CAFile, when set, holds the one authority whose certificates are
	// accepted. Without it the authorities Beacon's image carries are.
	CAFile string
}

// Sends reports whether beacon.yaml names a Cloud to send to.
func (c Cloud) Sends() bool { return c.Address != "" }

// DefaultTokenFile is where the token is read from when beacon.yaml does not
// say. It sits in a directory of its own, because that directory, and not the
// file, is what an install gives to Beacon's container: a file given alone
// stays the old one when it is replaced.
const DefaultTokenFile = "/etc/halyard-beacon/cloud/token"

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

// A Compose project, or one of its services as "project/service".
var projectOrServiceRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)?$`)

// isList says, for every setting there is, whether it is a list.
var isList = map[string]bool{
	"server":           false,
	"environment":      false,
	"report_every":     false,
	"service_id_label": false,
	"leave_out":        true,
	"report_only":      true,
	"cloud.address":    false,
	"cloud.connect_to": false,
	"cloud.token_file": false,
	"cloud.ca_file":    false,
}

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
		list, known := isList[s.key]
		switch {
		case !known:
			return Config{}, fmt.Errorf("line %d: there is no setting called %q", s.line, s.key)
		case list && !s.item:
			return Config{}, fmt.Errorf("line %d: %s is a list: one name on a line, each after \"- \"", s.line, s.key)
		case !list && s.item:
			return Config{}, fmt.Errorf("line %d: %s is one value, not a list", s.line, s.key)
		}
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
			// A running record says it in seconds.
			if every%time.Second != 0 {
				return Config{}, fmt.Errorf("line %d: report_every is in whole seconds, not %s", s.line, s.value)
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
		case "leave_out", "report_only":
			names := &cfg.LeaveOut
			if s.key == "report_only" {
				names = &cfg.ReportOnly
			}
			if !projectOrServiceRe.MatchString(s.value) {
				return Config{}, fmt.Errorf("line %d: %s takes a Compose project, or one service as \"project/service\", written as it is and with no pattern; not %q", s.line, s.key, s.value)
			}
			for _, named := range *names {
				if named == s.value {
					return Config{}, fmt.Errorf("line %d: %s names %q twice", s.line, s.key, s.value)
				}
			}
			*names = append(*names, s.value)
		case "cloud.address":
			host, hostPort, err := cloudAddress(s.value)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: cloud.address %w", s.line, err)
			}
			cfg.Cloud.Address, cfg.Cloud.Host, cfg.Cloud.HostPort = s.value, host, hostPort
		case "cloud.connect_to":
			at, err := netip.ParseAddrPort(s.value)
			if err != nil || at.Port() == 0 {
				return Config{}, fmt.Errorf("line %d: cloud.connect_to is an IP address and a port, such as 203.0.113.7:443, not %q; a name goes in cloud.address", s.line, s.value)
			}
			cfg.Cloud.ConnectTo = at.String()
		case "cloud.token_file", "cloud.ca_file":
			if !strings.HasPrefix(s.value, "/") {
				return Config{}, fmt.Errorf("line %d: %s is the whole path of a file, starting with \"/\", not %q", s.line, s.key, s.value)
			}
			if s.key == "cloud.token_file" {
				cfg.Cloud.TokenFile = s.value
			} else {
				cfg.Cloud.CAFile = s.value
			}
		}
	}
	if !cfg.Cloud.Sends() {
		if cfg.Cloud != (Cloud{}) {
			return Config{}, fmt.Errorf("cloud.address is not set, and the other settings under cloud are for sending to it")
		}
	} else if cfg.Cloud.TokenFile == "" {
		cfg.Cloud.TokenFile = DefaultTokenFile
	}
	if len(cfg.LeaveOut) > 0 && len(cfg.ReportOnly) > 0 {
		return Config{}, fmt.Errorf("leave_out and report_only are both set: a beacon.yaml has one or the other")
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

// cloudAddress reads where Cloud is. It returns the name, and the name with
// its port.
func cloudAddress(value string) (host, hostPort string, err error) {
	const shape = "is where Halyard Cloud is: https, a name and, where it is not 443, a port, such as https://cloud.example.org"
	u, parseErr := url.Parse(value)
	switch {
	case parseErr != nil || u.Host == "":
		return "", "", fmt.Errorf("%s", shape)
	case u.Scheme != "https":
		return "", "", fmt.Errorf("starts with https://: records are sent over TLS and no other way")
	case u.User != nil:
		// Never shown: what is before the "@" may be a password.
		return "", "", fmt.Errorf("carries a user name or a password; the token is given in a file of its own and never in the address")
	case (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "":
		return "", "", fmt.Errorf("%s; nothing follows the name and the port", shape)
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = "443"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || host == "" {
		return "", "", fmt.Errorf("%s", shape)
	}
	return host, net.JoinHostPort(host, port), nil
}
