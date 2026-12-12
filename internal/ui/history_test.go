package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/history"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
)

// histModel is quarry on the demo database with its own history and
// saved-queries folder.
func histModel(t testing.TB) (tea.Model, string, string) {
	dir := t.TempDir()
	hist, saved := filepath.Join(dir, "history.jsonl"), filepath.Join(dir, "queries")
	p := demoProfile(t)
	var m tea.Model = New(Options{Version: "test", Start: &p, Tick: -1, Keychain: &secret.Memory{},
		History: history.Open(hist), SavedDir: saved})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 36})
	m = drive(m, m.Init())
	t.Cleanup(func() { m.(Model).Close() })
	return m, hist, saved
}

func TestHistoryRecordsAndFinds(t *testing.T) {
	m, path, _ := histModel(t)
	m = press(m, "type:select name from customers where id = 7;", "ctrl+r", "e")
	m = press(m, "ctrl+u", "type:select 'hunter2' as password;", "ctrl+r", "e")
	m = press(m, "ctrl+u", "type:select nope;", "ctrl+r")
	data, _ := os.ReadFile(path)
	if strings.Count(string(data), "\n") != 3 || strings.Contains(string(data), "hunter2") || !strings.Contains(string(data), "no such column") {
		t.Fatalf("history file:\n%s", data)
	}
	h := press(m, "alt+h")
	f := frame(h)
	for _, want := range []string{"History", "3 of 3", "select name from customers where id = 7", "'•••' as password", "✕"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	h = press(h, "type:customers")
	if n := len(h.(Model).hist.items); n != 1 {
		t.Fatalf("%d found", n)
	}
	in := press(h, "enter")
	if in.(Model).hist != nil || !strings.HasSuffix(in.(Model).q().ed.Text(), "select name from customers where id = 7;") {
		t.Errorf("editor: %q", in.(Model).q().ed.Text())
	}
	if c := press(m, "alt+h", "esc"); c.(Model).hist != nil {
		t.Error("esc did not close")
	}
}

func TestSaveQuery(t *testing.T) {
	m, _, dir := histModel(t)
	m = press(m, "type:select count(*) from orders;", "alt+s", "type:order count", "enter")
	if _, err := os.Stat(filepath.Join(dir, "order count.sql")); err != nil {
		t.Fatal(err)
	}
	m = press(m, "alt+s", "type:Order Count", "enter")
	if q := m.(Model).question; q == nil || !strings.Contains(q.msg, "Replace") {
		t.Fatalf("no question before replacing: %+v", q)
	}
	h := press(m, "y", "alt+h")
	if !strings.Contains(frame(h), "★") || !strings.Contains(frame(h), "order count") {
		t.Fatalf("\n%s", frame(h))
	}
	d := press(h, "ctrl+d", "y")
	if list, _ := history.ListSaved(dir); len(list) != 0 {
		t.Errorf("not deleted: %+v", list)
	}
	_ = d
}
