// Package profile reads and writes the saved connections file:
//
//	$XDG_CONFIG_HOME/quarry/connections.toml   (~/.config/quarry/connections.toml)
//
// It uses a small subset of TOML, as grove's config does: one [name]
// table per connection, `key = value` lines, `#` comments, strings and
// booleans. The file never holds a password: they live in the keychain,
// and a password in a URL here is refused.
package profile

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
)

// Env is the kind of environment a connection reaches. quarry colours it
// and asks before every write to production.
type Env string

const (
	Production  Env = "production"
	Staging     Env = "staging"
	Development Env = "development"
	Local       Env = "local"
)

// Envs are the environments, most careful first.
var Envs = []Env{Production, Staging, Development, Local}

// Password says where a connection's password comes from.
type Password string

const (
	Keychain Password = "keychain" // the system keychain, asked for and saved on first use
	Prompt   Password = "prompt"   // asked for every time, never saved
	FromEnv  Password = "env"      // PGPASSWORD, ~/.pgpass, MYSQL_PWD
	None     Password = "none"     // no password: SQLite, trust or peer authentication
)

// Profile is a saved connection.
type Profile struct {
	Name     string
	URL      string // a connection string without a password
	Env      Env
	ReadOnly bool
	SSH      string // user@host[:port] of a bastion to tunnel through, or ""
	Password Password
}

// Target parses the profile's URL.
func (p Profile) Target() (conn.Target, error) { return conn.Parse(p.URL) }

// Label is the profile's name, or its target when it has none (one named
// on the command line).
func (p Profile) Label() string {
	if p.Name != "" {
		return p.Name
	}
	if t, err := p.Target(); err == nil {
		return t.String()
	}
	return "connection"
}

// Path is where the connections file lives.
func Path() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "quarry", "connections.toml")
}

// Template starts a connections file.
const Template = `# quarry's saved connections. Each [name] is one; quarry <name> opens it.
#
# url       the connection string, without a password:
#           postgres://user@host:5432/db?sslmode=verify-full
#           mysql://user@host:3306/db?tls=true
#           sqlite:/path/to/app.db
# env       production, staging, development (the default) or local.
#           quarry shows it in colour, and asks before every write to
#           production.
# read_only true refuses every write, in quarry and on the server.
# ssh       user@bastion[:port]: reach the database through an SSH tunnel,
#           with your ssh-agent or ~/.ssh keys, checking ~/.ssh/known_hosts.
# password  keychain (the default when the url names a user: asked once,
#           then kept in the system keychain), prompt (asked every time),
#           env (PGPASSWORD, ~/.pgpass, MYSQL_PWD) or none.
#
# [shop-prod]
# url = "postgres://app@db.internal:5432/shop?sslmode=verify-full"
# env = "production"
# read_only = true
# ssh = "me@bastion.example.com"
`

// Error is a problem in the file, with its line.
type Error struct {
	Path string
	Line int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("%s:%d: %s", e.Path, e.Line, e.Msg) }

// Load reads the file at path. A missing file is no connections.
func Load(path string) ([]Profile, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f, path)
}

// Parse reads connections from r; name is the file's name in errors.
func Parse(r io.Reader, name string) ([]Profile, error) {
	var out []Profile
	var cur *Profile
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	n := 0
	fail := func(format string, a ...any) error {
		return &Error{Path: name, Line: n, Msg: fmt.Sprintf(format, a...)}
	}
	for sc.Scan() {
		n++
		line := strings.TrimSpace(stripComment(sc.Text()))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return nil, fail("a table header ends with ]")
			}
			title := strings.TrimSpace(line[1 : len(line)-1])
			if strings.HasPrefix(title, `"`) {
				s, rest, err := unquote(title)
				if err != nil || rest != "" {
					return nil, fail("bad quoted name %s", title)
				}
				title = s
			}
			if strings.TrimSpace(title) == "" || strings.ContainsAny(title, "\x00\n\r\x1b") {
				return nil, fail("a connection needs a name")
			}
			if seen[title] {
				return nil, fail("%q is named twice", title)
			}
			seen[title] = true
			out = append(out, Profile{Name: title})
			cur = &out[len(out)-1]
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fail("expected key = value")
		}
		if cur == nil {
			return nil, fail("%s is outside a [connection]", strings.TrimSpace(key))
		}
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		str := func() (string, error) {
			s, rest, err := unquote(val)
			if err != nil || strings.TrimSpace(rest) != "" {
				return "", fail("%s takes a quoted string", key)
			}
			return s, nil
		}
		var err error
		switch key {
		case "url":
			if cur.URL, err = str(); err != nil {
				return nil, err
			}
			t, perr := conn.Parse(cur.URL)
			if perr != nil {
				return nil, fail("%v", perr)
			}
			if t.HasPass {
				return nil, fail("the url holds a password: remove it; quarry keeps passwords in the keychain")
			}
		case "env":
			var s string
			if s, err = str(); err != nil {
				return nil, err
			}
			cur.Env = Env(strings.ToLower(s))
			if !Valid(cur.Env) {
				return nil, fail("env is production, staging, development or local, not %q", s)
			}
		case "read_only":
			b, perr := strconv.ParseBool(val)
			if perr != nil {
				return nil, fail("read_only is true or false")
			}
			cur.ReadOnly = b
		case "ssh":
			if cur.SSH, err = str(); err != nil {
				return nil, err
			}
		case "password":
			var s string
			if s, err = str(); err != nil {
				return nil, err
			}
			cur.Password = Password(strings.ToLower(s))
			switch cur.Password {
			case Keychain, Prompt, FromEnv, None:
			default:
				return nil, fail("password is keychain, prompt, env or none: the password itself goes in the keychain")
			}
		default:
			return nil, fail("unknown setting %q", key)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].URL == "" {
			return nil, &Error{Path: name, Msg: fmt.Sprintf("[%s] has no url", out[i].Name)}
		}
		out[i] = Defaults(out[i])
	}
	return out, nil
}

