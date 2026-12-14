// Package doctor checks each step of connecting to a database, in order,
// and says which one fails and what to do about it: the connection
// string, the SSH tunnel, the name, the port, the password, the login,
// TLS and the catalog.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/quarry/internal/tunnel"
)

// Status grades one check, as pulse's doctor does.
type Status int

const (
	OK      Status = iota // working
	Partial               // working, with something to know
	Failed                // not working: the checks after it are skipped
	Skipped               // does not apply
)

func (s Status) symbol() string { return [...]string{"✓", "!", "✗", "–"}[s] }

// Check is one line of the report.
type Check struct {
	Area   string
	Status Status
	Detail string
	Fix    string
}

// Env is what the checks reach outside: tests replace it.
type Env struct {
	Keychain secret.Store
	Tunnel   tunnel.Options
	Getenv   func(string) string
	Home     string
	Timeout  time.Duration
}

// Report is the outcome of Run.
type Report struct {
	Profile profile.Profile
	Checks  []Check
}

// OK reports whether every check passed or did not apply.
func (r *Report) OK() bool {
	for _, c := range r.Checks {
		if c.Status == Failed {
			return false
		}
	}
	return true
}

// Run checks p. password is one given on the command line, or "".
func Run(ctx context.Context, p profile.Profile, password string, e Env) *Report {
	if e.Keychain == nil {
		e.Keychain = secret.System
	}
	if e.Getenv == nil {
		e.Getenv = os.Getenv
	}
	if e.Home == "" {
		e.Home, _ = os.UserHomeDir()
	}
	if e.Timeout == 0 {
		e.Timeout = 10 * time.Second
	}
	r := &Report{Profile: p}
	add := func(area string, s Status, detail, fix string) bool {
		r.Checks = append(r.Checks, Check{area, s, detail, fix})
		return s != Failed
	}
	t, err := p.Target()
	if err != nil {
		add("connection", Failed, err.Error(), "")
		return r
	}
	what := t.String() + ", " + string(p.Env)
	if p.ReadOnly {
		what += ", read-only"
	}
	add("connection", OK, what, "")

	if t.Driver == conn.SQLite {
		fi, err := os.Stat(t.Database)
		switch {
		case err != nil:
			add("file", Failed, err.Error(), "")
			return r
		case fi.IsDir():
			add("file", Failed, t.Database+" is a folder", "")
			return r
		}
		add("file", OK, fmt.Sprintf("%s, %d bytes", t.Database, fi.Size()), "")
		return login(ctx, r, p, t, "", nil, e)
	}

	dial := (&net.Dialer{Timeout: e.Timeout}).DialContext
	var tn *tunnel.Tunnel
	if p.SSH != "" {
		sp, err := tunnel.ParseSpec(p.SSH, e.Home)
		if err != nil {
			add("ssh", Failed, err.Error(), "")
			return r
		}
		tctx, cancel := context.WithTimeout(ctx, e.Timeout)
		tn, err = tunnel.Open(tctx, sp, e.Tunnel)
		cancel()
		if err != nil {
			add("ssh", Failed, err.Error(), "")
			return r
		}
		defer tn.Close()
		add("ssh", OK, fmt.Sprintf("%s@%s, its key matches known_hosts", sp.User, tn.Addr), "")
		dial = tn.DialContext
	} else {
		add("ssh", Skipped, "no tunnel", "")
	}

	host, port := t.HostPort()
	if tn == nil {
		rctx, cancel := context.WithTimeout(ctx, e.Timeout)
		addrs, err := net.DefaultResolver.LookupHost(rctx, host)
		cancel()
		if err != nil {
			add("address", Failed, fmt.Sprintf("%s does not resolve: %v", host, err), "check the name; a VPN may be needed for internal names")
			return r
		}
		add("address", OK, host+" is "+strings.Join(addrs, ", "), "")
	} else {
		add("address", Skipped, host+" is resolved by the bastion", "")
	}
	dctx, cancel := context.WithTimeout(ctx, e.Timeout)
	start := time.Now()
	c, err := dial(dctx, "tcp", net.JoinHostPort(host, port))
	cancel()
	if err != nil {
		fix := "is the server running, and listening on that port and address?"
		if strings.Contains(err.Error(), "timeout") {
			fix = "no answer: a firewall, a security group or a VPN that is off"
		}
		add("port", Failed, err.Error(), fix)
		return r
	}
	c.Close()
	add("port", OK, fmt.Sprintf("%s:%s answers (%s)", host, port, time.Since(start).Round(time.Millisecond)), "")

	pw := password
	switch {
	case pw != "":
		add("password", Partial, "from the command line", "other users can see it in the process list: leave it out and save the connection")
	case p.Password == profile.Keychain && p.Name != "":
		got, err := e.Keychain.Get(p.Name)
		switch {
		case err == nil:
			pw = got
			add("password", OK, "in the keychain", "")
		case errors.Is(err, secret.ErrNotFound):
			if w, ok := e.Keychain.(interface{ Writable() error }); ok {
				if werr := w.Writable(); werr != nil {
					add("password", Partial, "not in the keychain, and it cannot be saved now", werr.Error())
					break
				}
			}
			add("password", Partial, "not in the keychain yet", "quarry "+p.Name+" asks for it once and keeps it")
		default:
			add("password", Partial, err.Error(), "")
		}
	case p.Password == profile.Prompt:
		add("password", Partial, "asked for each time; doctor tries without", "")
	case p.Password == profile.None:
		add("password", Skipped, "none", "")
	default:
		add("password", OK, envSource(t, e), "")
	}
	var through func(context.Context, string, string) (net.Conn, error)
	if tn != nil {
		through = tn.DialContext
	}
	return login(ctx, r, p, t, pw, through, e)
}

