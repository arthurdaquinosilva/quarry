package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// Several characters in one key message are text, even when they spell a
// key's name.
func TestBurstIsText(t *testing.T) {
	m := demoModel(t, 120, 40)
	for _, chunk := range []string{"delete", " from orders where ", "end", " = 1;\nselect 2"} {
		var cmd tea.Cmd
		m, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(chunk)})
		m = drive(m, cmd)
	}
	if got := m.(Model).q().ed.Text(); got != "delete from orders where end = 1;\nselect 2" {
		t.Fatalf("%q", got)
	}
	// Outside the editor they are keys, one by one: "jj" moves down twice.
	m = press(demoModel(t, 120, 40), "type:select id from customers;", "ctrl+r")
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("jj")})
	if pos := m.(Model).q().row.Pos; pos != 2 {
		t.Errorf("row %d", pos)
	}
}
