package doctor_test

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"halyard/beacon/internal/cloudtest"
	"halyard/beacon/internal/dockertest"
	"halyard/beacon/internal/doctor"
	"halyard/beacon/internal/filter"
	"halyard/beacon/internal/out"
)

// The secret of every token here holds this, so that a test can look for it
// where it must never be.
const marker = "SECRET-MARKER"

// install is a server Beacon is set up to send from: a stand-in for Cloud
// behind TLS, a way out, a beacon.yaml and a token.
type install struct {
	options  doctor.Options
	dir      string
	receiver *cloudtest.Receiver
	way      *out.WayOut
	token    string
}

func newInstall(t *testing.T) *install {
	t.Helper()
	authority, err := cloudtest.NewAuthority()
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := authority.Certificate(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "cloud.test")
	if err != nil {
		t.Fatal(err)
	}
	i := &install{dir: t.TempDir(), receiver: &cloudtest.Receiver{Token: "beacon-1." + marker}}
	cloud := httptest.NewUnstartedServer(i.receiver)
	cloud.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	cloud.StartTLS()
	t.Cleanup(cloud.Close)

	i.way = out.New("cloud.test:443")
	i.way.ConnectTo = cloud.Listener.Addr().String()
	i.token = filepath.Join(i.dir, "token")
	write(t, i.token, "beacon-1."+marker+"\n")
	write(t, filepath.Join(i.dir, "ca.pem"), string(authority.PEM))
	data := filepath.Join(i.dir, "data")
	if err := os.Mkdir(data, 0o750); err != nil {
		t.Fatal(err)
	}
	i.options = doctor.Options{
		ConfigPath: write(t, filepath.Join(i.dir, "beacon.yaml"), "server: acme-prod-1\nenvironment: prod\n"+
			// The name is not one anybody can look up, so the file says where
			// it is reached, and the way out was started with the same.
			"cloud:\n  address: https://cloud.test\n  connect_to: "+i.way.ConnectTo+"\n  token_file: "+i.token+"\n  ca_file: "+filepath.Join(i.dir, "ca.pem")+"\n"),
		DataDir:      data,
		FilterSocket: dockertest.Socket(t, filter.New(dockertest.Socket(t, &dockertest.Docker{Containers: "[]"}))),
		OutSocket:    dockertest.Socket(t, i.way),
		Interfaces: func() ([]net.Interface, error) {
			return []net.Interface{{Name: "lo", Flags: net.FlagUp | net.FlagLoopback}}, nil
		},
	}
	return i
}

// sent writes down how Beacon's last attempt to send went.
func (i *install) sent(t *testing.T, status string) {
	t.Helper()
	write(t, filepath.Join(i.options.DataDir, "sending.json"), status)
}

func wire(t *testing.T, o doctor.Options) (string, int) {
	t.Helper()
	var said strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	problems := doctor.Wire(ctx, &said, o)
	t.Log("\n" + said.String())
	if strings.Contains(said.String(), marker) {
		t.Error("the token's secret is in what wire says")
	}
	return said.String(), problems
}

func check(t *testing.T, said string, wants ...string) {
	t.Helper()
	if strings.Contains(said, marker) {
		t.Error("the token's secret is in the report")
	}
	for _, want := range wants {
		if !strings.Contains(said, want) {
			t.Errorf("the report lacks:\n%s", want)
		}
	}
}

func TestSendingThatWorks(t *testing.T) {
	i := newInstall(t)
	i.sent(t, `{"attempt":"2026-03-04T10:20:01Z","kept":"2026-03-04T10:20:01Z","identity":"beacon-1"}`)

	said, problems := run(t, i.options)
	if problems != 0 {
		t.Errorf("%d problem(s), want none", problems)
	}
	check(t, said,
		"  ok    records go to https://cloud.test\n"+
			"        through the way out, which passes a connection to cloud.test:443 and to nothing else\n"+
			"        that address is reached at "+i.way.ConnectTo+", and no name is looked up\n"+
			"        its certificate has to be from the authority in "+filepath.Join(i.dir, "ca.pem")+"\n",
		"  ok    the token's file holds a token\n        Beacon sends as beacon-1: the part of the token before its first dot, which is not a secret\n",
		"  ok    the way out answers at "+i.options.OutSocket+", and refuses an address it was not given\n        it connects by itself\n",
		"  ok    Cloud kept what Beacon sent\n        last at 2026-03-04T10:20:01Z, as the sender beacon-1\n",
		"  ok    Beacon has no network of its own\n",
	)
	// The doctor asks nothing of Cloud.
	if i.receiver.Requests() != 0 {
		t.Error("the doctor made a request of Cloud")
	}
}

