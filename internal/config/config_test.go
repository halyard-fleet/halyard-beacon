package config

import (
	"reflect"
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
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestTheExampleIsEnough(t *testing.T) {
	got, err := Parse([]byte(Example))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{Server: "acme-prod-1", Environment: "prod", ReportEvery: DefaultReportEvery, ServiceIDLabel: "service.id"}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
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
		{"a label that is not a name", "server: a\nenvironment: b\nservice_id_label: my id", "line 3: service_id_label is a label's name"},
		{"a label Docker writes", "server: a\nenvironment: b\nservice_id_label: com.docker.compose.project.working_dir", "line 3: service_id_label is a label of your own"},
		{"a list", "server:\n  - a", "line 2: lists are not read here"},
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
f: http://example.test:8080/x#y
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []setting{
		{"a", "1", 1},
		{"group.b", "two # not a comment", 3},
		{"group.inner.c", "it's", 5},
		{"group.inner.d", `say "hi" \`, 6},
		{"group.e", "plain text", 7},
		{"f", "http://example.test:8080/x#y", 8},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}
