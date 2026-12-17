package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/checkrun"
	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/connect"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/tuikit/style"
)

const checkUsage = `usage: quarry check [flags] connection file.sql...

Judges each statement of the files without running it: what it reads,
whether that grows with the data, which index is missing, what a write
locks. A folder means every .sql file under it, and - standard input.
The connection is read-only, and only plans the statements, unless
--measure asks to run those that read, with common and rare values from
the tables, for how long a call takes.

It exits 0 when every statement is fine, 1 when one is risky or too slow, and 2 when
something could not be checked: no connection, an error in a statement, a
placeholder without a value, or no statement to check at all.

Comments above a statement speak to quarry:
  -- name: ListOrders                the name to show for it, as sqlc writes
  -- quarry: param status = paid     a typical value for :status
  -- quarry: allow runs once a night  it may be risky: do not fail

flags:
`

type paramFlags map[string]string

func (p paramFlags) String() string { return "" }
func (p paramFlags) Set(s string) error {
	name, value, err := checkrun.Param(s)
	if err == nil {
		p[name] = value
	}
	return err
}

// runCheck is quarry check: it returns the exit code.
func runCheck(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	bad := func(err error) int {
		fmt.Fprintln(stderr, "quarry check:", err)
		return checkrun.ExitError
	}
	fl := flag.NewFlagSet("quarry check", flag.ContinueOnError)
	fl.SetOutput(stderr)
	params := paramFlags{}
	failOn := fl.String("fail-on", "risky", "the `verdict` that fails the run: risky, or bad for only the worst")
	format := fl.String("format", "", "the `output`: cards (the default in a terminal), text (when piped), json, or github for text with notes on a pull request's lines (in GitHub Actions)")
	theme := fl.String("theme", "", "the cards' colour `theme`: "+strings.Join(style.Names(), ", ")+" (default dark; mono under NO_COLOR)")
	cards := fl.String("cards", "", "the card `style`: bordered, or filled (a background instead of a border)")
	fl.Var(params, "param", "a typical value for a placeholder, as `name=value`; may be given again")
	ssh := fl.String("ssh", "", "reach the database through an SSH tunnel to `user@host[:port]`")
	timeout := fl.Duration("timeout", 30*time.Second, "how long to wait for each statement's plan")
	measured := fl.Bool("measure", false, "also run each statement that reads, several times, read-only, and say how long a call takes")
	maxTime := fl.Duration("max-time", 0, "fail when a call usually takes longer than this `time`, such as 50ms, with any value tried; implies --measure")
	production := fl.Bool("production", false, "let --measure run statements on a connection saved as production")
	fl.Usage = func() {
		fmt.Fprint(stderr, checkUsage)
		fl.PrintDefaults()
	}
	// Flags may come after the connection and the files too.
	var pos []string
	for rest := args; ; {
		if err := fl.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return checkrun.ExitError
		}
		used := len(rest) - fl.NArg()
		if used > 0 && rest[used-1] == "--" {
			pos = append(pos, fl.Args()...)
			break
		}
		if fl.NArg() == 0 {
			break
		}
		pos, rest = append(pos, fl.Arg(0)), fl.Args()[1:]
	}
	o := checkrun.Options{Params: params, Timeout: *timeout}
	switch *failOn {
	case "risky":
		o.FailOn = check.Warn
	case "bad":
		o.FailOn = check.Bad
	default:
		return bad(fmt.Errorf("--fail-on is risky or bad, not %q", *failOn))
	}
	switch *format {
	case "":
		*format = "text"
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			*format = "github"
		} else if termWidth(stdout) >= checkrun.MinWidth {
			*format = "cards"
		}
	case "cards", "text", "json", "github":
	default:
		return bad(fmt.Errorf("--format is cards, text, json or github, not %q", *format))
	}
	if err := style.SetCards(*cards); err != nil {
		return bad(err)
	}
	if err := style.Configure(*theme); err != nil {
		return bad(err)
	}
	if *timeout <= 0 {
		return bad(errors.New("--timeout must be more than zero"))
	}
	if *maxTime < 0 {
		return bad(errors.New("--max-time must be more than zero"))
	}
	o.Measure, o.MaxTime = *measured || *maxTime > 0, *maxTime
	o.Bounds.Limit = max(10*time.Second, 2*o.MaxTime)
	if len(pos) < 2 {
		fl.Usage()
		return checkrun.ExitError
	}
	files, err := sqlFiles(pos[1:])
	if err != nil {
		return bad(err)
	}
	p, password, err := checkTarget(pos[0])
	if err != nil {
		return bad(err)
	}
	if *ssh != "" {
		p.SSH = *ssh
	}
	if o.Measure && p.Env == profile.Production && !*production {
		return bad(fmt.Errorf("%s is production, and --measure runs the statements there: add --production if that is what you want", p.Name))
	}
	p.ReadOnly = true
	ctx := context.Background()
	c, err := connect.Open(ctx, p, password)
	if err != nil {
		return bad(err)
	}
	defer c.Close()
	var items []checkrun.Item
	for _, f := range files {
		var src []byte
		name := f
		if f == "-" {
			name = checkrun.Stdin
			src, err = io.ReadAll(stdin)
		} else {
			src, err = os.ReadFile(f)
		}
		if err != nil {
			return bad(err)
		}
		items = append(items, checkrun.Read(name, strings.TrimPrefix(string(src), "\ufeff"), c.DB.Dialect)...)
	}
	rs, err := checkrun.Run(ctx, c.DB, items, o)
	if err != nil {
		return bad(err)
	}
	switch *format {
	case "json":
		if err := checkrun.JSON(stdout, rs); err != nil {
			return bad(err)
		}
	case "cards":
		width := termWidth(stdout)
		if width == 0 {
			width = 100
		}
		checkrun.Cards(stdout, rs, width)
	case "github":
		checkrun.Text(stdout, rs)
		checkrun.GitHub(stdout, rs)
	default:
		checkrun.Text(stdout, rs)
	}
	return checkrun.Tally(rs).Exit()
}

