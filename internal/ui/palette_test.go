package ui

import (
	"strings"
	"testing"
)

func TestPalette(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select id from customers where id < 3;", "ctrl+p")
	if m.(Model).palette == nil || !strings.Contains(frame(m), "Commands") {
		t.Fatalf("no palette:\n%s", frame(m))
	}
	m = press(m, "type:run statement", "enter")
	q := m.(Model).q()
	if m.(Model).palette != nil || q.err != nil || q.res == nil {
		t.Fatalf("did not run: %v", q.err)
	}
	m = press(m, "ctrl+p", "type:format", "enter")
	if got := m.(Model).q().ed.Text(); !strings.HasPrefix(got, "SELECT id\nFROM customers") {
		t.Errorf("did not format: %q", got)
	}
	m = press(m, "ctrl+p", "type:activity", "enter")
	if m.(Model).tab != tabActivity {
		t.Errorf("tab %v", m.(Model).tab)
	}
	m = press(m, "ctrl+p", "type:nothing like this", "enter")
	if m.(Model).palette != nil || m.(Model).tab != tabActivity {
		t.Errorf("an empty match did something")
	}
	if !strings.Contains(frame(press(m, "ctrl+p", "type:zzz")), "no command has those words") {
		t.Errorf("no empty text")
	}
}
