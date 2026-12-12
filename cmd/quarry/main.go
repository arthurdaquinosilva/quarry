// Command quarry is a terminal UI for SQL databases that explains what it
// shows.
package main

import (
	_ "github.com/arthurdaquinosilva/tuikit/termsetup" // first: see its doc

	"flag"
	"fmt"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/ui"
	"github.com/arthurdaquinosilva/tuikit/style"
)

var version = "dev"

func main() {
	theme := flag.String("theme", "", "colour `theme`: "+strings.Join(style.Names(), ", ")+" (default dark; mono under NO_COLOR)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), `usage: quarry [flags] [database]

database is a connection string or a SQLite file:
  postgres://user@host:5432/db   mysql://user@host:3306/db   sqlite:app.db   app.db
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
		fmt.Fprintln(os.Stderr, "quarry:", err)
		os.Exit(2)
	}
	opts := ui.Options{Version: version}
	if flag.NArg() > 0 {
		t, err := conn.Parse(flag.Arg(0))
		if err != nil {
			fmt.Fprintln(os.Stderr, "quarry:", err)
			os.Exit(2)
		}
		opts.Target = &t
	}
	if _, err := tea.NewProgram(ui.New(opts), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run(); err != nil {
		fmt.Fprintln(os.Stderr, "quarry:", err)
		os.Exit(1)
	}
}
