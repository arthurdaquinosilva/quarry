package ui

import (
	"database/sql"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// gridOn runs stmt and leaves the cursor in the grid.
func gridOn(m tea.Model, stmt string) tea.Model {
	return press(m, "esc", "1", "e", "ctrl+u", "type:"+stmt, "ctrl+r")
}

func execSQL(t *testing.T, path string, stmts ...string) {
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, s := range stmts {
		if _, err := d.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
}

func str(t *testing.T, path, query string) string {
	d, _ := sql.Open("sqlite", path)
	defer d.Close()
	var s sql.NullString
	if err := d.QueryRow(query).Scan(&s); err != nil {
		t.Fatal(err)
	}
	if !s.Valid {
		return "NULL"
	}
	return s.String
}

func TestEditCells(t *testing.T) {
	m, path := privateDemo(t, false)
	execSQL(t, path, `create table notes (id integer primary key, title text not null, body text, n integer)`,
		`insert into notes values (1, 'one', 'first', 10), (2, 'two', null, 20), (3, 'three', 'third', 30)`)
	m = gridOn(press(m, "esc", "2", "R"), "select id, title, body, n from notes order by id;")
	m = press(m, "l", "c")
	if p := m.(Model).prompt; p == nil || p.in.Value() != "one" || !strings.Contains(p.label, "title") {
		t.Fatalf("prompt %+v note %q", p, m.(Model).note)
	}
	m = press(m, "ctrl+u", "type:uno", "enter")
	m = press(m, "l", "N")    // body = NULL
	m = press(m, "down", "D") // delete row 2
	m = press(m, "down", "l", "c", "ctrl+u", "type:33", "enter")
	f := frame(m)
	if !strings.Contains(f, "3 rows changed, not applied") || !strings.Contains(f, "uno") {
		t.Fatalf("\n%s", f)
	}
	if str(t, path, "select title from notes where id = 1") != "one" {
		t.Fatal("a queued change was written")
	}
	m = press(m, "w")
	f = frame(m)
	for _, want := range []string{"Changes to notes",
		`UPDATE notes SET "title" = 'uno', "body" = NULL WHERE "id" = 1;`,
		`DELETE FROM notes WHERE "id" = 2;`,
		`UPDATE notes SET "n" = 33 WHERE "id" = 3;`,
		"Apply 3 changes to notes in one transaction?"} {
		if !strings.Contains(f, want) {
			t.Errorf("review lacks %q:\n%s", want, f)
		}
	}
	m = press(m, "y")
	if m.(Model).noteErr || !strings.Contains(m.(Model).note, "applied 3 changes") {
		t.Fatalf("note %q", m.(Model).note)
	}
	got := str(t, path, "select group_concat(id || ':' || title || ':' || coalesce(body, 'NULL') || ':' || n, ' ') from notes order by id")
	if got != "1:uno:NULL:10 3:three:third:33" {
		t.Errorf("table: %s", got)
	}
	if m.(Model).q().edits != nil || strings.Contains(frame(m), "not applied") {
		t.Error("changes still queued after applying")
	}
}

// TestEditLostUpdate: a value changed by someone else after it was
// edited stops the apply; the changes stay queued and the card says why.
func TestEditLostUpdate(t *testing.T) {
	m, path := privateDemo(t, false)
	execSQL(t, path, `create table notes (id integer primary key, title text)`, `insert into notes values (1, 'one'), (2, 'two')`)
	m = gridOn(press(m, "esc", "2", "R"), "select * from notes;")
	m = press(m, "l", "c", "ctrl+u", "type:mine", "enter", "down", "c", "ctrl+u", "type:mine too", "enter")
	execSQL(t, path, `update notes set title = 'theirs' where id = 2`)
	m = press(m, "w", "y")
	f := frame(m)
	if !strings.Contains(f, "title changed since you edited it") || !strings.Contains(f, `it is now "theirs"`) {
		t.Fatalf("\n%s", f)
	}
	if str(t, path, "select title from notes where id = 1") != "one" {
		t.Error("part of the transaction was kept")
	}
	if !m.(Model).q().unapplied() {
		t.Error("the changes were dropped")
	}
}

func TestEditRefused(t *testing.T) {
	m, _ := privateDemo(t, false)
	for stmt, want := range map[string]string{
		"select c.name, o.id from customers c join orders o on o.customer_id = c.id;": "one table",
		"select name from customers;":                     "lacks id",
		"select id, upper(name) as shout from customers;": "not a column of customers",
	} {
		g := gridOn(m, stmt)
		if stmt == "select id, upper(name) as shout from customers;" {
			g = press(g, "l")
		}
		g = press(g, "c")
		if g.(Model).prompt != nil || !strings.Contains(g.(Model).note, want) {
			t.Errorf("%s: %q", stmt, g.(Model).note)
		}
	}
	ro, _ := privateDemo(t, true)
	if g := press(gridOn(ro, "select * from customers;"), "c"); !strings.Contains(g.(Model).note, "read-only") {
		t.Errorf("read-only: %q", g.(Model).note)
	}
}

func TestEditGuards(t *testing.T) {
	// Query tabs are shared between copies of a model: one sequence.
	m, _ := privateDemo(t, false)
	first := str(t, demoTarget(t).Database, "select name from customers order by id limit 1")
	m = gridOn(m, "select id, name from customers order by id;")
	m = press(m, "l", "c", "ctrl+u", "type:Changed", "enter")
	if m = press(m, "u"); m.(Model).q().unapplied() {
		t.Error("undo kept the change")
	}
	m = press(m, "c", "ctrl+u", "type:Changed", "enter")
	// Running again, closing the tab or quitting asks first.
	m = press(m, "r")
	if q := m.(Model).question; q == nil || !strings.Contains(q.msg, "Discard 1 change") {
		t.Fatalf("rerun: %+v", q)
	}
	if m = press(m, "n"); !m.(Model).q().unapplied() {
		t.Error("answering no dropped the changes")
	}
	m = press(m, "q")
	if q := m.(Model).question; q == nil || !strings.Contains(q.msg, "Quit and lose them") {
		t.Fatalf("quit: %+v", q)
	}
	m = press(m, "n")
	// Setting the value back to what it was drops the change.
	if m = press(m, "c", "ctrl+u", "type:"+first, "enter"); m.(Model).q().unapplied() {
		t.Error("a value set back to what it was still counts as a change")
	}
}

// TestEditWhileReading: keys typed before the row's values arrive go to
// the prompt, not the grid, and are not overwritten when they arrive; a
// D whose row arrives after the cursor moved marks the row it was pressed
// on.
func TestEditWhileReading(t *testing.T) {
	m, path := privateDemo(t, false)
	execSQL(t, path, `create table notes (id integer primary key, title text)`, `insert into notes values (1, 'one'), (2, 'two'), (3, 'three')`)
	m = gridOn(press(m, "esc", "2", "R"), "select * from notes order by id;")
	m = press(m, "l")
	m, read := m.Update(keyMsg("c"))
	if m.(Model).prompt == nil {
		t.Fatal("the prompt waits for the row")
	}
	m = press(m, "ctrl+u", "type:typed D fast")
	m = drive(m, read)
	if v := m.(Model).prompt.in.Value(); v != "typed D fast" {
		t.Fatalf("prompt %q", v)
	}
	m = press(m, "enter")
	m, read = m.Update(keyMsg("down"))
	m = drive(m, read)
	m, read = m.Update(keyMsg("D"))
	m = press(m, "down")
	m = drive(m, read)
	e := m.(Model).q().edits
	if e.rows[0].set[1] == nil || *e.rows[0].set[1] != "typed D fast" || !e.rows[1].delete || e.rows[2] != nil {
		t.Fatalf("%+v", e.rows)
	}
}
