package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
)

// writableModel is quarry on a copy of the demo database, with writes
// previewed; it returns the copy's path.
func writableModel(t *testing.T) (tea.Model, string) {
	data, err := os.ReadFile(demoTarget(t).Database)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "shop.db")
	os.WriteFile(path, data, 0o600)
	tg, _ := conn.Parse("sqlite:" + path)
	m := demoModelAs(t, 120, 40, profile.Defaults(profile.Profile{URL: tg.URL()}))
	mm := m.(Model)
	mm.set.PreviewWrites = true
	return mm, path
}

func TestPreviewThenRun(t *testing.T) {
	m, path := writableModel(t)
	names := func() int {
		return rowCount(t, path, "select count(*) from customers where name = upper(name) and id <= 2")
	}
	m = press(m, "type:update customers set name = upper(name) where id <= 2;", "ctrl+r")
	q := m.(Model).q()
	if q.preview == nil || q.preview.p == nil {
		t.Fatalf("no preview: %+v", q.preview)
	}
	f := frame(m)
	for _, want := range []string{"Preview: UPDATE", "Updates 2 rows", "customers", "→", "rolled back", "enter run it"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	if names() != 0 {
		t.Fatal("the preview wrote")
	}
	m = press(m, "esc")
	if m.(Model).q().preview != nil || names() != 0 || !strings.Contains(m.(Model).note, "nothing was written") {
		t.Fatalf("esc: %q", m.(Model).note)
	}
	m = press(m, "ctrl+r", "enter")
	if q := m.(Model).q(); q.err != nil || names() != 2 {
		t.Fatalf("enter did not run it: %v, %d", q.err, names())
	}
	// A failing write fails in the preview, and nothing runs.
	m = press(m, "esc", "i", "ctrl+u", "type:update customers set nope = 1;", "ctrl+r")
	if pv := m.(Model).q().preview; pv == nil || pv.err == nil || !strings.Contains(frame(m), "nothing was written") {
		t.Errorf("a failing preview: %+v\n%s", pv, frame(m))
	}
}

func TestManualCommit(t *testing.T) {
	m, path := writableModel(t)
	mm := m.(Model)
	mm.set.PreviewWrites = false
	m = press(mm, "esc", "T")
	if !m.(Model).set.ManualCommit {
		t.Fatal("T did not turn manual commit on")
	}
	m = press(m, "e", "type:delete from reviews;", "ctrl+r", "y")
	if q := m.(Model).q(); q.err != nil || q.tx != db.TxOpen {
		t.Fatalf("no transaction: %v %v", q.err, q.tx)
	}
	if !strings.Contains(frame(m), "transaction open") {
		t.Errorf("no badge:\n%s", frame(m))
	}
	// Another connection still sees the rows: nothing is committed.
	if rowCount(t, path, "select count(*) from reviews") == 0 {
		t.Fatal("the delete was committed")
	}
	if q := press(m, "esc", "q").(Model).question; q == nil || !strings.Contains(q.msg, "transaction open") {
		t.Errorf("quit did not ask: %+v", q)
	}
	m = press(toGrid(m), "R")
	if q := m.(Model).q(); q.tx != db.TxNone || !strings.Contains(m.(Model).note, "rolled back") {
		t.Fatalf("rollback: %v %q", q.tx, m.(Model).note)
	}
	m = press(toGrid(press(m, "e", "ctrl+r", "y")), "C")
	if m.(Model).q().tx != db.TxNone || rowCount(t, path, "select count(*) from reviews") != 0 {
		t.Errorf("commit: %v %q", m.(Model).q().tx, m.(Model).note)
	}
}

// toGrid moves the tab's focus to the result.
func toGrid(m tea.Model) tea.Model {
	m.(Model).q().focus = focusGrid
	return m
}
