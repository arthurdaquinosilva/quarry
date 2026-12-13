package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/safe"
)

// toTable selects the table called name in the Schema view.
func toTable(t *testing.T, m tea.Model, name string) tea.Model {
	t.Helper()
	mm := m.(Model)
	for i, it := range mm.schema.items {
		if it.table != nil && it.table.Name == name {
			mm.schema.cur.Pos = i
			return mm
		}
	}
	t.Fatalf("no table %s", name)
	return m
}

func TestRelations(t *testing.T) {
	m := demoModel(t, 150, 40)
	m = press(m, "esc", "2")
	m = press(toTable(t, m, "orders"), "r")
	f := frame(m)
	if os.Getenv("SHOW") != "" {
		t.Log("\n" + f)
	}
	for _, want := range []string{"orders", "customers", "order_items", "● id", "→ customer_id", "◀"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	// Walk to the selected neighbour, and back.
	first := m.(Model).neighbours(m.(Model).er.center)[0].table.Name
	m = press(m, "enter")
	if c := m.(Model).er.center.Name; c != first {
		t.Fatalf("walked to %s, not %s", c, first)
	}
	m = press(m, "esc")
	if c := m.(Model).er.center.Name; c != "orders" {
		t.Fatalf("back to %s", c)
	}
	for _, ext := range []string{"md", "dot"} {
		out := filepath.Join(t.TempDir(), "erd."+ext)
		m = press(m, "x", "ctrl+u", "type:"+out, "enter")
		data, err := os.ReadFile(out)
		if err != nil || !strings.Contains(string(data), "customers") {
			t.Errorf("%s: %v\n%s", ext, err, data)
		}
	}
	m = press(m, "esc")
	if m.(Model).er != nil {
		t.Error("esc did not close the diagram")
	}
}

func TestRelationsSizes(t *testing.T) {
	if os.Getenv("SHOW") == "" {
		t.Skip()
	}
	for _, sz := range [][2]int{{80, 24}, {100, 30}} {
		m := press(toTable(t, press(demoModel(t, sz[0], sz[1]), "esc", "2"), "orders"), "r")
		t.Log("\n" + frame(m))
	}
}

// TestRelationsMany: a table referenced by more tables than fit, one of
// them itself, with names that are hostile text.
func TestRelationsMany(t *testing.T) {
	m, path := privateDemo(t, false)
	stmts := []string{"create table hub (id integer primary key, parent integer references hub(id))"}
	for i := range 12 {
		stmts = append(stmts, fmt.Sprintf("create table \"spoke\x1b[31m%02d\" (id integer primary key, hub_id integer references hub(id))", i))
	}
	execSQL(t, path, stmts...)
	m = press(m, "esc", "2", "R")
	m = press(toTable(t, m, "hub"), "r")
	for range 11 {
		m = press(m, "down")
	}
	f := frame(m)
	if os.Getenv("SHOW") != "" {
		t.Log("\n" + f)
	}
	if strings.Contains(f, "\x1b[31m") {
		t.Error("a control sequence from a table name reached the screen")
	}
	if !strings.Contains(f, "above") || !strings.Contains(f, "spoke") {
		t.Errorf("the selected neighbour scrolled out of sight:\n%s", f)
	}
	sel := m.(Model).neighbours(m.(Model).er.center)[m.(Model).er.sel]
	if !strings.Contains(f, safe.Line(sel.name)) {
		t.Errorf("selected %q not drawn:\n%s", sel.name, f)
	}
}

func TestJoin(t *testing.T) {
	for _, c := range []struct{ a, b, want rune }{
		{' ', '─', '─'}, {'┐', '─', '┬'}, {'─', '│', '┼'}, {'┘', '┐', '┤'}, {'└', '┌', '├'}, {'◀', '─', '◀'},
	} {
		if got := join(c.a, c.b); got != c.want {
			t.Errorf("join(%c, %c) = %c, want %c", c.a, c.b, got, c.want)
		}
	}
}

// TestSizesArriveLater: SQLite's sizes, read after connecting, show in
// the Schema view.
func TestSizesArriveLater(t *testing.T) {
	f := frame(press(demoModel(t, 120, 30), "esc", "2"))
	if !strings.Contains(f, "MiB") {
		t.Errorf("no sizes:\n%s", f)
	}
}
