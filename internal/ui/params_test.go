package ui

import (
	"strings"
	"testing"
)

func TestParamsAreAsked(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select id, name from customers where id = :id and name <> :name;", "ctrl+r")
	p := m.(Model).prompt
	if p == nil || !strings.Contains(p.label, ":id (1 of 2)") {
		t.Fatalf("no prompt: %+v", p)
	}
	m = press(m, "type:2", "enter", "type:x' or 1=1 --", "enter")
	q := m.(Model).q()
	if q.err != nil || q.ran.Text != "select id, name from customers where id = 2 and name <> 'x'' or 1=1 --'" {
		t.Fatalf("ran %q: %v", q.ran.Text, q.err)
	}
	if n := q.res.Len(); n != 1 {
		t.Errorf("%d rows", n)
	}
	// The values are offered again; esc runs nothing.
	m = press(m, "esc", "ctrl+r")
	if p := m.(Model).prompt; p == nil || p.in.Value() != "2" {
		t.Fatalf("not offered again: %+v", p)
	}
	m = press(m, "esc")
	if m.(Model).prompt != nil || !strings.Contains(m.(Model).note, "not run") {
		t.Errorf("esc: %q", m.(Model).note)
	}
}
