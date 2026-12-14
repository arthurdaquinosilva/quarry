package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/connect"
	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/schemadiff"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// diffState is a comparison of the open connection's schema with another
// connection's, and the migration between them.
type diffState struct {
	other   profile.Profile
	loading bool
	err     error
	mine    *schemadiff.Snapshot // the open connection's
	theirs  *schemadiff.Snapshot // the other's
	reverse bool                 // false: make mine like theirs
	renames map[string]bool      // the suggested renames chosen
	changes []schemadiff.Change
	cur     widget.Cursor
}

type diffLoadedMsg struct {
	other        profile.Profile
	mine, theirs *schemadiff.Snapshot
	err          error
}

// want and have are the schemas the migration starts from and aims at.
func (d *diffState) want() *schemadiff.Snapshot {
	if d.reverse {
		return d.mine
	}
	return d.theirs
}

func (d *diffState) have() *schemadiff.Snapshot {
	if d.reverse {
		return d.theirs
	}
	return d.mine
}

func (d *diffState) compute() {
	d.changes, d.err = schemadiff.DiffWith(d.want(), d.have(), schemadiff.Options{Renames: d.renames})
	d.cur = widget.Cursor{}
}

// toggleRename makes the selected change's suggested renames, or undoes
// them, and keeps the selection on what they became.
func (d *diffState) toggleRename(rows int) bool {
	if len(d.changes) == 0 {
		return false
	}
	keys := d.changes[d.cur.Pos].Renames
	if len(keys) == 0 {
		return false
	}
	if d.renames == nil {
		d.renames = map[string]bool{}
	}
	all := true
	for _, k := range keys {
		all = all && d.renames[k]
	}
	for _, k := range keys {
		if all {
			delete(d.renames, k)
		} else {
			d.renames[k] = true
		}
	}
	d.compute()
	for i, c := range d.changes {
		for _, k := range c.Renames {
			if k == keys[0] {
				d.cur.Move(i, len(d.changes), rows)
				return true
			}
		}
	}
	return true
}

// pickToCompare shows the connections, to choose the one to compare with.
func (m Model) pickToCompare() (Model, tea.Cmd) {
	m.picking, m.comparing = true, true
	m.picker = widget.Cursor{}
	return m, nil
}

// compareWith connects to p, reads both schemas and closes p again: the
// comparison keeps only what it read.
func (m Model) compareWith(p profile.Profile) (Model, tea.Cmd) {
	m.picking, m.comparing = false, false
	if p == m.prof {
		m.note, m.noteErr = "that is the open connection: pick another to compare with", true
		return m, nil
	}
	m.diff = &diffState{other: p, loading: true}
	m.tab = tabSchema
	switch p.Password {
	case profile.Keychain:
		if p.Name != "" {
			ks := m.keychain()
			return m, func() tea.Msg {
				pw, err := ks.Get(p.Name)
				if errors.Is(err, secret.ErrNotFound) {
					return diffPasswordMsg{p}
				}
				if err != nil {
					return diffLoadedMsg{other: p, err: err}
				}
				return m.snapshots(p, pw)()
			}
		}
	case profile.Prompt:
		return m.askDiffPassword(p)
	}
	return m, m.snapshots(p, "")
}

type diffPasswordMsg struct{ p profile.Profile }

func (m Model) askDiffPassword(p profile.Profile) (Model, tea.Cmd) {
	in := newInput()
	in.Prompt = ""
	in.EchoMode = textinput.EchoPassword
	in.EchoCharacter = '•'
	in.Placeholder = "password for " + p.Label()
	in.Focus()
	m.prompt = &prompt{label: "compare with " + safe.Line(p.Label()) + ": password", in: in,
		done: func(m Model, pw string) (Model, tea.Cmd) { return m, m.snapshots(p, pw) },
		cancel: func(m Model) Model {
			m.diff = nil
			return m
		}}
	return m, nil
}

func (m Model) snapshots(p profile.Profile, pw string) tea.Cmd {
	opener := m.opts.Open
	if opener == nil {
		opener = connect.Open
	}
	mine, label := m.db, m.prof.Label()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		c, err := opener(ctx, p, pw)
		if err != nil {
			return diffLoadedMsg{other: p, err: err}
		}
		defer c.Close()
		theirs, err := c.DB.Snapshot(ctx, "")
		if err != nil {
			return diffLoadedMsg{other: p, err: fmt.Errorf("%s: %w", p.Label(), err)}
		}
		ms, err := mine.Snapshot(ctx, "")
		if err != nil {
			return diffLoadedMsg{other: p, err: err}
		}
		ms.Label, theirs.Label = label, p.Label()
		return diffLoadedMsg{other: p, mine: ms, theirs: theirs}
	}
}