func TestWhatSendingLacksIsSaidWithWhatToDo(t *testing.T) {
	passesEverything := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", out.ServerName)
		w.WriteHeader(http.StatusOK)
	})
	for _, c := range []struct {
		name     string
		setUp    func(t *testing.T, i *install)
		problems int
		wants    []string
	}{
		{"no token", func(t *testing.T, i *install) { os.Remove(i.token) }, 1, []string{
			"  FAIL  the token: the file cannot be read\n",
			"        write the token Cloud made for this server into that file",
		}},
		{"a file that holds no token", func(t *testing.T, i *install) { write(t, i.token, marker+" and no dot\n") }, 1, []string{
			"  FAIL  the token: the file does not hold a token\n",
		}},
		{"no way out", func(t *testing.T, i *install) { i.options.OutSocket = filepath.Join(i.dir, "nothing.sock") }, 1, []string{
			"  FAIL  the way out: nothing answers at ",
			"docker compose -f deploy/compose.yaml logs out",
		}},
		{"a way out started with another beacon.yaml", func(t *testing.T, i *install) {
			i.options.OutSocket = dockertest.Socket(t, out.New("old.test:443"))
		}, 1, []string{
			"  FAIL  the way out passes another address than beacon.yaml names now\n",
			"        from a checkout of Beacon: make restart\n",
		}},
		{"a way out started with no Cloud named", func(t *testing.T, i *install) {
			i.options.OutSocket = dockertest.Socket(t, out.New(""))
		}, 1, []string{
			"  FAIL  the way out was started when beacon.yaml named no Cloud, and passes nothing\n",
		}},
		{"something that passes every address", func(t *testing.T, i *install) {
			i.options.OutSocket = dockertest.Socket(t, passesEverything)
		}, 1, []string{
			"  FAIL  the way out passed an address it was not given\n",
		}},
		{"a way out that leaves through a proxy", func(t *testing.T, i *install) {
			i.way.Proxy = "proxy.test:3128"
		}, 0, []string{
			"and refuses an address it was not given\n        it leaves through the proxy at proxy.test:3128\n",
		}},
		{"a network of Beacon's own", func(t *testing.T, i *install) {
			i.options.Interfaces = func() ([]net.Interface, error) {
				return []net.Interface{{Name: "lo", Flags: net.FlagUp | net.FlagLoopback}, {Name: "eth0", Flags: net.FlagUp}, {Name: "eth1"}}, nil
			}
		}, 1, []string{
			"  FAIL  Beacon has a network of its own: eth0\n",
		}},
		{"nothing sent yet", func(t *testing.T, i *install) {}, 0, []string{
			"  warn  Beacon has not tried to send yet\n",
		}},
		{"a token Cloud refused", func(t *testing.T, i *install) {
			i.sent(t, `{"attempt":"2026-03-04T10:25:00Z","kept":"2026-03-01T08:00:00Z","identity":"beacon-1","since":"2026-03-04T09:00:00Z",
			  "problem":{"step":"the token","words":"refused","code":"token-refused","lasting":true}}`)
		}, 1, []string{
			"  FAIL  sending does not work: the token: refused\n" +
				"        at the last attempt, 2026-03-04T10:25:00Z; like this since 2026-03-04T09:00:00Z\n" +
				"        Cloud last kept what was sent at 2026-03-01T08:00:00Z\n" +
				"        the records wait, and go when it works again\n" +
				"        Cloud does not know this token: make a new one there for this server and write it into ",
			"        Beacon reads the file for every request, so nothing has to be started again\n",
		}},
		{"Cloud out of reach", func(t *testing.T, i *install) {
			i.sent(t, `{"attempt":"2026-03-04T10:25:00Z","identity":"beacon-1","since":"2026-03-04T09:00:00Z",
			  "problem":{"step":"the way out","words":"it refused: no answer at the address","code":"no-answer"}}`)
		}, 0, []string{
			"  warn  sending does not work: the way out: it refused: no answer at the address\n",
			"        check that cloud.test:443 can be reached from this server",
		}},
		{"a certificate from another authority", func(t *testing.T, i *install) {
			i.sent(t, `{"attempt":"2026-03-04T10:25:00Z","identity":"beacon-1","since":"2026-03-04T09:00:00Z",
			  "problem":{"step":"the certificate","words":"it is not from the authority Beacon was given (ca_file)","code":"certificate-authority","lasting":true}}`)
		}, 1, []string{
			"  FAIL  sending does not work: the certificate: it is not from the authority Beacon was given (ca_file)\n",
			"        cloud.ca_file names the one authority Beacon accepts: check that Cloud's certificate is from it\n",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := newInstall(t)
			c.setUp(t, i)
			said, problems := run(t, i.options)
			if problems != c.problems {
				t.Errorf("%d problem(s), want %d", problems, c.problems)
			}
			check(t, said, c.wants...)
			if i.receiver.Requests() != 0 {
				t.Error("the doctor made a request of Cloud")
			}
		})
	}
}