func envSource(t conn.Target, e Env) string {
	switch {
	case t.Driver == conn.Postgres && e.Getenv("PGPASSWORD") != "":
		return "PGPASSWORD"
	case t.Driver == conn.MySQL && e.Getenv("MYSQL_PWD") != "":
		return "MYSQL_PWD"
	case t.Driver == conn.Postgres:
		pass := e.Getenv("PGPASSFILE")
		if pass == "" {
			pass = filepath.Join(e.Home, ".pgpass")
		}
		if _, err := os.Stat(pass); err == nil {
			return pass
		}
	}
	return "none found: the server may not need one"
}

func login(ctx context.Context, r *Report, p profile.Profile, t conn.Target, pw string, dial func(context.Context, string, string) (net.Conn, error), e Env) *Report {
	add := func(area string, s Status, detail, fix string) {
		r.Checks = append(r.Checks, Check{area, s, detail, fix})
	}
	cctx, cancel := context.WithTimeout(ctx, 3*e.Timeout)
	defer cancel()
	start := time.Now()
	d, err := db.Open(cctx, t, db.Options{Password: pw, ReadOnly: p.ReadOnly, Dial: dial})
	if err != nil {
		fix := ""
		if db.IsAuthError(err) {
			fix = "check the user and the password"
			if p.Password == profile.Keychain && p.Name != "" {
				fix += "; quarry " + p.Name + " asks again and replaces the saved one"
			}
		}
		add("login", Failed, err.Error(), fix)
		return r
	}
	defer d.Close()
	add("login", OK, fmt.Sprintf("%s (%s)", d.Version, time.Since(start).Round(time.Millisecond)), "")
	if t.Driver != conn.SQLite {
		tls, err := d.TLS(cctx)
		host, _ := t.HostPort()
		local := host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.HasPrefix(host, "/")
		switch {
		case err != nil:
			add("tls", Partial, "cannot tell: "+err.Error(), "")
		case tls != "":
			add("tls", OK, tls, "")
		case p.SSH != "":
			add("tls", Partial, "not encrypted from the bastion to the database; the tunnel encrypts the rest", "")
		case local:
			add("tls", Partial, "not encrypted, on this machine", "")
		default:
			fix := "add sslmode=verify-full to the connection string"
			if t.Driver == conn.MySQL {
				fix = "add tls=true to the connection string"
			}
			add("tls", Partial, "not encrypted: passwords and data cross the network readable", fix)
		}
	}
	start = time.Now()
	cat, err := d.Catalog(cctx)
	if err != nil {
		add("catalog", Failed, err.Error(), "the user may lack the rights to read the catalog")
		return r
	}
	tables := 0
	for _, s := range cat.Schemas {
		tables += len(s.Tables)
	}
	add("catalog", OK, fmt.Sprintf("%d schemas, %d tables and views (%s)", len(cat.Schemas), tables, time.Since(start).Round(time.Millisecond)), "")
	switch {
	case p.ReadOnly:
		add("writes", OK, "refused: read-only", "")
	case p.Env == profile.Production:
		add("writes", OK, "asked about one by one: production", "")
	}
	return r
}

// Print writes the report as pulse's doctor does.
func (r *Report) Print(w io.Writer, version string) {
	fmt.Fprintf(w, "quarry %s: connecting to %s\n\n", version, r.Profile.Label())
	width := 0
	for _, c := range r.Checks {
		width = max(width, len(c.Area))
	}
	for _, c := range r.Checks {
		fmt.Fprintf(w, "  %s %-*s  %s\n", c.Status.symbol(), width, c.Area, c.Detail)
		if c.Fix != "" {
			fmt.Fprintf(w, "    %-*s  → %s\n", width, "", c.Fix)
		}
	}
	fmt.Fprintf(w, "\n✓ working  ! worth knowing  ✗ failing  – does not apply\n")
}
