// Package sshtest runs an SSH server in-process that forwards TCP
// connections (direct-tcpip), as a bastion does, for testing tunnels.
package sshtest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Server is a running bastion.
type Server struct {
	Addr    string // 127.0.0.1:port
	HostKey ssh.Signer
	ln      net.Listener
	mu      sync.Mutex
	Dialed  []string // the addresses clients asked to reach
	// Hosts are names only this bastion resolves, to the address it
	// dials instead.
	Hosts map[string]string
}

// Home makes a home folder whose .ssh holds a client key the server
// accepts and, when trust is set, a known_hosts entry for the server.
func (s *Server) Home(t testing.TB, trust bool) string {
	home := t.TempDir()
	dir := filepath.Join(home, ".ssh")
	os.MkdirAll(dir, 0o700)
	key, err := ssh.MarshalPrivateKey(clientKey, "")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "id_ed25519"), pem.EncodeToMemory(key), 0o600)
	kh := ""
	if trust {
		kh = knownhosts.Line([]string{knownhosts.Normalize(s.Addr)}, s.HostKey.PublicKey()) + "\n"
	}
	os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(kh), 0o600)
	return home
}

// Port is the server's port.
func (s *Server) Port() string { _, p, _ := net.SplitHostPort(s.Addr); return p }

var clientKey, clientPub = func() (ed25519.PrivateKey, ssh.PublicKey) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sp, _ := ssh.NewPublicKey(pub)
	return priv, sp
}()

// Start runs a server until the test ends.
func Start(t testing.TB) *Server {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	hk, _ := ssh.NewSignerFromKey(priv)
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if string(k.Marshal()) == string(clientPub.Marshal()) {
				return nil, nil
			}
			return nil, io.EOF
		},
	}
	cfg.AddHostKey(hk)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Addr: ln.Addr().String(), HostKey: hk, ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c, cfg)
		}
	}()
	return s
}

func (s *Server) serve(c net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		c.Close()
		return
	}
	defer sc.Close()
	go func() {
		for r := range reqs {
			if r.WantReply {
				r.Reply(r.Type == "keepalive@openssh.com", nil)
			}
		}
	}()
	for nc := range chans {
		if nc.ChannelType() != "direct-tcpip" {
			nc.Reject(ssh.UnknownChannelType, "only forwarding")
			continue
		}
		p := nc.ExtraData()
		host, rest, ok := readString(p)
		if !ok || len(rest) < 4 {
			nc.Reject(ssh.ConnectionFailed, "bad request")
			continue
		}
		if real, ok := s.Hosts[host]; ok {
			host = real
		}
		addr := net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint32(rest))))
		s.mu.Lock()
		s.Dialed = append(s.Dialed, addr)
		s.mu.Unlock()
		target, err := net.Dial("tcp", addr)
		if err != nil {
			nc.Reject(ssh.ConnectionFailed, err.Error())
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			target.Close()
			continue
		}
		go ssh.DiscardRequests(creqs)
		go func() { io.Copy(ch, target); ch.CloseWrite(); ch.Close() }()
		go func() { io.Copy(target, ch); target.Close() }()
	}
}

func readString(b []byte) (string, []byte, bool) {
	if len(b) < 4 {
		return "", nil, false
	}
	n := binary.BigEndian.Uint32(b)
	if uint32(len(b)-4) < n {
		return "", nil, false
	}
	return string(b[4 : 4+n]), b[4+n:], true
}