func (m Model) updateDiff(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case diffPasswordMsg:
		if m.diff != nil && m.diff.other == msg.p {
			return m.askDiffPassword(msg.p)
		}
	case diffLoadedMsg:
		d := m.diff
		if d == nil || d.other != msg.other {
			return m, nil
		}
		d.loading, d.err, d.mine, d.theirs = false, msg.err, msg.mine, msg.theirs
		if d.err == nil {
			d.compute()
		}
	}
	return m, nil
}

func (m Model) diffRows() int {
	_, bh := chrome.BodySize(m.w, m.h)
	return widget.TableRows(bh, 1)
}

func (m Model) diffKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	d := m.diff
	n, rows := len(d.changes), m.diffRows()
	switch msg.String() {
	case "esc", "=":
		m.diff = nil
	case "down", "j":
		d.cur.Move(1, n, rows)
	case "up", "k":
		d.cur.Move(-1, n, rows)
	case "pgdown":
		d.cur.Move(rows, n, rows)
	case "pgup":
		d.cur.Move(-rows, n, rows)
	case "s":
		if d.mine != nil {
			d.reverse = !d.reverse
			d.renames = nil // named the other way round now
			d.compute()
		}
	case "r":
		if d.mine != nil && !d.toggleRename(rows) {
			m.note = "r renames where a dropped and an added column or table look alike: this change is not one"
		}
	case "w":
		if d.mine != nil {
			return m.writeMigration()
		}
	case "e":
		if d.mine != nil {
			return m.migrationToEditor()
		}
	}
	return m, nil
}

func (m Model) migration() string {
	d := m.diff
	return schemadiff.Migration(d.want(), d.have(), d.changes, time.Now())
}

// migrationToEditor puts the migration in a new query tab, to read and
// run as a script (ctrl+g), when it is for the open connection.
func (m Model) migrationToEditor() (Model, tea.Cmd) {
	d := m.diff
	if d.reverse {
		m.note, m.noteErr = "this migration is for "+safe.Line(d.other.Label())+", not the open connection: w writes it to a file", true
		return m, nil
	}
	if len(d.changes) == 0 {
		m.note = "the schemas match: nothing to run"
		return m, nil
	}
	q := m.newQuery(m.migration())
	q.name = "Migration"
	q.ed.SetOffset(0)
	m.tab = tabQuery
	m.note, m.noteErr = "read it, then ctrl+g runs it as a script, asking before what destroys data", false
	return m, m.openSession(q)
}

// writeMigration asks where to write the migration.
func (m Model) writeMigration() (Model, tea.Cmd) {
	d := m.diff
	in := newInput()
	in.Prompt = ""
	in.SetValue(fmt.Sprintf("migration-%s-%s.sql", fileStem(strings.ReplaceAll(d.have().Label, " ", "")), time.Now().Format("20060102-1504")))
	in.CursorEnd()
	in.Focus()
	text := m.migration()
	m.prompt = &prompt{label: "write the migration to", in: in, done: func(m Model, v string) (Model, tea.Cmd) {
		if strings.TrimSpace(v) == "" {
			return m, nil
		}
		path := expandPath(v)
		write := func(m Model) (Model, tea.Cmd) {
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				m.note, m.noteErr = err.Error(), true
				return m, nil
			}
			m.note, m.noteErr = "wrote "+tildePath(path), false
			return m, nil
		}
		if _, err := os.Stat(path); err == nil {
			m.question = &question{msg: tildePath(path) + " exists. Replace it?", yes: write}
			return m, nil
		}
		return write(m)
	}}
	return m, nil
}

