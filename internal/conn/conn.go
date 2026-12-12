// Package conn reads connection strings. It never connects: it only says
// which database a string names, and how to show it without its password.
package conn

import (
	"errors"
	"fmt"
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
}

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
		_, t.HasPass = u.User.Password()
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
