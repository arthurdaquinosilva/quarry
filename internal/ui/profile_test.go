package ui

import (
	"strings"
	"testing"
)

func TestProfileKey(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select id, country from customers;", "ctrl+r", "l", "p")
	f := frame(m)
	for _, want := range []string{"Profile: country", "rows", "nulls", "distinct", "Most common", "esc closes"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	m = press(m, "esc")
	if m.(Model).q().profile != nil {
		t.Error("esc did not close it")
	}
	if !strings.Contains(frame(press(m, "h", "p")), "a key could be made of it") {
		t.Errorf("id is not seen as unique:\n%s", frame(m))
	}
}