func TestWireTriesThePathNow(t *testing.T) {
	i := newInstall(t)
	said, problems := wire(t, i.options)
	if problems != 0 {
		t.Errorf("%d problem(s), want none", problems)
	}
	check(t, said,
		"Halyard Beacon wire\n",
		"  ok    records go to https://cloud.test\n",
		"  ok    the token's file holds a token\n",
		"  ok    the way out answers at "+i.options.OutSocket+", and refuses an address it was not given\n",
		"  ok    Beacon has no network of its own\n",
		"  ok    Cloud answers at cloud.test:443, with a certificate for cloud.test\n",
		"  ok    Cloud accepts the token, and knows this sender as beacon-1\n",
		"\nRecords can be sent.\n",
	)
	if i.receiver.Requests() != 1 || len(i.receiver.Lines()) != 0 {
		t.Errorf("wire made %d request(s) and wrote %d line(s); want one request and nothing written", i.receiver.Requests(), len(i.receiver.Lines()))
	}
}

func TestWireSaysAtWhichStepItStops(t *testing.T) {
	for _, c := range []struct {
		name  string
		setUp func(t *testing.T, i *install)
		wants []string
	}{
		{"no Cloud named", func(t *testing.T, i *install) {
			write(t, i.options.ConfigPath, "server: acme-prod-1\nenvironment: prod\n")
		}, []string{"  FAIL  beacon.yaml names no Cloud, so there is nothing to try\n"}},
		{"a beacon.yaml that does not load", func(t *testing.T, i *install) {
			write(t, i.options.ConfigPath, "server: acme-prod-1\nenvironment: prod\ncloud:\n  address: http://cloud.test\n")
		}, []string{"  FAIL  configuration does not load\n", "cloud.address starts with https://: records are sent over TLS and no other way"}},
		{"no way out", func(t *testing.T, i *install) {
			i.options.OutSocket = filepath.Join(i.dir, "nothing.sock")
		}, []string{"  FAIL  the way out: nothing answers at ", "  warn  Cloud was not asked: what is above comes first\n"}},
		{"no token", func(t *testing.T, i *install) { os.Remove(i.token) },
			[]string{"  FAIL  the token: the file cannot be read\n", "  warn  Cloud was not asked: what is above comes first\n"}},
		{"a token Cloud does not know", func(t *testing.T, i *install) { write(t, i.token, "beacon-1."+marker+"-old\n") },
			[]string{"  FAIL  the token: refused\n", "        Cloud does not know this token: make a new one there"}},
		{"nothing at the address", func(t *testing.T, i *install) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			listener.Close()
			config, _ := os.ReadFile(i.options.ConfigPath)
			write(t, i.options.ConfigPath, strings.Replace(string(config), i.way.ConnectTo, listener.Addr().String(), 1))
			i.way.ConnectTo = listener.Addr().String()
		}, []string{"  FAIL  the way out: it refused: no answer at the address\n", "        check that cloud.test:443 can be reached from this server"}},
		{"a certificate for another name", func(t *testing.T, i *install) {
			config, _ := os.ReadFile(i.options.ConfigPath)
			write(t, i.options.ConfigPath, strings.Replace(string(config), "https://cloud.test", "https://other.test", 1))
			i.way.Passes = "other.test:443"
		}, []string{"  FAIL  the certificate: it is for another name\n", "        check the name in cloud.address"}},
		{"an authority Beacon was not given", func(t *testing.T, i *install) {
			other, _ := cloudtest.NewAuthority()
			write(t, filepath.Join(i.dir, "ca.pem"), string(other.PEM))
		}, []string{"  FAIL  the certificate: it is not from the authority Beacon was given (ca_file)\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := newInstall(t)
			c.setUp(t, i)
			said, problems := wire(t, i.options)
			if problems == 0 || strings.Contains(said, "Records can be sent.") {
				t.Errorf("%d problem(s), and wire does not say that it stopped", problems)
			}
			check(t, said, c.wants...)
			if got := i.receiver.Requests(); got != 0 {
				t.Errorf("%d request(s) reached Cloud with a token it knows", got)
			}
			if len(i.receiver.Lines()) != 0 {
				t.Error("wire wrote something in Cloud")
			}
		})
	}
}

// A Cloud that answers for another sender than the token's: what answers is
// not the Cloud this token is from.
func TestWireComparesTheIdentityInTheAnswer(t *testing.T) {
	i := newInstall(t)
	said, problems := func() (string, int) {
		authority, _ := cloudtest.NewAuthority()
		certificate, _ := authority.Certificate(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "cloud.test")
		other := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"sender":"beacon-9","kept":0}`))
		}))
		other.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
		other.StartTLS()
		t.Cleanup(other.Close)
		write(t, filepath.Join(i.dir, "ca.pem"), string(authority.PEM))
		config, _ := os.ReadFile(i.options.ConfigPath)
		write(t, i.options.ConfigPath, strings.Replace(string(config), i.way.ConnectTo, other.Listener.Addr().String(), 1))
		i.way.ConnectTo = other.Listener.Addr().String()
		return wire(t, i.options)
	}()
	if problems != 1 {
		t.Errorf("%d problem(s), want 1", problems)
	}
	check(t, said,
		"  FAIL  the identity: the answer carries beacon-9, and the token's is beacon-1\n",
		"        what answers at cloud.address is not the Cloud this token is from",
	)
}
