package editor

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

func keys(e *Editor, ks ...string) {
	for _, k := range ks {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "backspace":
			msg = tea.KeyMsg{Type: tea.KeyBackspace}
		case "left":
			msg = tea.KeyMsg{Type: tea.KeyLeft}
		case "up":
			msg = tea.KeyMsg{Type: tea.KeyUp}
		case "home":
			msg = tea.KeyMsg{Type: tea.KeyHome}
		case "ctrl+z":
			msg = tea.KeyMsg{Type: tea.KeyCtrlZ}
		case "ctrl+y":
			msg = tea.KeyMsg{Type: tea.KeyCtrlY}
		case "ctrl+k":
			msg = tea.KeyMsg{Type: tea.KeyCtrlK}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		e.Key(msg, 10)
	}
}

func TestTyping(t *testing.T) {
	e := New("")
	keys(e, "select 1", "enter", "from t")
	if e.Text() != "select 1\nfrom t" {
		t.Fatalf("text %q", e.Text())
	}
	keys(e, "home", "ctrl+k")
	if e.Text() != "select 1\n" {
		t.Fatalf("after ctrl+k %q", e.Text())
	}
	keys(e, "ctrl+z")
	if e.Text() != "select 1\nfrom t" {
		t.Fatalf("undo gave %q", e.Text())
	}
	keys(e, "ctrl+y")
	if e.Text() != "select 1\n" {
		t.Fatalf("redo gave %q", e.Text())
	}
	// Typing a word undoes as one step.
	e = New("")
	keys(e, "a", "b", "c", " ", "d")
	keys(e, "ctrl+z")
	if e.Text() != "abc " {
		t.Errorf("undo of typing left %q", e.Text())
	}
}

func TestIndentAndTabs(t *testing.T) {
	e := New("")
	keys(e, "tab", "select", "enter", "x")
	if e.Text() != "    select\n    x" {
		t.Fatalf("auto-indent: %q", e.Text())
	}
	keys(e, "backspace", "backspace")
	if e.Text() != "    select\n" {
		t.Fatalf("backspace through the indent: %q", e.Text())
	}
}

func TestPasteAndOffsets(t *testing.T) {
	e := New("")
	e.Insert("select 'é'\r\nfrom t;\tx\x1b")
	if e.Text() != "select 'é'\nfrom t;    x" {
		t.Fatalf("paste %q", e.Text())
	}
	if e.Offset() != len(e.Text()) {
		t.Errorf("offset %d of %d", e.Offset(), len(e.Text()))
	}
	e.SetOffset(strings.Index(e.Text(), "from"))
	if r, c := e.Cursor(); r != 1 || c != 0 {
		t.Errorf("SetOffset put the cursor at %d:%d", r, c)
	}
	if l, c := e.LineCol(strings.Index(e.Text(), "'") + 3); l != 0 || c != 9 {
		t.Errorf("LineCol after é = %d:%d", l, c)
	}
	w, from := New("select cust").WordBefore()
	if w != "cust" || from != 7 {
		t.Errorf("WordBefore = %q at %d", w, from)
	}
}

func TestView(t *testing.T) {
	e := New("select 1;\nselect 'a' -- x\nfrom t;")
	o := ViewOptions{Dialect: sqltext.Postgres, Focused: true, Error: -1}
	st, _ := sqltext.At(e.Text(), e.Offset(), sqltext.Postgres)
	o.Mark.Start, o.Mark.End = st.Start, st.End
	lines := e.View(30, 5, o)
	if len(lines) != 5 {
		t.Fatalf("%d lines", len(lines))
	}
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "1   select 1;") || !strings.Contains(plain, "2 ▎ select 'a'") || !strings.Contains(plain, "3 ▎ from t;") {
		t.Errorf("view:\n%s", plain)
	}
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > 30 {
			t.Errorf("line %q is %d wide", l, w)
		}
	}
	// A long line scrolls to keep the cursor in view.
	e = New(strings.Repeat("x", 100))
	for _, l := range e.View(30, 1, o) {
		if w := ansi.StringWidth(l); w > 30 {
			t.Errorf("long line drawn %d wide", w)
		}
	}
}
