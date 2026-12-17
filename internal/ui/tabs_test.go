package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/quarry/internal/settings"
	tea "github.com/charmbracelet/bubbletea"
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

// TestSwitchTabsVi goes through tabs left in every state, with one esc.
func TestSwitchTabsVi(t *testing.T) {
	base := func() tea.Model {
		m := press(demoModel(t, 120, 40), "ctrl+v", "i", "type:select 1;", "ctrl+t", "i", "type:select 2;", "ctrl+t", "i", "type:select 3;", "esc")
		if len(m.(Model).queries) != 3 || m.(Model).qi != 2 {
			t.Fatal("setup")
		}
		return m
	}
	for name, keys := range map[string][]string{
		"brackets": {"]", "]", "[", "[", "["},
		"gt":       {"g", "t", "g", "t", "g", "T", "g", "T", "g", "T"},
	} {
		m := press(base(), keys...)
		if m.(Model).qi != 1 {
			t.Errorf("%s: tab %d, want 1", name, m.(Model).qi)
		}
		for i, q := range m.(Model).queries {
			if want := fmt.Sprintf("select %d;", i+1); q.ed.Text() != want || q.ed.Mode() != editor.Normal {
				t.Errorf("%s: tab %d has %q in %s", name, i, q.ed.Text(), q.ed.Mode())
			}
		}
	}
	// Where vi waits for a character, or types, the brackets are its own.
	m := press(base(), "0", "r", "]")
	if q := m.(Model).q(); m.(Model).qi != 2 || q.ed.Text() != "]elect 3;" {
		t.Errorf("r]: tab %d, %q", m.(Model).qi, q.ed.Text())
	}
	m = press(base(), "i", "]")
	if q := m.(Model).q(); m.(Model).qi != 2 || !strings.Contains(q.ed.Text(), "]") {
		t.Errorf("insert ]: tab %d, %q", m.(Model).qi, q.ed.Text())
	}
	// From the result, after the second esc, as from the editor.
	m = press(base(), "esc", "]", "]")
	if mm := m.(Model); mm.qi != 1 || mm.q().focus == focusEditor {
		t.Errorf("from the result: tab %d", mm.qi)
	}
}