func (m Model) diffView(w, h int) (string, []string) {
	d := m.diff
	inner := widget.CardInner(w)
	wrap := func(st interface{ Render(...string) string }, s string, width int) []string {
		var out []string
		for _, l := range format.Wrap(s, width) {
			out = append(out, st.Render(l))
		}
		return out
	}
	back := []string{chrome.Hint("esc", "back"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	switch {
	case d.loading:
		body := []string{style.S.Muted.Render("reading both schemas: " + safe.Line(m.prof.Label()) + " and " + safe.Line(d.other.Label()) + "…")}
		return widget.Card("Compare", "", body, w, h, true), back
	case d.err != nil:
		body := wrap(style.FG(colBad()), safe.Line(d.err.Error()), inner)
		return widget.Card("Compare", "", body, w, h, true), back
	}
	want, have := d.want(), d.have()
	destroys := 0
	for _, c := range d.changes {
		if c.Destroys {
			destroys++
		}
	}
	title := fmt.Sprintf("Make %s like %s", safe.Line(have.Label), safe.Line(want.Label))
	hints := []string{chrome.Hint("↑↓", "select")}
	if len(d.changes) > 0 {
		if ch := d.changes[min(d.cur.Pos, len(d.changes)-1)]; len(ch.Renames) > 0 {
			if strings.Contains(ch.Text, " renamed to ") {
				hints = append(hints, chrome.Hint("r", "drop and add instead"))
			} else {
				hints = append(hints, chrome.Hint("r", "rename instead"))
			}
		}
	}
	hints = append(hints, chrome.Hint("s", "swap sides"), chrome.Hint("w", "write the migration"))
	if !d.reverse && len(d.changes) > 0 {
		hints = append(hints, chrome.Hint("e", "to the editor"))
	}
	hints = append(hints, back...)
	if len(d.changes) == 0 {
		body := []string{style.FG(colOK()).Render("✓ ") + style.S.Big.Render("The schemas match"), ""}
		body = append(body, wrap(style.S.Muted, "Tables, columns, keys, constraints, indexes, views and enum types are the same. Functions, sequences, other types and grants are not compared.", inner)...)
		return widget.Card(title, "", body, w, h, true), hints
	}
	lw := max(40, w*11/20)
	if w-lw < 30 {
		lw = w
	}
	t := widget.Table{
		Columns: []widget.Column{
			{ID: 0, Title: "", Width: 1},
			{ID: 1, Title: "Object", Width: 14, Prio: 1},
			{ID: 2, Title: "Change", Width: 20, Flex: true},
		},
		Rows:   len(d.changes),
		Cursor: d.cur,
		Above:  []string{style.S.Muted.Render(title)},
		Cell: func(i int, c widget.Column, sel bool) string {
			ch := d.changes[i]
			switch c.ID {
			case 0:
				if ch.Destroys {
					if sel {
						return "!"
					}
					return style.FG(colBad()).Render("!")
				}
				return ""
			case 1:
				if sel {
					return safe.Line(ch.Object)
				}
				return style.S.Text.Render(safe.Line(ch.Object))
			}
			if sel {
				return safe.Line(ch.Text)
			}
			return style.S.Subtle.Render(safe.Line(ch.Text))
		},
	}
	info := plural(len(d.changes), "change")
	if destroys > 0 {
		info += " · " + style.FG(colBad()).Render(fmt.Sprintf("%d destroy data", destroys))
	}
	left := t.Render("Differences", style.S.Muted.Render(info), lw, h, true)
	if lw == w {
		return left, hints
	}
	return layout.Row(left, m.changeCard(w-lw-layout.GapX, h)), hints
}

func (m Model) changeCard(w, h int) string {
	d := m.diff
	inner := widget.CardInner(w)
	ch := d.changes[min(d.cur.Pos, len(d.changes)-1)]
	var body []string
	for _, l := range format.Wrap(safe.Line(ch.Text), inner) {
		body = append(body, style.S.Bold.Render(l))
	}
	if ch.Destroys {
		body = append(body, style.FG(colBad()).Render("destroys data"))
	}
	if ch.Note != "" {
		body = append(body, "")
		for _, l := range format.Wrap(safe.Line(ch.Note), inner) {
			body = append(body, style.S.Muted.Render(l))
		}
	}
	body = append(body, "")
	var lines []string
	for _, s := range ch.SQL {
		for _, l := range strings.Split(s+";", "\n") {
			lines = append(lines, format.Wrap(safe.Line(l), inner)...)
		}
	}
	body = append(body, editor.Highlight(strings.Join(lines, "\n"), m.db.Dialect)...)
	return widget.Card(safe.Line(ch.Object), "", body, w, h, false)
}
