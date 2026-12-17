// Command quarry is a terminal UI for SQL databases that explains what it
// shows.
package main

import (
	"errors"
	_ "github.com/arthurdaquinosilva/tuikit/termsetup" // first: see its doc
	"os/signal"
	"runtime/debug"
	"syscall"

	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/connect"
	"github.com/arthurdaquinosilva/quarry/internal/demo"
	"github.com/arthurdaquinosilva/quarry/internal/history"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/settings"
	"github.com/arthurdaquinosilva/quarry/internal/ui"
	"github.com/arthurdaquinosilva/tuikit/style"
)

var version = "dev"

func init() {
	// go install records the module's version in the binary; make sets
	// it with -ldflags instead.
	if version == "dev" {
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			version = bi.Main.Version
		}
	}
}

const usage = `usage: quarry [flags] [connection]
       quarry doctor [flags] connection
       quarry check [flags] connection file.sql...

connection is the name of a saved connection, a connection string or a
SQLite file:
  shop-prod
  postgres://user@host:5432/db?sslmode=verify-full
  mysql://user@host:3306/db?tls=true
  sqlite:app.db   app.db
Without one, quarry lists the saved connections, from
  %s

Leave passwords out of connection strings, where other users can see them
in the process list: quarry asks, and keeps a saved connection's password
in the system keychain. PGPASSWORD, ~/.pgpass and MYSQL_PWD work too.

quarry doctor checks each step of connecting (the name, the tunnel, the
port, the password, TLS, the login) and says which one fails, and why.

quarry check judges the statements of SQL files without running them, and
exits 1 when one is risky: for CI. quarry check -h says more.

flags:
`

func main() {
	fs := flag.NewFlagSet("quarry", flag.ExitOnError)
	theme := fs.String("theme", "", "colour `theme`: "+strings.Join(style.Names(), ", ")+" (default dark; mono under NO_COLOR)")
	cards := fs.String("cards", "", "card `style`: bordered, or filled (a background instead of a border)")
	readOnly := fs.Bool("read-only", false, "refuse every statement that writes, and ask the server to refuse them too")
	env := fs.String("env", "", "the connection's `environment`: production, staging, development or local; production asks before every write")
	ssh := fs.String("ssh", "", "reach the database through an SSH tunnel to `user@host[:port]`")
	demoDB := fs.Bool("demo", false, "open a made-up shop database (SQLite, in a temporary folder)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), usage, profile.Path())
		fs.PrintDefaults()
	}
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "check" {
		os.Exit(runCheck(args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	doctor := len(args) > 0 && args[0] == "doctor"
	if doctor {
		args = args[1:]
	}
	fs.Parse(args)
	if *showVersion {
		fmt.Println("quarry", version)
		return
	}
	if err := style.SetCards(*cards); err != nil {
		fail(2, err)
	}
	if err := style.Configure(*theme); err != nil {
		fail(2, err)
	}
	path := profile.Path()
	saved, loadErr := profile.Load(path)

	var start *profile.Profile
	var urlPassword string
	switch {
	case *demoDB:
		file, cleanup, err := demo.Temp()
		if err != nil {
			fail(1, fmt.Errorf("making the demo database: %w", err))
		}
		defer cleanup()
		start = &profile.Profile{URL: "sqlite:" + file, Env: profile.Local, Password: profile.None}
	case fs.NArg() > 0:
		arg := fs.Arg(0)
		if p, ok := profile.Find(saved, arg); ok {
			start = &p
		} else {
			if loadErr != nil && !strings.ContainsAny(arg, ":/.") {
				fail(2, loadErr)
			}
			t, err := conn.Parse(arg)
			if err != nil {
				if !strings.ContainsAny(arg, ":/.") && len(saved) > 0 {
					fail(2, fmt.Errorf("no saved connection called %q (%s)", arg, path))
				}
				fail(2, err)
			}
			if t.HasPass {
				fmt.Fprintln(os.Stderr, "quarry: the connection string holds a password, which other users can see in the process list; leave it out and quarry will ask")
				urlPassword = conn.Password(arg)
			}
			p := profile.Defaults(profile.Profile{URL: t.URL(), Password: profile.FromEnv})
			if t.Driver == conn.SQLite {
				p.Password = profile.None
			}
			start = &p
		}
	}
	if start != nil {
		if *env != "" {
			start.Env = profile.Env(strings.ToLower(*env))
			if !profile.Valid(start.Env) {
				fail(2, fmt.Errorf("--env is production, staging, development or local"))
			}
		}
		if *ssh != "" {
			start.SSH = *ssh
		}
		start.ReadOnly = start.ReadOnly || *readOnly
	}
	if doctor {
		if start == nil {
			fail(2, fmt.Errorf("doctor checks a connection: quarry doctor <name or connection string>"))
		}
		os.Exit(runDoctor(*start, urlPassword))
	}

	setPath := settings.Path(path)
	set, setErr := settings.Load(setPath)
	opts := ui.Options{Version: version, Start: start, Profiles: saved, ProfilesPath: path,
		History: history.Open(history.StatePath()), SavedDir: history.SavedDir(), TabsDir: history.TabsDir(), Settings: set, SettingsPath: setPath}
	opts.Open = func(ctx context.Context, p profile.Profile, pw string) (*connect.Conn, error) {
		if pw == "" && start != nil && p == *start {
			pw = urlPassword
		}
		return connect.Open(ctx, p, pw)
	}
	model := ui.New(opts)
	if loadErr != nil {
		model = model.WithNote(loadErr.Error(), true)
	} else if setErr != nil {
		model = model.WithNote(setErr.Error(), true)
	}
	var report string
	prog := tea.NewProgram(guarded{model, &report}, tea.WithAltScreen(), tea.WithMouseCellMotion())
	// A closed terminal window or a kill ends quarry as q would, so the
	// tabs are kept and the database let go.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGTERM)
	go func() {
		<-sig
		prog.Quit()
	}()
	m, err := prog.Run()
	if fm, ok := m.(guarded); ok && !errors.Is(err, tea.ErrProgramPanic) {
		fm.Close()
	}
	if errors.Is(err, tea.ErrProgramPanic) {
		if report != "" {
			fail(1, fmt.Errorf("quarry crashed, sorry: the tabs are kept, and what happened is in %s; please attach it to an issue", report))
		}
		fail(1, fmt.Errorf("quarry crashed, sorry: please report it with the message above"))
	}
	if err != nil {
		fail(1, err)
	}
}

func fail(code int, err error) {
	fmt.Fprintln(os.Stderr, "quarry:", err)
	os.Exit(code)
}
