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

func TestSwitchTabs(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select 1;", "ctrl+t", "type:select 2;", "ctrl+t", "type:select 3;")
	for _, c := range []struct {
		key  string
		want int
	}{{"ctrl+n", 0}, {"ctrl+n", 1}, {"esc", 1}, {"]", 2}, {"]", 0}, {"[", 2}, {"ctrl+n", 0}} {
		// Each tab keeps its own focus: leave the editor for [ and ].
		if c.key == "[" || c.key == "]" {
			if m.(Model).q().focus == focusEditor {
				m = press(m, "esc")
			}
		}
		if m = press(m, c.key); m.(Model).qi != c.want {
			t.Fatalf("%s: tab %d, want %d", c.key, m.(Model).qi, c.want)
		}
	}
	// In the editor they are text, and ctrl+n moves through the list.
	m = press(demoModel(t, 120, 40), "ctrl+t", "type:select a[1];")
	if q := m.(Model).q(); m.(Model).qi != 1 || q.ed.Text() != "select a[1];" {
		t.Errorf("typed %q in tab %d", q.ed.Text(), m.(Model).qi)
	}
	m = press(demoModel(t, 120, 40), "ctrl+t", "type:select * from or", "ctrl+space", "ctrl+n")
	if m.(Model).qi != 1 || m.(Model).q().comp == nil {
		t.Errorf("ctrl+n left the list")
	}
}
