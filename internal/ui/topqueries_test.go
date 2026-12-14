package ui

import (
	"strings"
	"testing"
)

func TestTopQueriesPane(t *testing.T) {
	m := press(demoModel(t, 120, 40), "esc", "4", "t")
	if !m.(Model).top.on || !strings.Contains(frame(m), "SQLite keeps no statistics") {
		t.Fatalf("no pane:\n%s", frame(m))
	}
	m = press(m, "t")
	if m.(Model).top.on {
		t.Error("t did not go back to the sessions")
	}
}
