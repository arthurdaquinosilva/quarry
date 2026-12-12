// Package db talks to PostgreSQL, MySQL and SQLite through pure-Go drivers:
// it opens connections, reads the catalog, and runs statements in sessions
// whose results stream instead of loading whole.
//
// Nothing here may let a password escape. Open takes it apart from the
// target, and every error it returns has been scrubbed of it.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Options say how to open a database.
type Options struct {
	Password string // from the keychain, a prompt or the connection string; "" for none
	// ReadOnly asks the server to refuse writes for every session, on top
	// of quarry's own refusal: PostgreSQL's default_transaction_read_only,
	// MySQL's read-only transactions, SQLite's read-only open.
	ReadOnly bool
	// TempDir is where big results spill; "" for the system's.
	TempDir string
}

// DB is an open database.
type DB struct {
	Target   conn.Target
	Dialect  sqltext.Dialect
	Version  string // the server's own words: "PostgreSQL 17.2"
	ReadOnly bool
	pool     *sql.DB
	secret   string
	tempDir  string
}

// Open connects to t and checks the connection works.
func Open(ctx context.Context, t conn.Target, o Options) (*DB, error) {
	d := &DB{Target: t, ReadOnly: o.ReadOnly, secret: o.Password, tempDir: o.TempDir}
	var err error
	switch t.Driver {
	case conn.Postgres:
		d.Dialect = sqltext.Postgres
		d.pool, err = openPostgres(t, o)
	case conn.MySQL:
		d.Dialect = sqltext.MySQL
		d.pool, err = openMySQL(t, o)
	case conn.SQLite:
		d.Dialect = sqltext.SQLite
		d.pool, err = openSQLite(t, o)
	default:
		err = fmt.Errorf("unknown driver %q", t.Driver)
	}
	if err != nil {
		return nil, d.scrub(err)
	}
	d.pool.SetConnMaxIdleTime(5 * time.Minute)
	d.pool.SetMaxOpenConns(16)
	if err := d.pool.PingContext(ctx); err != nil {
		d.pool.Close()
		return nil, d.scrub(explainOpen(t, err))
	}
	q := map[sqltext.Dialect]string{
		sqltext.Postgres: "select split_part(version(), ' on ', 1)",
		sqltext.MySQL:    "select concat(if(version() like '%MariaDB%', 'MariaDB ', 'MySQL '), substring_index(version(), '-', 1))",
		sqltext.SQLite:   "select 'SQLite ' || sqlite_version()",
	}[d.Dialect]
	if err := d.pool.QueryRowContext(ctx, q).Scan(&d.Version); err != nil {
		d.Version = string(t.Driver)
	}
	return d, nil
}

// Close closes every connection.
func (d *DB) Close() error { return d.pool.Close() }

// Pool is the connection pool, for queries that need no session.
func (d *DB) Pool() *sql.DB { return d.pool }

func openPostgres(t conn.Target, o Options) (*sql.DB, error) {
	u := url.URL{Scheme: "postgres", Host: t.Host, Path: "/" + t.Database}
	if t.User != "" {
		u.User = url.User(t.User)
	}
	q := url.Values{}
	for k, v := range t.Params {
		q.Set(k, v)
	}
	if q.Get("application_name") == "" {
		q.Set("application_name", "quarry")
	}
	if q.Get("connect_timeout") == "" {
		q.Set("connect_timeout", "10")
	}
	u.RawQuery = q.Encode()
	cfg, err := pgx.ParseConfig(u.String()) // reads PGPASSWORD and ~/.pgpass when no password is given
	if err != nil {
		return nil, err
	}
	if o.Password != "" {
		cfg.Password = o.Password
	}
	if o.ReadOnly {
		cfg.RuntimeParams["default_transaction_read_only"] = "on"
	}
	return stdlib.OpenDB(*cfg), nil
}

func openMySQL(t conn.Target, o Options) (*sql.DB, error) {
	cfg := mysql.NewConfig()
	host, port := t.HostPort()
	cfg.Net, cfg.Addr = "tcp", host+":"+port
	cfg.User, cfg.DBName = t.User, t.Database
	cfg.Passwd = o.Password
	if cfg.Passwd == "" {
		cfg.Passwd = os.Getenv("MYSQL_PWD")
	}
	cfg.Timeout = 10 * time.Second
	cfg.Params = map[string]string{}
	for k, v := range t.Params {
		switch strings.ToLower(k) {
		case "tls":
			cfg.TLSConfig = v
		default:
			cfg.Params[k] = v
		}
	}
	if o.ReadOnly {
		cfg.Params["transaction_read_only"] = "1"
	}
	c, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(c), nil
}

func openSQLite(t conn.Target, o Options) (*sql.DB, error) {
	if _, err := os.Stat(t.Database); err != nil {
		// The driver would create an empty database at a mistyped path
		// and show it as if it were the one asked for.
		return nil, fmt.Errorf("no SQLite database at %s", t.Database)
	}
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	if o.ReadOnly {
		q.Set("mode", "ro")
	}
	dsn := "file:" + (&url.URL{Path: t.Database}).EscapedPath() + "?" + q.Encode()
	return sql.Open("sqlite", dsn)
}

// explainOpen adds what to do about the usual reasons a connection fails.
func explainOpen(t conn.Target, err error) error {
	msg := err.Error()
	low := strings.ToLower(msg)
	var hint string
	switch {
	case strings.Contains(low, "connection refused"):
		hint = "nothing is listening there: is the server running, and on that port?"
	case strings.Contains(low, "no such host"):
		hint = "the host name does not resolve"
	case strings.Contains(low, "password authentication failed") || strings.Contains(low, "access denied"):
		hint = "wrong user or password"
	case strings.Contains(low, "no password supplied") || strings.Contains(low, "using password: no"):
		hint = "the server wants a password: set PGPASSWORD or MYSQL_PWD, or use ~/.pgpass"
	case strings.Contains(low, "server refused tls") || strings.Contains(low, "ssl is not enabled"):
		hint = "the server does not offer TLS: connect with sslmode=disable or prefer, knowing the traffic is then readable"
	case strings.Contains(low, "certificate"):
		hint = "the server's certificate is not trusted: give its CA with sslrootcert, or check the host name"
	case strings.Contains(low, "i/o timeout") || strings.Contains(low, "timeout"):
		hint = "no answer within 10 s: a firewall, a VPN that is off, or a wrong address"
	}
	if hint != "" {
		return fmt.Errorf("%s: %s (%s)", t, hint, msg)
	}
	return fmt.Errorf("%s: %s", t, msg)
}

// scrub removes the password from err's text. Drivers sometimes echo the
// connection settings, and an error is shown on screen.
func (d *DB) scrub(err error) error {
	if err == nil {
		return nil
	}
	if d.secret == "" || !strings.Contains(err.Error(), d.secret) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), d.secret, "•••"))
}

// Quote quotes a name for d's dialect: "a""b", `a“b`.
func (d *DB) Quote(name string) string { return QuoteIdent(d.Dialect, name) }

// QuoteIdent quotes name for dialect dl.
func QuoteIdent(dl sqltext.Dialect, name string) string {
	if dl == sqltext.MySQL {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// QuoteIfNeeded quotes name only when it would not read as itself bare:
// upper case, a keyword, or anything but letters, digits and _.
func QuoteIfNeeded(dl sqltext.Dialect, name string) string {
	plain := name != "" && !sqltext.Keywords[strings.ToUpper(name)]
	for i, r := range name {
		if !(r == '_' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			plain = false
		}
	}
	if plain {
		return name
	}
	return QuoteIdent(dl, name)
}
