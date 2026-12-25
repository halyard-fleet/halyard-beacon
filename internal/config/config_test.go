package config

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	got, err := Parse([]byte(`# Halyard Beacon
---
server: acme-prod-1      # the machine
environment: "prod"

report_every: '30s'
service_id_label: com.example.service-id
`))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{Server: "acme-prod-1", Environment: "prod", ReportEvery: 30 * time.Second, ServiceIDLabel: "com.example.service-id"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestTheExampleIsEnough(t *testing.T) {
	got, err := Parse([]byte(Example))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{Server: "acme-prod-1", Environment: "prod", ReportEvery: DefaultReportEvery, ServiceIDLabel: "service.id"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// The example file is what people copy. It has to load as it is, and with the
// settings it shows in comments put to use.
func TestTheExampleFileLoads(t *testing.T) {
	data, err := os.ReadFile("../../beacon.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(data); err != nil {
		t.Errorf("as it is: %v", err)
	}
	// A setting in a comment is "# key: value", or "# key:" with entries or
	// settings of its own under it, further in.
	commented := regexp.MustCompile(`^# ( *[a-z_]+:( \S+)?| *- \S+)$`)
	cloud := Cloud{
		Address: "https://cloud.example.org", Host: "cloud.example.org", HostPort: "cloud.example.org:443",
		ConnectTo: "203.0.113.7:443", TokenFile: "/etc/halyard-beacon/cloud/token", CAFile: "/etc/halyard-beacon/cloud/ca.pem",
	}
	for _, c := range []struct {
		without string
		want    Config
	}{
		{"report_only", Config{Server: "acme-prod-1", Environment: "prod", ReportEvery: 5 * time.Minute, ServiceIDLabel: "service.id",
			LeaveOut: []string{"n8n", "shop/worker"}, Cloud: cloud}},
		{"leave_out", Config{Server: "acme-prod-1", Environment: "prod", ReportEvery: 5 * time.Minute, ServiceIDLabel: "service.id",
			ReportOnly: []string{"shop"}, Cloud: cloud}},
	} {
		var lines []string
		skipping := false
		for _, line := range strings.Split(string(data), "\n") {
			if commented.MatchString(line) {
				if !strings.HasPrefix(line, "#   - ") {
					skipping = strings.HasPrefix(line, "# "+c.without+":")
				}
				if !skipping {
					line = strings.TrimPrefix(line, "# ")
				}
			}
			lines = append(lines, line)
		}
		got, err := Parse([]byte(strings.Join(lines, "\n")))
		if err != nil {
			t.Errorf("with every setting but %s put to use: %v", c.without, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("with every setting but %s put to use:\ngot  %+v\nwant %+v", c.without, got, c.want)
		}
	}
}

func TestWhereCloudIs(t *testing.T) {
	const head = "server: a\nenvironment: b\n"
	if cfg, err := Parse([]byte(head)); err != nil || cfg.Cloud.Sends() || cfg.Cloud != (Cloud{}) {
		t.Errorf("with no cloud named: %+v, %v", cfg.Cloud, err)
	}
	for _, c := range []struct {
		address, host, hostPort string
	}{
		{"https://cloud.example.org", "cloud.example.org", "cloud.example.org:443"},
		{"https://cloud.example.org/", "cloud.example.org", "cloud.example.org:443"},
		{"https://Cloud.Example.ORG:8443", "cloud.example.org", "cloud.example.org:8443"},
		{"https://203.0.113.7:8443", "203.0.113.7", "203.0.113.7:8443"},
		{"https://[2001:db8::7]", "2001:db8::7", "[2001:db8::7]:443"},
		{"https://records.internal", "records.internal", "records.internal:443"},
	} {
		cfg, err := Parse([]byte(head + "cloud:\n  address: " + c.address + "\n"))
		if err != nil {
			t.Errorf("%s: %v", c.address, err)
			continue
		}
		want := Cloud{Address: c.address, Host: c.host, HostPort: c.hostPort, TokenFile: DefaultTokenFile}
		if cfg.Cloud != want || !cfg.Cloud.Sends() {
			t.Errorf("%s:\ngot  %+v\nwant %+v", c.address, cfg.Cloud, want)
		}
	}
}

// An address with a password in it is refused, and the password is not
// repeated in saying so.
func TestAnAddressWithAPasswordIsRefusedAndNotRepeated(t *testing.T) {
	_, err := Parse([]byte("server: a\nenvironment: b\ncloud:\n  address: https://beacon:hunter2@cloud.example.org\n"))
	if err == nil || !strings.Contains(err.Error(), "the token is given in a file of its own and never in the address") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the password is in the message: %v", err)
	}
}

func TestWhatToLeaveOut(t *testing.T) {
	const head = "server: a\nenvironment: b\n"
	for _, c := range []struct {
		name, file string
		leaveOut   []string
		reportOnly []string
	}{
		{"neither", head, nil, nil},
		{"a project and one service", head + "leave_out:\n  - n8n\n  - shop/worker\n", []string{"n8n", "shop/worker"}, nil},
		{"entries as far in as their key", head + "leave_out:\n- n8n\n- shop/worker\nreport_every: 30s\n", []string{"n8n", "shop/worker"}, nil},
		{"quotes, comments and empty lines", head + "leave_out:   # not ours\n  - 'n8n'\n\n  # the queue\n  - \"shop/worker\"   # for now\n", []string{"n8n", "shop/worker"}, nil},
		{"only some", head + "report_only:\n  - shop\n  - Tools_2.x/web-1\n", nil, []string{"shop", "Tools_2.x/web-1"}},
	} {
		got, err := Parse([]byte(c.file))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !reflect.DeepEqual(got.LeaveOut, c.leaveOut) || !reflect.DeepEqual(got.ReportOnly, c.reportOnly) {
			t.Errorf("%s: leaves out %q and reports only %q; want %q and %q", c.name, got.LeaveOut, got.ReportOnly, c.leaveOut, c.reportOnly)
		}
	}
}

func TestWhatIsWrongIsSaidWithItsLine(t *testing.T) {
	for _, c := range []struct{ name, file, want string }{
		{"nothing set", "", "server is not set"},
		{"no environment", "server: a", "environment is not set"},
		{"a misspelt setting", "server: a\nenviroment: prod", `line 2: there is no setting called "enviroment"`},
		{"a setting from a group that does not exist", "server: a\nenvironment: b\ncloud:\n  url: x", `line 4: there is no setting called "cloud.url"`},
		{"set twice", "server: a\nserver: b", "line 2: server is set twice"},
		{"a name with a space", "server: my server\nenvironment: prod", `server is "my server"`},
		{"not a length of time", "server: a\nenvironment: b\nreport_every: often", "line 3: report_every is a length of time"},
		{"too often", "server: a\nenvironment: b\nreport_every: 1s", "line 3: report_every is between 10s and 24h"},
		{"a part of a second", "server: a\nenvironment: b\nreport_every: 10500ms", "line 3: report_every is in whole seconds"},
		{"cloud without TLS", "server: a\nenvironment: b\ncloud:\n  address: http://cloud.example.org", "line 4: cloud.address starts with https://"},
		{"cloud with no scheme", "server: a\nenvironment: b\ncloud:\n  address: cloud.example.org", "line 4: cloud.address is where Halyard Cloud is"},
		{"cloud with a path", "server: a\nenvironment: b\ncloud:\n  address: https://cloud.example.org/v1/records", "nothing follows the name and the port"},
		{"cloud with a query", "server: a\nenvironment: b\ncloud:\n  address: https://cloud.example.org?token=x", "nothing follows the name and the port"},
		{"cloud with a user name", "server: a\nenvironment: b\ncloud:\n  address: https://beacon@cloud.example.org", "line 4: cloud.address carries a user name or a password"},
		{"cloud with a port that is none", "server: a\nenvironment: b\ncloud:\n  address: https://cloud.example.org:0", "line 4: cloud.address is where Halyard Cloud is"},
		{"cloud with no name", "server: a\nenvironment: b\ncloud:\n  address: https://:8443", "line 4: cloud.address is where Halyard Cloud is"},
		{"a name to connect to", "server: a\nenvironment: b\ncloud:\n  address: https://cloud.example.org\n  connect_to: tunnel:443", "line 5: cloud.connect_to is an IP address and a port"},
		{"an address to connect to with no port", "server: a\nenvironment: b\ncloud:\n  address: https://cloud.example.org\n  connect_to: 203.0.113.7", "line 5: cloud.connect_to is an IP address and a port"},
		{"a token file that is not a whole path", "server: a\nenvironment: b\ncloud:\n  address: https://cloud.example.org\n  token_file: token", "line 5: cloud.token_file is the whole path of a file"},
		{"the token itself in the file", "server: a\nenvironment: b\ncloud:\n  address: https://cloud.example.org\n  token: abc.def", "line 5: there is no setting called \"cloud.token\""},
		{"a proxy in the file", "server: a\nenvironment: b\ncloud:\n  address: https://cloud.example.org\n  proxy: http://proxy:3128", "line 5: there is no setting called \"cloud.proxy\""},
		{"an authority and no cloud", "server: a\nenvironment: b\ncloud:\n  ca_file: /etc/ca.pem", "cloud.address is not set"},
		{"cloud as one value", "server: a\nenvironment: b\ncloud: https://cloud.example.org", "line 3: there is no setting called \"cloud\""},
		{"a label that is not a name", "server: a\nenvironment: b\nservice_id_label: my id", "line 3: service_id_label is a label's name"},
		{"a label Docker writes", "server: a\nenvironment: b\nservice_id_label: com.docker.compose.project.working_dir", "line 3: service_id_label is a label of your own"},
		{"a list where one value belongs", "server:\n  - a", "line 2: server is one value, not a list"},
		{"one value where a list belongs", "server: a\nenvironment: b\nleave_out: n8n", "line 3: leave_out is a list: one name on a line"},
		{"a list in brackets", "server: a\nenvironment: b\nleave_out: [n8n, shop]", "line 3: a list in brackets is not read here"},
		{"both ways of leaving out", "server: a\nenvironment: b\nleave_out:\n  - n8n\nreport_only:\n  - shop", "leave_out and report_only are both set"},
		{"a pattern", "server: a\nenvironment: b\nleave_out:\n  - shop*", `line 4: leave_out takes a Compose project, or one service as "project/service"`},
		{"more than a service", "server: a\nenvironment: b\nreport_only:\n  - shop/api/1", "line 4: report_only takes a Compose project"},
		{"a project with no service after the slash", "server: a\nenvironment: b\nleave_out:\n  - shop/", "line 4: leave_out takes a Compose project"},
		{"a name twice", "server: a\nenvironment: b\nleave_out:\n  - n8n\n  - shop\n  - n8n", `line 6: leave_out names "n8n" twice`},
		{"a list of an unknown setting", "server: a\nenvironment: b\nleave_uot:\n  - n8n", `line 4: there is no setting called "leave_uot"`},
		{"a list entry with nothing in it", "server: a\nenvironment: b\nleave_out:\n  -", "line 4: a list entry with nothing in it"},
		{"a list inside a list", "server: a\nenvironment: b\nleave_out:\n  - - n8n", "line 4: a list inside a list is not read here"},
		{"a list of settings", "server: a\nenvironment: b\nleave_out:\n  - project: n8n", "line 4: a list entry is one value here"},
		{"a list entry under nothing", "- n8n\nserver: a", "line 1: a list entry with no setting above it"},
		{"a list entry after a value", "server: a\n- n8n", "line 2: a list entry with no setting above it"},
		{"list entries indented differently", "server: a\nenvironment: b\nleave_out:\n  - n8n\n    - shop", "line 5: indented differently"},
		{"a list entry further out than its key", "server: a\nenvironment: b\ngroup:\n  leave_out:\n- n8n", "line 4: leave_out has no value"},
		{"a setting in a list's indentation", "server: a\nleave_out:\n  - n8n\n  environment: b", "line 4: indented differently"},
		{"a tab", "server: a\n\tenvironment: b", "line 2: indent with spaces, not tabs"},
		{"a value over several lines", "server: |\n  a", `line 1: a value starting with "|"`},
		{"a flow map", "server: {a: b}", `line 1: a value starting with "{"`},
		{"no colon", "server", `line 1: expected "key: value"`},
		{"a quote left open", `server: "a`, "line 1: the double quote is not closed"},
		{"text after a quote", `server: "a" b`, "line 1: unexpected text after the closing quote"},
		{"a group with nothing in it", "server:\nenvironment: b", "line 1: server has no value"},
		{"a group at the end with nothing in it", "environment: b\nserver:", "line 2: server has no value"},
		{"indented for no reason", "server: a\n  environment: b", "line 2: indented differently"},
	} {
		_, err := Parse([]byte(c.file))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}
}

func TestRead(t *testing.T) {
	got, err := read([]byte(`a: 1
group:   # a comment
    b: "two # not a comment"   # a comment
    inner:
      c: 'it''s'
      d: "say \"hi\" \\"
    e: plain text # a comment
    names:
    - one   # a comment
    - 'two: 2'
f: http://example.test:8080/x#y
last:
  - x
  - "y # not a comment"
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []setting{
		{"a", "1", 1, false},
		{"group.b", "two # not a comment", 3, false},
		{"group.inner.c", "it's", 5, false},
		{"group.inner.d", `say "hi" \`, 6, false},
		{"group.e", "plain text", 7, false},
		{"group.names", "one", 9, true},
		{"group.names", "two: 2", 10, true},
		{"f", "http://example.test:8080/x#y", 11, false},
		{"last", "x", 13, true},
		{"last", "y # not a comment", 14, true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}
