package tunnel

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/arthurdaquinosilva/quarry/internal/tunnel/sshtest"
)

// echo serves one line back, upper-cased.
func echo(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				l, _ := bufio.NewReader(c).ReadString('\n')
				c.Write([]byte(strings.ToUpper(l)))
			}()
		}
	}()
	return ln.Addr().String()
}

func TestTunnel(t *testing.T) {
	srv := sshtest.Start(t)
	home := srv.Home(t, true)
	sp, err := ParseSpec("tester@127.0.0.1:"+srv.Port(), home)
	if err != nil {
		t.Fatal(err)
	}
	tn, err := Open(context.Background(), sp, Options{Home: home, AgentSock: "-"})
	if err != nil {
		t.Fatal(err)
	}
	defer tn.Close()
	target := echo(t)
	c, err := tn.DialContext(context.Background(), "tcp", target)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("hello\n"))
	l, _ := bufio.NewReader(c).ReadString('\n')
	if l != "HELLO\n" {
		t.Errorf("through the tunnel: %q", l)
	}
	if len(srv.Dialed) != 1 || srv.Dialed[0] != target {
		t.Errorf("the bastion dialed %v", srv.Dialed)
	}
}

func TestUnknownHostRefused(t *testing.T) {
	srv := sshtest.Start(t)
	home := srv.Home(t, false)
	sp, _ := ParseSpec("tester@127.0.0.1:"+srv.Port(), home)
	_, err := Open(context.Background(), sp, Options{Home: home, AgentSock: "-"})
	if err == nil || !strings.Contains(err.Error(), "is not in") || !strings.Contains(err.Error(), "SHA256:") {
		t.Errorf("unknown host: %v", err)
	}
}

func TestChangedHostKeyRefused(t *testing.T) {
	srv := sshtest.Start(t)
	home := srv.Home(t, false)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	os_, _ := ssh.NewSignerFromKey(other)
	line := knownhosts.Line([]string{knownhosts.Normalize(srv.Addr)}, os_.PublicKey())
	os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(line+"\n"), 0o600)
	sp, _ := ParseSpec("tester@127.0.0.1:"+srv.Port(), home)
	_, err := Open(context.Background(), sp, Options{Home: home, AgentSock: "-"})
	if err == nil || !strings.Contains(err.Error(), "HAS CHANGED") {
		t.Errorf("changed key: %v", err)
	}
}

func TestNoKeys(t *testing.T) {
	srv := sshtest.Start(t)
	home := srv.Home(t, true)
	os.Remove(filepath.Join(home, ".ssh", "id_ed25519"))
	sp, _ := ParseSpec("tester@127.0.0.1:"+srv.Port(), home)
	_, err := Open(context.Background(), sp, Options{Home: home, AgentSock: "-"})
	if err == nil || !strings.Contains(err.Error(), "no key") {
		t.Errorf("no keys: %v", err)
	}
}

func TestSSHConfig(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(`
Host bastion
    HostName bastion.example.com
    User deploy
    Port 2200
    IdentityFile ~/.ssh/work_key

Host *.internal !secret.internal
    User ops

Host *
    User fallback
    Port 22
`), 0o600)
	for in, want := range map[string]Spec{
		"bastion":          {User: "deploy", Host: "bastion.example.com", Port: "2200", Keys: []string{filepath.Join(home, ".ssh/work_key")}},
		"me@bastion":       {User: "me", Host: "bastion.example.com", Port: "2200", Keys: []string{filepath.Join(home, ".ssh/work_key")}},
		"db.internal:2022": {User: "ops", Host: "db.internal", Port: "2022"},
		"secret.internal":  {User: "fallback", Host: "secret.internal", Port: "22"},
		"[::1]:2222":       {User: "fallback", Host: "::1", Port: "2222"},
	} {
		got, err := ParseSpec(in, home)
		if err != nil || got.User != want.User || got.Host != want.Host || got.Port != want.Port || strings.Join(got.Keys, ",") != strings.Join(want.Keys, ",") {
			t.Errorf("ParseSpec(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	if _, err := ParseSpec("a b", home); err == nil {
		t.Error("a bad host was accepted")
	}
}
