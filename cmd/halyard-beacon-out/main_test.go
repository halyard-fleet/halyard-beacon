package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Go reads the proxy setting from the environment once in the life of a
// program, as the way out does when it starts. So each case below runs this
// test program again, as a program of its own with an environment of its
// own, and that run answers here and runs no test.
func TestMain(m *testing.M) {
	if os.Getenv("HALYARD_TEST_ASKS") != "" {
		proxy, user, err := proxyBehind(os.Getenv("HALYARD_TEST_PASSES"), os.Getenv("HALYARD_TEST_FILE"))
		if err != nil {
			fmt.Print("wrong|", err)
		} else {
			fmt.Print("right|", proxy, "|", user)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// The proxy behind the way out is the ordinary setting, read from the way
// out's own environment.
func TestTheProxyBehindIsTheOrdinarySetting(t *testing.T) {
	dir := t.TempDir()
	password := filepath.Join(dir, "proxy-password")
	if err := os.WriteFile(password, []byte("from-the-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "nothing")

	for _, c := range []struct {
		name               string
		https, no          string
		passes, file       string
		proxy, user, wrong string
	}{
		{name: "no setting", passes: "cloud.test:443", file: missing},
		{name: "a proxy", https: "http://proxy.test:3128", passes: "cloud.test:443", file: missing, proxy: "proxy.test:3128"},
		{name: "a proxy with no port", https: "http://proxy.test", passes: "cloud.test:443", file: missing, proxy: "proxy.test:80"},
		{name: "a proxy with no scheme", https: "proxy.test:3128", passes: "cloud.test:443", file: missing, proxy: "proxy.test:3128"},
		{name: "Cloud is among what goes round the proxy", https: "http://proxy.test:3128", no: "cloud.test", passes: "cloud.test:443", file: missing},
		{name: "another name goes round the proxy", https: "http://proxy.test:3128", no: "other.test", passes: "cloud.test:443", file: missing, proxy: "proxy.test:3128"},
		{name: "no Cloud named", https: "http://user:hunter2@proxy.test:3128", passes: "", file: missing},
		{name: "a user, and the password in its file", https: "http://beacon@proxy.test:3128", passes: "cloud.test:443", file: password, proxy: "proxy.test:3128", user: "beacon"},
		{name: "a user, and no file", https: "http://beacon@proxy.test:3128", passes: "cloud.test:443", file: missing,
			wrong: `names the user "beacon", and that user's password cannot be read from ` + missing},
		{name: "a password in the address", https: "http://beacon:hunter2@proxy.test:3128", passes: "cloud.test:443", file: password,
			wrong: "carries a password. A password is read from a file and never from the environment: write it to " + password},
		{name: "a proxy asked over TLS", https: "https://proxy.test:3128", passes: "cloud.test:443", file: missing,
			wrong: "is https://...; the way out leaves through a proxy that is asked over http"},
		{name: "a proxy of another kind", https: "socks5://beacon:hunter2@proxy.test:1080", passes: "cloud.test:443", file: missing,
			wrong: "is socks5://...; the way out leaves through a proxy that is asked over http"},
		{name: "not an address", https: "http://beacon:hunter2@proxy.test:31 28", passes: "cloud.test:443", file: missing,
			wrong: "cannot be read as an address"},
	} {
		t.Run(c.name, func(t *testing.T) {
			again := exec.Command(os.Args[0])
			// Nothing of the environment the tests run in is handed on.
			again.Env = []string{
				"HALYARD_TEST_ASKS=1", "HALYARD_TEST_PASSES=" + c.passes, "HALYARD_TEST_FILE=" + c.file,
				"HTTPS_PROXY=" + c.https, "NO_PROXY=" + c.no,
			}
			said, err := again.Output()
			if err != nil {
				t.Fatal(err)
			}
			got := string(said)
			want := "right|" + c.proxy + "|" + c.user
			switch {
			case c.wrong != "" && !(strings.HasPrefix(got, "wrong|") && strings.Contains(got, c.wrong)):
				t.Errorf("got %q, want it to say %q", got, c.wrong)
			case c.wrong == "" && got != want:
				t.Errorf("got %q, want %q", got, want)
			}
			// Whatever is wrong with the setting, its password is not said
			// again where a log keeps it.
			if strings.Contains(got, "hunter2") {
				t.Errorf("the password is in what is said: %s", got)
			}
		})
	}
}
