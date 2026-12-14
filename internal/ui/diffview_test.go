package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
)

// compareModel is quarry on a copy of the demo database ("dev"), with a
// second copy saved as "next" whose schema has moved on.
func compareModel(t *testing.T) (tea.Model, string) {
	return compareModelWith(t, `alter table customers add column phone text`,
		`create table coupons (code text primary key, percent integer not null check (percent between 1 and 100))`,
		`create index customers_country on customers (country)`)
}

// compareModelWith is compareModel, with next changed by stmts.
func compareModelWith(t *testing.T, stmts ...string) (tea.Model, string) {
	data, err := os.ReadFile(demoTarget(t).Database)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dev, next := filepath.Join(dir, "dev.db"), filepath.Join(dir, "next.db")
	os.WriteFile(dev, data, 0o600)
	os.WriteFile(next, data, 0o600)
	execSQL(t, next, stmts...)
	url := func(p string) string { tg, _ := conn.Parse("sqlite:" + p); return tg.URL() }
	start := profile.Defaults(profile.Profile{Name: "dev", URL: url(dev), Env: profile.Development})
	other := profile.Defaults(profile.Profile{Name: "next", URL: url(next), Env: profile.Staging})
	var m tea.Model = New(Options{Version: "test", Start: &start, Profiles: []profile.Profile{start, other}, Tick: -1, Keychain: &secret.Memory{}})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 36})
	m = drive(m, m.Init())
	t.Cleanup(func() { m.(Model).Close() })
	return m, dev
}

// pick selects the connection called name in the picker.
func pick(m tea.Model, name string) tea.Model {
	for i, p := range m.(Model).list() {
		if p.Name == name {
			mm := m.(Model)
			mm.picker.Pos = i
			return mm
		}
	}
	return m
}

func TestCompareAndMigrate(t *testing.T) {
	m, dev := compareModel(t)
	m = press(m, "esc", "2", "=")
	if !m.(Model).comparing || !strings.Contains(frame(m), "Compare dev with") {
		t.Fatalf("\n%s", frame(m))
	}
	m = press(pick(m, "next"), "enter")
	f := frame(m)
	for _, want := range []string{"Make dev like next", "coupons", "table added", "customers", "table changed (phone added)", "rebuilt"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	// The other way round would drop what dev lacks.
	if r := frame(press(m, "s")); !strings.Contains(r, "Make next like dev") || !strings.Contains(r, "destroy data") {
		t.Errorf("swapped:\n%s", r)
	}
	if e := press(m, "e"); e.(Model).tab == tabQuery || !strings.Contains(e.(Model).note, "migration is for next") {
		t.Errorf("a migration for the other connection went to the editor: %q", e.(Model).note)
	}
	m = press(m, "s") // back: make dev like next
	out := filepath.Join(t.TempDir(), "m.sql")
	m = press(m, "w", "ctrl+u", "type:"+out, "enter")
	if data, _ := os.ReadFile(out); !strings.Contains(string(data), "CREATE TABLE coupons") || !strings.Contains(string(data), "PRAGMA foreign_key_check") {
		t.Fatalf("written:\n%s", data)
	}
	m = press(m, "e")
	if m.(Model).tab != tabQuery || !strings.Contains(m.(Model).q().ed.Text(), "-- Migration: make dev like next") {
		t.Fatalf("editor: %q", m.(Model).q().ed.Text())
	}
	m = press(m, "alt+r")
	if q := m.(Model).question; q != nil {
		m = press(m, "y")
	}
	if err := m.(Model).q().err; err != nil {
		t.Fatalf("running the migration: %v", err)
	}
	if n := rowCount(t, dev, "select count(*) from customers where phone is null"); n != rowCount(t, dev, "select count(*) from customers") || n == 0 {
		t.Errorf("customers after the migration: %d", n)
	}
	m = press(m, "esc", "2", "=")
	m = press(pick(m, "next"), "enter")
	if !strings.Contains(frame(m), "The schemas match") {
		for _, c := range m.(Model).diff.changes {
			t.Errorf("after migrating: %s: %s\n%v", c.Object, c.Text, c.SQL)
		}
	}
}

func TestCompareRename(t *testing.T) {
	m, dev := compareModelWith(t, `alter table customers rename column country to country_code`)
	before := rowCount(t, dev, "select count(*) from customers where country is not null")
	m = press(pick(press(m, "esc", "2", "="), "next"), "enter")
	d := m.(Model).diff
	at := -1
	for i, c := range d.changes {
		if c.Object == "customers" && len(c.Renames) > 0 {
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("no rename offered:\n%s", frame(m))
	}
	mm := m.(Model)
	mm.diff.cur.Pos = at
	if f := frame(mm); !strings.Contains(f, "maybe renamed") || !strings.Contains(f, "rename instead") || !strings.Contains(f, "destroy data") {
		t.Errorf("before r:\n%s", f)
	}
	m = press(mm, "r")
	if f := frame(m); !strings.Contains(f, "country renamed to country_code") || strings.Contains(f, "destroy data") || !strings.Contains(f, "drop and add instead") {
		t.Errorf("after r:\n%s", f)
	}
	m = press(m, "r")
	if f := frame(m); !strings.Contains(f, "rename instead") || !strings.Contains(f, "destroy data") {
		t.Errorf("r again did not undo it:\n%s", f)
	}
	m = press(m, "r", "e", "alt+r")
	if q := m.(Model).question; q != nil {
		m = press(m, "y")
	}
	if err := m.(Model).q().err; err != nil {
		t.Fatalf("running the migration: %v", err)
	}
	if n := rowCount(t, dev, "select count(*) from customers where country_code is not null"); n != before || n == 0 {
		t.Errorf("countries kept: %d of %d", n, before)
	}
	m = press(pick(press(m, "esc", "2", "="), "next"), "enter")
	if len(m.(Model).diff.changes) != 0 {
		t.Errorf("after migrating: %s", frame(m))
	}
}
