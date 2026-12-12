package ui

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
)

// privateDemo is quarry on a copy of the demo database of its own, which
// a test may write to.
func privateDemo(t *testing.T, readOnly bool) (tea.Model, string) {
	data, err := os.ReadFile(demoTarget(t).Database)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "shop.db")
	os.WriteFile(path, data, 0o600)
	tg, _ := conn.Parse("sqlite:" + path)
	p := profile.Defaults(profile.Profile{URL: tg.URL(), ReadOnly: readOnly})
	return demoModelAs(t, 140, 36, p), path
}

func rowCount(t *testing.T, path, query string) int {
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n int
	if err := d.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// findTable selects a table in the schema browser.
func findTable(m tea.Model, name string) tea.Model {
	return press(m, "esc", "2", "/", "ctrl+u", "type:"+name, "enter", "down")
}

func TestExportGrid(t *testing.T) {
	m, db := privateDemo(t, false)
	out := filepath.Join(t.TempDir(), "paid.csv")
	m = press(m, "type:select id, name from customers order by id;", "ctrl+r")
	m = press(m, "x")
	if p := m.(Model).prompt; p == nil || p.in.Value() != "customers.csv" {
		t.Fatalf("prompt: %+v", m.(Model).prompt)
	}
	m = press(m, "ctrl+u", "type:"+out, "enter")
	if m.(Model).job != nil || m.(Model).noteErr {
		t.Fatalf("note: %s", m.(Model).note)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if lines[0] != "id,name" || len(lines)-1 != rowCount(t, db, "select count(*) from customers") {
		t.Errorf("%d lines, head %q", len(lines), lines[0])
	}
	if !strings.Contains(m.(Model).note, "exported") || !strings.Contains(m.(Model).note, "paid.csv") {
		t.Errorf("note %q", m.(Model).note)
	}
	// Exporting again asks before replacing.
	m = press(m, "x", "ctrl+u", "type:"+out, "enter")
	if q := m.(Model).question; q == nil || !strings.Contains(q.msg, "Replace") {
		t.Fatal("no question before replacing a file")
	}
	// A filtered result exports as shown.
	press(m, "n", "/", "type:id <= 3", "enter", "x", "ctrl+u", "type:"+out, "enter", "y")
	data, _ = os.ReadFile(out)
	if n := strings.Count(string(data), "\n"); n != 4 {
		t.Errorf("filtered export has %d lines:\n%s", n, data)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(out), ".*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestExportRefusesWrites(t *testing.T) {
	m, _ := privateDemo(t, false)
	m = press(m, "type:update customers set name = name where id = 1 returning id;", "ctrl+r", "x")
	if !m.(Model).noteErr || m.(Model).prompt != nil {
		t.Errorf("exported a write: %q", m.(Model).note)
	}
}

func TestExportAndImportTable(t *testing.T) {
	m, db := privateDemo(t, false)
	dir := t.TempDir()
	for _, ext := range []string{"parquet", "jsonl", "csv"} {
		file := filepath.Join(dir, "customers."+ext)
		m = press(findTable(m, "customers"), "x", "ctrl+u", "type:"+file, "enter")
		if m.(Model).noteErr {
			t.Fatalf("%s: %s", ext, m.(Model).note)
		}
		c2 := "c_" + ext
		m = press(m, "esc", "1", "e", "ctrl+u", "type:create table "+c2+" as select * from customers where 0;", "ctrl+r")
		m = press(m, "esc", "2", "R")
		m = press(findTable(m, c2), "i", "type:"+file, "enter")
		q := m.(Model).question
		if q == nil || !strings.Contains(q.msg, "Import customers."+ext+" into "+c2) || !strings.Contains(q.msg, "all rows or none") {
			t.Fatalf("%s: question %+v, note %q", ext, q, m.(Model).note)
		}
		m = press(m, "y")
		if m.(Model).noteErr || !strings.Contains(m.(Model).note, "imported") {
			t.Fatalf("%s: %q", ext, m.(Model).note)
		}
		same := rowCount(t, db, "select count(*) from (select * from customers except select * from "+c2+")")
		if n := rowCount(t, db, "select count(*) from "+c2); n != rowCount(t, db, "select count(*) from customers") || same != 0 {
			t.Errorf("%s: %d rows imported, %d differ", ext, n, same)
		}
	}
}

func TestImportRefused(t *testing.T) {
	ro, _ := privateDemo(t, true)
	if m := press(findTable(ro, "customers"), "i"); m.(Model).prompt != nil || !strings.Contains(m.(Model).note, "read-only") {
		t.Errorf("read-only: %q", m.(Model).note)
	}
	m, _ := privateDemo(t, false)
	bad := filepath.Join(t.TempDir(), "x.csv")
	os.WriteFile(bad, []byte("nope,nada\n1,2\n"), 0o600)
	m = press(findTable(m, "customers"), "i", "type:"+bad, "enter")
	if m.(Model).question != nil || !strings.Contains(m.(Model).note, "no column") {
		t.Errorf("no matching columns: %q", m.(Model).note)
	}
	m = press(m, "i", "type:"+filepath.Join(t.TempDir(), "missing.csv"), "enter")
	if !m.(Model).noteErr {
		t.Error("a missing file was not reported")
	}
}

func TestFromTable(t *testing.T) {
	for in, want := range map[string]string{
		"select * from customers where id = 1": "customers",
		`select * from shop."Order Items" o`:   "shop.Order Items",
		"select * from a join b on true":       "",
		"select * from a, b":                   "",
		"select 1":                             "",
	} {
		if got := fromTable(in, 0); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}
