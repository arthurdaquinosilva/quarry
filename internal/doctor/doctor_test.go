package doctor

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/demo"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/quarry/internal/tunnel"
	"github.com/arthurdaquinosilva/quarry/internal/tunnel/sshtest"
)

func areas(r *Report) map[string]Check {
	m := map[string]Check{}
	for _, c := range r.Checks {
		m[c.Area] = c
	}
	return m
}

func TestSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.db")
	if err := demo.Create(path); err != nil {
		t.Fatal(err)
	}
	r := Run(context.Background(), profile.Defaults(profile.Profile{URL: "sqlite:" + path}), "", Env{})
	if !r.OK() {
		t.Fatalf("%+v", r.Checks)
	}
	if c := areas(r)["catalog"]; !strings.Contains(c.Detail, "7 tables and views") {
		t.Errorf("catalog: %q", c.Detail)
	}
	var b bytes.Buffer
	r.Print(&b, "test")
	if !strings.Contains(b.String(), "✓ login") {
		t.Errorf("report:\n%s", b.String())
	}
	if r := Run(context.Background(), profile.Profile{URL: "sqlite:/nope/x.db"}, "", Env{}); r.OK() || areas(r)["file"].Status != Failed {
		t.Errorf("a missing file passed: %+v", r.Checks)
	}
}

func TestClosedPortStopsThere(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	p := profile.Defaults(profile.Profile{Name: "x", URL: "postgres://app@" + addr + "/shop"})
	r := Run(context.Background(), p, "", Env{Keychain: &secret.Memory{}, Timeout: 2 * time.Second})
	a := areas(r)
	if r.OK() || a["address"].Status != OK || a["port"].Status != Failed || a["port"].Fix == "" {
		t.Fatalf("%+v", r.Checks)
	}
	if _, ran := a["login"]; ran {
		t.Error("login was tried after the port failed")
	}
}

// Through a bastion, to a port that only answers TCP: the tunnel and the
// port pass, the password is noted, and the login fails.
func TestThroughSSH(t *testing.T) {
	srv := sshtest.Start(t)
	srv.Hosts = map[string]string{"db.behind.invalid": "127.0.0.1"}
	home := srv.Home(t, true)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	p := profile.Defaults(profile.Profile{Name: "shop", URL: "postgres://app@db.behind.invalid:" + port + "/shop", SSH: "tester@127.0.0.1:" + srv.Port()})
	r := Run(context.Background(), p, "", Env{Keychain: &secret.Memory{}, Home: home,
		Tunnel: tunnel.Options{Home: home, AgentSock: "-"}, Timeout: 3 * time.Second})
	a := areas(r)
	if a["ssh"].Status != OK || a["address"].Status != Skipped || a["port"].Status != OK {
		t.Fatalf("%+v", r.Checks)
	}
	if a["password"].Status != Partial || !strings.Contains(a["password"].Fix, "quarry shop") {
		t.Errorf("password: %+v", a["password"])
	}
	if a["login"].Status != Failed {
		t.Errorf("login: %+v", a["login"])
	}

	// An unknown bastion stops at ssh.
	os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), nil, 0o600)
	r = Run(context.Background(), p, "", Env{Keychain: &secret.Memory{}, Home: home, Tunnel: tunnel.Options{Home: home, AgentSock: "-"}})
	if a := areas(r); a["ssh"].Status != Failed || !strings.Contains(a["ssh"].Detail, "not in") || len(r.Checks) != 2 {
		t.Errorf("%+v", r.Checks)
	}
}

// lockedKeychain reads, finding nothing, but cannot save: macOS's
// keychain, locked inside tmux.
type lockedKeychain struct{ secret.Memory }

func (*lockedKeychain) Writable() error { return errors.New("the keychain is locked") }

func TestLockedKeychainIsSaid(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	p := profile.Defaults(profile.Profile{Name: "x", URL: "postgres://app@" + ln.Addr().String() + "/shop"})
	r := Run(context.Background(), p, "", Env{Keychain: &lockedKeychain{}, Timeout: 2 * time.Second})
	if c := areas(r)["password"]; c.Status != Partial || !strings.Contains(c.Detail, "cannot be saved") || !strings.Contains(c.Fix, "locked") {
		t.Errorf("%+v", c)
	}
}
