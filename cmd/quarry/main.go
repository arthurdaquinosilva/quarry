// Command quarry is a terminal UI for SQL databases that explains what it
// shows.
package main

import (
	_ "github.com/arthurdaquinosilva/tuikit/termsetup" // first: see its doc

	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/demo"
	"github.com/arthurdaquinosilva/quarry/internal/ui"
	"github.com/arthurdaquinosilva/tuikit/style"
)

var version = "dev"

func main() {
	theme := flag.String("theme", "", "colour `theme`: "+strings.Join(style.Names(), ", ")+" (default dark; mono under NO_COLOR)")
	readOnly := flag.Bool("read-only", false, "refuse every statement that writes, and ask the server to refuse them too")
	demoDB := flag.Bool("demo", false, "open a made-up shop database (SQLite, in a temporary folder)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), `usage: quarry [flags] [database]

database is a connection string or a SQLite file:
  postgres://user@host:5432/db?sslmode=require   mysql://user@host:3306/db?tls=true
  sqlite:app.db   app.db
Put passwords in PGPASSWORD, ~/.pgpass or MYSQL_PWD rather than on the command
line, where other users can see them in the process list.

flags:
`)
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("quarry", version)
		return
	}
	if err := style.Configure(*theme); err != nil {
		fail(2, err)
	}
	opts := ui.Options{Version: version}
	var dbOpts db.Options
	dbOpts.ReadOnly = *readOnly
	var target string
	switch {
	case *demoDB:
		path, cleanup, err := demo.Temp()
		if err != nil {
			fail(1, fmt.Errorf("making the demo database: %w", err))
		}
		defer cleanup()
		target = "sqlite:" + path
	case flag.NArg() > 0:
		target = flag.Arg(0)
	}
	if target != "" {
		t, err := conn.Parse(target)
		if err != nil {
			fail(2, err)
		}
		if t.HasPass {
			fmt.Fprintln(os.Stderr, "quarry: the connection string holds a password, which other users can see in the process list; prefer PGPASSWORD, ~/.pgpass or MYSQL_PWD")
		}
		dbOpts.Password = conn.Password(target)
		opts.Target = &t
		opts.Open = func(ctx context.Context) (*db.DB, error) { return db.Open(ctx, t, dbOpts) }
	}
	m, err := tea.NewProgram(ui.New(opts), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	if fm, ok := m.(ui.Model); ok {
		fm.Close()
	}
	if err != nil {
		fail(1, err)
	}
}

func fail(code int, err error) {
	fmt.Fprintln(os.Stderr, "quarry:", err)
	os.Exit(code)
}