// termWidth is how wide the terminal w writes to is; 0 when it is none.
func termWidth(w io.Writer) int {
	f, ok := w.(*os.File)
	if !ok || !term.IsTerminal(f.Fd()) {
		return 0
	}
	width, _, err := term.GetSize(f.Fd())
	if err != nil {
		return 0
	}
	return width
}

// checkTarget finds the connection named arg, and its password. It asks
// nothing: there may be nobody to answer.
func checkTarget(arg string) (profile.Profile, string, error) {
	saved, loadErr := profile.Load(profile.Path())
	if p, ok := profile.Find(saved, arg); ok {
		if p.Password == profile.Keychain {
			pw, err := secret.System.Get(p.Name)
			if err != nil && !errors.Is(err, secret.ErrNotFound) {
				return p, "", fmt.Errorf("the password of %s: %w", p.Name, err)
			}
			return p, pw, nil // without one, PGPASSWORD and the like may do
		}
		return p, "", nil
	}
	t, err := conn.Parse(arg)
	if err != nil {
		if !strings.ContainsAny(arg, ":/.") {
			if loadErr != nil {
				return profile.Profile{}, "", loadErr
			}
			return profile.Profile{}, "", fmt.Errorf("no saved connection called %q (%s)", arg, profile.Path())
		}
		return profile.Profile{}, "", err
	}
	p := profile.Defaults(profile.Profile{URL: t.URL(), Password: profile.FromEnv})
	if t.Driver == conn.SQLite {
		p.Password = profile.None
	}
	return p, conn.Password(arg), nil
}

// sqlFiles are the files named, with each folder's .sql files in its
// place.
func sqlFiles(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		if a == "-" {
			out = append(out, a)
			continue
		}
		fi, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			out = append(out, a)
			continue
		}
		var in []string
		err = filepath.WalkDir(a, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(path), ".sql") {
				in = append(in, path)
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		if len(in) == 0 {
			return nil, fmt.Errorf("no .sql files in %s", a)
		}
		sort.Strings(in)
		out = append(out, in...)
	}
	return out, nil
}
