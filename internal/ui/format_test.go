package ui

import "testing"

func TestFormatKey(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select 1;\nselect id, name from customers where id = 1 and name like 'A%';", "ctrl+q")
	want := "select 1;\nSELECT id, name\nFROM customers\nWHERE id = 1\n  AND name LIKE 'A%';"
	if got := m.(Model).q().ed.Text(); got != want {
		t.Fatalf("got\n%s", got)
	}
	m = press(m, "ctrl+z")
	if got := m.(Model).q().ed.Text(); got != "select 1;\nselect id, name from customers where id = 1 and name like 'A%';" {
		t.Fatalf("undo: %q", got)
	}
}
