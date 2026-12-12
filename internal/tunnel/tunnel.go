// Package tunnel reaches a database through an SSH bastion, as
// `ssh -L` would, but in-process: the database driver dials through the
// SSH connection, so the database's host name is resolved by the bastion
// and TLS still checks it.
//
// It authenticates with ssh-agent and the usual key files, reads the
// basics of ~/.ssh/config (HostName, User, Port, IdentityFile), and checks
// the bastion's key against ~/.ssh/known_hosts. An unknown or changed key
// is refused with what to do, never accepted silently.
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Options override where keys and known hosts come from; the zero value
// uses the user's own.
type Options struct {
	Home       string // the home folder holding .ssh; os.UserHomeDir() when ""
	AgentSock  string // ssh-agent's socket; $SSH_AUTH_SOCK when "", none when "-"
	KnownHosts string // the known_hosts file; ~/.ssh/known_hosts when ""
	Timeout    time.Duration
}

// Tunnel is an open SSH connection to a bastion.
type Tunnel struct {
	Addr   string // the bastion, host:port
	User   string
	client *ssh.Client
	done   chan struct{}
}

// Spec is a bastion as written in a connection: [user@]host[:port],
// with ~/.ssh/config's settings for host filled in.
type Spec struct {
	User, Host, Port string
	Keys             []string // IdentityFile entries, ~ expanded
}

// ParseSpec reads [user@]host[:port] and applies ~/.ssh/config under home
// (the user's home when "").
func ParseSpec(s, home string) (Spec, error) {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	s = strings.TrimSpace(s)
	var sp Spec
	if u, rest, ok := strings.Cut(s, "@"); ok {
		sp.User, s = u, rest
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		sp.Host, sp.Port = h, p
	} else {
		sp.Host = strings.Trim(s, "[]")
	}
	if sp.Host == "" || strings.ContainsAny(sp.Host, " /\\") {
		return Spec{}, fmt.Errorf("ssh: %q is not user@host[:port]", s)
	}
	alias := sp.Host
	cfg := readConfig(filepath.Join(home, ".ssh", "config"), alias)
	if v := cfg["hostname"]; v != "" {
		sp.Host = strings.ReplaceAll(v, "%h", alias)
	}
	if sp.User == "" {
		sp.User = cfg["user"]
	}
	if sp.Port == "" {
		sp.Port = cfg["port"]
	}
	for _, k := range strings.Split(cfg["identityfile"], "\x00") {
		if k != "" {
			sp.Keys = append(sp.Keys, expand(k, home))
		}
	}
	if sp.User == "" {
		if u, err := user.Current(); err == nil {
			sp.User = u.Username
		}
	}
	if sp.Port == "" {
		sp.Port = "22"
	}
	if _, err := strconv.Atoi(sp.Port); err != nil {
		return Spec{}, fmt.Errorf("ssh: bad port %q", sp.Port)
	}
	return sp, nil
}

func expand(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// readConfig returns the settings ~/.ssh/config gives host: the first
// value of each, as ssh takes them; IdentityFile entries joined by NUL.
func readConfig(path, host string) map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	match := true // settings before any Host apply to all
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, _ := strings.Cut(strings.Replace(line, "=", " ", 1), " ")
		key, val = strings.ToLower(strings.TrimSpace(key)), strings.Trim(strings.TrimSpace(val), `"`)
		switch key {
		case "host":
			match = false
			for _, pat := range strings.Fields(val) {
				neg := strings.HasPrefix(pat, "!")
				if ok, _ := filepath.Match(strings.TrimPrefix(pat, "!"), host); ok {
					if neg {
						match = false
						break
					}
					match = true
				}
			}
		case "match":
			match = false // Match blocks are beyond this reader
		case "identityfile":
			if match {
				out[key] += val + "\x00"
			}
		default:
			if match {
				if _, set := out[key]; !set {
					out[key] = val
				}
			}
		}
	}
	return out
}

