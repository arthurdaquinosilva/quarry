// Package conn reads connection strings. It never connects: it only says
// which database a string names, and how to show it without its password.
package conn

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
)

// Driver is a kind of database.
type Driver string

const (
	Postgres Driver = "postgres"
	MySQL    Driver = "mysql"
	SQLite   Driver = "sqlite"
)

// Target is a parsed connection string. It holds no password.
type Target struct {
	Driver   Driver
	User     string
	Host     string // host or host:port; empty for SQLite
	Database string // database name, or the SQLite file path
	HasPass  bool   // the string carried a password (dropped here)
	// Params are the string's query parameters (sslmode=require, tls=true),
	// without any that carry a secret.
	Params map[string]string
}

// secretParams are query parameters that hold a password; Parse drops them.
var secretParams = map[string]bool{"password": true, "passwd": true, "pass": true, "sslpassword": true}

// ErrUnknown means the string names no database quarry knows.
var ErrUnknown = errors.New("unrecognised connection string: use postgres://, mysql:// or sqlite:<file>")

// Parse reads postgres://user:pass@host:port/db, mysql://… and
// sqlite:<file>; a bare path ending in .db, .sqlite or .sqlite3 is SQLite.
func Parse(s string) (Target, error) {
	s = strings.TrimSpace(s)
	low := strings.ToLower(s)
	switch {
	case strings.HasPrefix(low, "sqlite:"):
		p := strings.TrimPrefix(s[len("sqlite:"):], "//")
		if p == "" {
			return Target{}, fmt.Errorf("sqlite: no file named")
		}
		return Target{Driver: SQLite, Database: p}, nil
	case !strings.Contains(s, "://"):
		switch strings.ToLower(filepath.Ext(s)) {
		case ".db", ".sqlite", ".sqlite3":
			return Target{Driver: SQLite, Database: s}, nil
		}
		return Target{}, ErrUnknown
	}
	u, err := url.Parse(s)
	if err != nil {
		// url.Error repeats the whole string, password included.
		return Target{}, errors.New("malformed connection string")
	}
	t := Target{Host: u.Host, Database: strings.TrimPrefix(u.Path, "/")}
	for k, v := range u.Query() {
		if secretParams[strings.ToLower(k)] {
			t.HasPass = true
			continue
		}
		if len(v) > 0 {
			if t.Params == nil {
				t.Params = map[string]string{}
			}
			t.Params[k] = v[len(v)-1]
		}
	}
	switch strings.ToLower(u.Scheme) {
	case "postgres", "postgresql":
		t.Driver = Postgres
	case "mysql", "mariadb":
		t.Driver = MySQL
	default:
		return Target{}, ErrUnknown
	}
	if u.User != nil {
		t.User = u.User.Username()
		if _, ok := u.User.Password(); ok {
			t.HasPass = true
		}
	}
	return t, nil
}

// String shows the target without its password: "postgres · app@db:5432/shop".
func (t Target) String() string {
	if t.Driver == SQLite {
		return "sqlite · " + filepath.Base(t.Database)
	}
	where := t.Host
	if t.User != "" {
		where = t.User + "@" + where
	}
	if t.Database != "" {
		where += "/" + t.Database
	}
	return string(t.Driver) + " · " + where
}

// Password returns the password a connection string carries, in its
// user:password@ part or a password parameter, or "". It is the only way
// to get it: Target never holds it. Pass it straight to db.Open.
func Password(s string) string {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	if u.User != nil {
		if p, ok := u.User.Password(); ok {
			return p
		}
	}
	for k, v := range u.Query() {
		if secretParams[strings.ToLower(k)] && len(v) > 0 {
			return v[len(v)-1]
		}
	}
	return ""
}

// HostPort splits Host into host and port, with the driver's default port
// when none is given.
func (t Target) HostPort() (string, string) {
	def := map[Driver]string{Postgres: "5432", MySQL: "3306"}[t.Driver]
	h := t.Host
	if h == "" {
		h = "localhost"
	}
	if host, port, err := net.SplitHostPort(h); err == nil {
		return host, port
	}
	return strings.Trim(h, "[]"), def
}

// URL writes the target back as a connection string, without a password.
func (t Target) URL() string {
	if t.Driver == SQLite {
		return "sqlite:" + t.Database
	}
	u := url.URL{Scheme: string(t.Driver), Host: t.Host, Path: "/" + t.Database}
	if t.Database == "" {
		u.Path = ""
	}
	if t.User != "" {
		u.User = url.User(t.User)
	}
	q := url.Values{}
	for k, v := range t.Params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