// Defaults fills in what a profile leaves unset: the development
// environment, and a password from the keychain when the URL names a
// user of a server.
func Defaults(p Profile) Profile {
	if p.Env == "" {
		p.Env = Development
	}
	if p.Password == "" {
		p.Password = FromEnv
		if t, err := p.Target(); err == nil {
			switch {
			case t.Driver == conn.SQLite:
				p.Password = None
			case t.User != "":
				p.Password = Keychain
			}
		}
	}
	return p
}

// Valid reports whether e is one of the environments.
func Valid(e Env) bool {
	for _, v := range Envs {
		if e == v {
			return true
		}
	}
	return false
}

// stripComment drops a # comment that is not inside a string.
func stripComment(s string) string {
	in := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if in {
				i++
			}
		case '"':
			in = !in
		case '#':
			if !in {
				return s[:i]
			}
		}
	}
	return s
}

// unquote reads a "string" at the start of s, with \" \\ \n \t escapes.
func unquote(s string) (string, string, error) {
	if !strings.HasPrefix(s, `"`) {
		return "", s, errors.New("not a string")
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch c := s[i]; c {
		case '"':
			return b.String(), s[i+1:], nil
		case '\\':
			if i+1 >= len(s) {
				return "", "", errors.New("unfinished escape")
			}
			i++
			switch s[i] {
			case '"', '\\':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				return "", "", errors.New("unknown escape")
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", "", errors.New("unclosed string")
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`).Replace(s) + `"`
}

// Format writes p as a table of the file.
func Format(p Profile) string {
	var b strings.Builder
	name := p.Name
	if strings.ContainsAny(name, " []#\"=") || strings.ContainsFunc(name, unicode.IsSpace) {
		name = quote(name)
	}
	fmt.Fprintf(&b, "[%s]\nurl = %s\n", name, quote(p.URL))
	if p.Env != "" && p.Env != Development {
		fmt.Fprintf(&b, "env = %s\n", quote(string(p.Env)))
	}
	if p.ReadOnly {
		b.WriteString("read_only = true\n")
	}
	if p.SSH != "" {
		fmt.Fprintf(&b, "ssh = %s\n", quote(p.SSH))
	}
	if p.Password != "" && p.Password != Defaults(Profile{URL: p.URL}).Password {
		fmt.Fprintf(&b, "password = %s\n", quote(string(p.Password)))
	}
	return b.String()
}

// Add appends p to the file at path, creating it (with the template)
// and its folder when missing. It refuses a name already there.
func Add(path string, p Profile) error {
	have, err := Load(path)
	if err != nil {
		return err
	}
	for _, h := range have {
		if strings.EqualFold(h.Name, p.Name) {
			return fmt.Errorf("a connection called %q exists already", p.Name)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	text := "\n" + Format(p)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		text = Template + text
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Find returns the profile called name, ignoring case.
func Find(ps []Profile, name string) (Profile, bool) {
	for _, p := range ps {
		if strings.EqualFold(p.Name, name) {
			return p, true
		}
	}
	return Profile{}, false
}

// Sorted returns the profiles by environment, most careful first, then
// by name.
func Sorted(ps []Profile) []Profile {
	out := append([]Profile(nil), ps...)
	rank := map[Env]int{}
	for i, e := range Envs {
		rank[e] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Env] != rank[out[j].Env] {
			return rank[out[i].Env] < rank[out[j].Env]
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Ensure creates the file at path with the template when it is missing.
func Ensure(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.WriteString(Template); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