// Open connects to the bastion sp.
func Open(ctx context.Context, sp Spec, o Options) (*Tunnel, error) {
	home := o.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	khPath := o.KnownHosts
	if khPath == "" {
		khPath = filepath.Join(home, ".ssh", "known_hosts")
	}
	addr := net.JoinHostPort(sp.Host, sp.Port)
	hostKeys, err := knownhosts.New(khPath)
	if err != nil {
		return nil, fmt.Errorf("ssh %s: cannot read %s (%v): connect once with ssh %s to check and record the bastion's key", sp.Host, khPath, err, sp.Host)
	}
	auth, notes := authMethods(sp, home, o.AgentSock)
	if len(auth) == 0 {
		return nil, fmt.Errorf("ssh %s: no key to log in with: start ssh-agent and ssh-add a key%s", sp.Host, notesText(notes))
	}
	timeout := o.Timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	cfg := &ssh.ClientConfig{
		User:            sp.User,
		Auth:            auth,
		HostKeyCallback: checkHost(hostKeys, sp.Host, khPath),
		Timeout:         timeout,
	}
	var d net.Dialer
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	nc, err := d.DialContext(dctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("ssh %s: %v", addr, err)
	}
	_ = nc.SetDeadline(time.Now().Add(timeout))
	c, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if err != nil {
		nc.Close()
		var he *hostError
		if errors.As(err, &he) {
			return nil, he
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, fmt.Errorf("ssh %s@%s: the bastion refused every key%s", sp.User, sp.Host, notesText(notes))
		}
		return nil, fmt.Errorf("ssh %s: %v", addr, err)
	}
	_ = nc.SetDeadline(time.Time{})
	t := &Tunnel{Addr: addr, User: sp.User, client: ssh.NewClient(c, chans, reqs), done: make(chan struct{})}
	go t.keepalive()
	return t, nil
}

func notesText(notes []string) string {
	if len(notes) == 0 {
		return ""
	}
	return " (" + strings.Join(notes, "; ") + ")"
}

// authMethods are ssh-agent's keys, then the key files without a
// passphrase. Keys with one are left to the agent, and noted.
func authMethods(sp Spec, home, sock string) ([]ssh.AuthMethod, []string) {
	var out []ssh.AuthMethod
	var notes []string
	if sock == "" {
		sock = os.Getenv("SSH_AUTH_SOCK")
	}
	if sock != "" && sock != "-" {
		if c, err := net.Dial("unix", sock); err == nil {
			out = append(out, ssh.PublicKeysCallback(agent.NewClient(c).Signers))
		} else {
			notes = append(notes, "ssh-agent unreachable: "+err.Error())
		}
	}
	files := sp.Keys
	if len(files) == 0 {
		for _, n := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
			files = append(files, filepath.Join(home, ".ssh", n))
		}
	}
	var signers []ssh.Signer
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		s, err := ssh.ParsePrivateKey(data)
		var pm *ssh.PassphraseMissingError
		switch {
		case errors.As(err, &pm):
			notes = append(notes, filepath.Base(f)+" has a passphrase: ssh-add it to the agent")
		case err == nil:
			signers = append(signers, s)
		}
	}
	if len(signers) > 0 {
		out = append(out, ssh.PublicKeys(signers...))
	}
	return out, notes
}

type hostError struct{ msg string }

func (e *hostError) Error() string { return e.msg }

// checkHost refuses an unknown or changed bastion key, saying what to do.
func checkHost(cb ssh.HostKeyCallback, host, path string) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := cb(hostname, remote, key)
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) {
			if len(ke.Want) == 0 {
				return &hostError{fmt.Sprintf("ssh %s: its key (%s %s) is not in %s: connect once with ssh %s to check it and record it",
					host, key.Type(), ssh.FingerprintSHA256(key), path, host)}
			}
			return &hostError{fmt.Sprintf("ssh %s: ITS KEY HAS CHANGED since %s:%d recorded it (now %s): someone may be intercepting the connection; quarry will not connect",
				host, ke.Want[0].Filename, ke.Want[0].Line, ssh.FingerprintSHA256(key))}
		}
		return err
	}
}

// keepalive pings the bastion so idle tunnels survive NAT and firewalls,
// and closes the tunnel when it stops answering.
func (t *Tunnel) keepalive() {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-t.done:
			return
		case <-tick.C:
			if _, _, err := t.client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
				t.Close()
				return
			}
		}
	}
}

// DialContext opens a connection to addr from the bastion: the database
// driver's dialer.
func (t *Tunnel) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := t.client.DialContext(ctx, network, addr)
	if err != nil {
		return nil, fmt.Errorf("through ssh %s: %v", t.Addr, err)
	}
	return c, nil
}

// Close closes the tunnel and every connection through it.
func (t *Tunnel) Close() error {
	select {
	case <-t.done:
		return nil
	default:
		close(t.done)
	}
	return t.client.Close()
}
