package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/quarry/internal/settings"
)

func TestTabsComeBack(t *testing.T) {
	dir := t.TempDir()
	open := func() tea.Model {
		p := demoProfile(t)
		var m tea.Model = New(Options{Version: "test", Start: &p, Tick: -1, Keychain: &secret.Memory{}, TabsDir: dir, Settings: settings.Defaults()})
		m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
		return drive(m, m.Init())
	}
	m := press(open(), "type:select 1;", "ctrl+t", "type:select 2;\nselect 3;", "up")
	m.(Model).Close()
	m = open()
	defer m.(Model).Close()
	mm := m.(Model)
	if len(mm.queries) != 2 || mm.qi != 1 || mm.queries[0].ed.Text() != "select 1;" || mm.queries[1].ed.Text() != "select 2;\nselect 3;" {
		t.Fatalf("tabs: %d, at %d", len(mm.queries), mm.qi)
	}
	if r, _ := mm.q().ed.Cursor(); r != 0 {
		t.Errorf("cursor on line %d", r)
	}
	if !strings.Contains(mm.note, "2 tabs") {
		t.Errorf("note %q", mm.note)
	}
	// The sessions are open: the restored tabs run.
	m = press(m, "ctrl+r")
	if q := m.(Model).q(); q.err != nil || q.res == nil {
		t.Errorf("run: %v", q.err)
	}
}
