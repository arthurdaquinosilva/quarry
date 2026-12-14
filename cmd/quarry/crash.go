package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/history"
	"github.com/arthurdaquinosilva/quarry/internal/ui"
)

// guarded writes a crash report when Update or View panics, keeps the
// tabs, and lets the panic go on to Bubble Tea, which puts the terminal
// back.
type guarded struct {
	ui.Model
	report *string // where the report was written, for main to say
}

func (g guarded) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	defer g.recover()
	m, cmd := g.Model.Update(msg)
	g.Model = m.(ui.Model)
	return g, cmd
}

func (g guarded) View() string {
	defer g.recover()
	return g.Model.View()
}

func (g guarded) recover() {
	r := recover()
	if r == nil {
		return
	}
	*g.report = writeCrash(r, debug.Stack())
	func() {
		defer func() { _ = recover() }() // the model may be what broke
		g.Model.Close()
	}()
	panic(r)
}

// writeCrash keeps what is needed to find a crash's cause, and returns
// where; "" when it could not be written.
func writeCrash(r any, stack []byte) string {
	dir := filepath.Dir(history.StatePath())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	path := filepath.Join(dir, "crash-"+time.Now().Format("20060102-150405")+".txt")
	report := fmt.Sprintf("quarry %s, %s, %s/%s, %s\n\npanic: %v\n\n%s", version, runtime.Version(), runtime.GOOS, runtime.GOARCH,
		time.Now().Format(time.RFC3339), r, stack)
	if err := os.WriteFile(path, []byte(report), 0o600); err != nil {
		return ""
	}
	return path
}
