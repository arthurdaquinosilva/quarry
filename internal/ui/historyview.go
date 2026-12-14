package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/quarry/internal/history"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// histPicker lists the saved queries, then the history, newest first,
// narrowed as you type.
type histPicker struct {
	saved   []history.Saved
	entries []history.Entry
	items   []histItem // what the filter keeps
	find    textinput.Model
	cur     widget.Cursor
	err     error
}

type histItem struct {
	saved *history.Saved
	entry *history.Entry
}

func (it histItem) sql() string {
	if it.saved != nil {
		return it.saved.SQL
	}
	return it.entry.SQL
}

// record writes a statement to the history in the background.
func (m Model) record(e history.Entry) tea.Cmd {
	h := m.opts.History
	if h == nil || m.db == nil {
		return nil
	}
	e.Conn, e.At = m.prof.Label(), time.Now()
	d := m.db.Dialect
	return func() tea.Msg {
		if err := h.Add(e, d); err != nil {
			return noteMsg{"history: " + err.Error(), true}
		}
		return nil
	}
}

// noteMsg sets the footer's note from a command.
type noteMsg struct {
	text string
	err  bool
}

func (m Model) openHistory() (Model, tea.Cmd) {
	p := &histPicker{find: newInput()}
	p.find.Prompt = ""
	p.find.Placeholder = "words of a statement, a name or a connection"
	p.find.Focus()
	if m.opts.SavedDir != "" {
		p.saved, p.err = history.ListSaved(m.opts.SavedDir)
	}
	if m.opts.History != nil && p.err == nil {
		p.entries, p.err = m.opts.History.Load()
	}
	m.hist = p
	m.filterHistory()
	return m, textinput.Blink
}

func (m *Model) filterHistory() {
	p := m.hist
	words := strings.Fields(strings.ToLower(p.find.Value()))
	match := func(parts ...string) bool {
		all := strings.ToLower(strings.Join(parts, "\x00"))
		for _, w := range words {
			if !strings.Contains(all, w) {
				return false
			}
		}
		return true
	}
	p.items = p.items[:0]
	for i := range p.saved {
		if match(p.saved[i].Name, p.saved[i].SQL) {
			p.items = append(p.items, histItem{saved: &p.saved[i]})
		}
	}
	for i := range p.entries {
		if match(p.entries[i].SQL, p.entries[i].Conn) {
			p.items = append(p.items, histItem{entry: &p.entries[i]})
		}
	}
	p.cur.Move(0, len(p.items), m.histRows())
}

func (m Model) histRows() int {
	_, bh := chrome.BodySize(m.w, m.h)
	return widget.TableRows(bh, 1)
}

func (m Model) histKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	p := m.hist
	n, rows := len(p.items), m.histRows()
	switch msg.String() {
	case "esc":
		if p.find.Value() != "" {
			p.find.SetValue("")
			m.filterHistory()
			return m, nil
		}
		m.hist = nil
		return m, nil
	case "down", "ctrl+n":
		p.cur.Move(1, n, rows)
		return m, nil
	case "up", "ctrl+p":
		p.cur.Move(-1, n, rows)
		return m, nil
	case "pgdown":
		p.cur.Move(rows, n, rows)
		return m, nil
	case "pgup":
		p.cur.Move(-rows, n, rows)
		return m, nil
	case "enter":
		if p.cur.Pos < n {
			m = m.insertStatement(p.items[p.cur.Pos].sql())
			m.hist = nil
		}
		return m, nil
	case "ctrl+d":
		if p.cur.Pos < n && p.items[p.cur.Pos].saved != nil {
			s := *p.items[p.cur.Pos].saved
			m.question = &question{msg: fmt.Sprintf("Delete the saved query %q?", s.Name), yes: func(m Model) (Model, tea.Cmd) {
				if err := history.Delete(s); err != nil {
					m.note, m.noteErr = err.Error(), true
					return m, nil
				}
				m.note, m.noteErr = "deleted "+s.Name, false
				return m.openHistory()
			}}
		}
		return m, nil
	}
	var cmd tea.Cmd
	before := p.find.Value()
	p.find, cmd = p.find.Update(msg)
	if p.find.Value() != before {
		p.cur = widget.Cursor{}
		m.filterHistory()
	}
	return m, cmd
}

// insertStatement puts sql in the editor of the active tab: in place of
// an empty editor, or after what is there, with the cursor on it.
func (m Model) insertStatement(sql string) Model {
	q := m.q()
	sql = strings.TrimSpace(sql)
	if !strings.HasSuffix(sql, ";") {
		sql += ";"
	}
	text := q.ed.Text()
	if strings.TrimSpace(text) == "" {
		q.ed.SetText(sql)
		q.ed.SetOffset(0)
	} else {
		q.ed.SetOffset(len(text))
		lead := "\n\n"
		if strings.HasSuffix(text, "\n\n") {
			lead = ""
		} else if strings.HasSuffix(text, "\n") {
			lead = "\n"
		}
		q.ed.Insert(lead + sql)
		q.ed.SetOffset(len(text) + len(lead))
	}
	q.focus = focusEditor
	m.tab = tabQuery
	return m
}

// saveQuery asks for a name and saves the statement under the cursor.
func (m Model) saveQuery() (Model, tea.Cmd) {
	if m.opts.SavedDir == "" {
		m.note, m.noteErr = "no folder for saved queries", true
		return m, nil
	}
	q := m.q()
	d := sqltext.Postgres
	if m.db != nil {
		d = m.db.Dialect
	}
	st, ok := sqltext.At(q.ed.Text(), q.ed.Offset(), d)
	if !ok {
		m.note, m.noteErr = "nothing to save here", false
		return m, nil
	}
	in := newInput()
	in.Prompt, in.Placeholder = "", "top customers by revenue"
	in.Focus()
	dir, sql := m.opts.SavedDir, st.Text
	save := func(m Model, name string) (Model, tea.Cmd) {
		n, err := history.Save(dir, name, sql)
		if err != nil {
			m.note, m.noteErr = err.Error(), true
		} else {
			m.note, m.noteErr = "saved "+n+": ctrl+l finds it", false
		}
		return m, nil
	}
	m.prompt = &prompt{label: "save as", in: in, done: func(m Model, name string) (Model, tea.Cmd) {
		if strings.TrimSpace(name) == "" {
			return m, nil
		}
		if list, _ := history.ListSaved(dir); list != nil {
			for _, s := range list {
				if strings.EqualFold(s.Name, strings.TrimSpace(name)) {
					m.question = &question{msg: fmt.Sprintf("Replace the saved query %q?", s.Name),
						yes: func(m Model) (Model, tea.Cmd) { return save(m, name) }}
					return m, nil
				}
			}
		}
		return save(m, name)
	}}
	return m, textinput.Blink
}

func (m Model) historyView(w, h int) (string, []string) {
	p := m.hist
	hints := []string{chrome.Hint("↑↓", "select"), chrome.Hint("enter", "to the editor"), chrome.Hint("ctrl+d", "delete saved"), chrome.Hint("esc", "close")}
	lw := max(40, w*3/5)
	if w-lw < 30 {
		lw = w
	}
	now := time.Now()
	t := widget.Table{
		Columns: []widget.Column{
			{ID: 0, Title: "", Width: 8, Right: true},
			{ID: 1, Title: "Statement", Width: 16, Flex: true},
			{ID: 2, Title: "Where", Width: 12, Prio: 1},
		},
		Rows:   len(p.items),
		Cursor: p.cur,
		Above:  []string{style.S.Muted.Render("find ") + inputView(p.find)},
		Empty:  "nothing yet: statements you run, and queries you save with ctrl+s, appear here",
		Cell: func(i int, c widget.Column, sel bool) string {
			it := p.items[i]
			paint := func(st lipgloss.Style, v string) string {
				if sel {
					return v
				}
				return st.Render(v)
			}
			switch c.ID {
			case 0:
				if it.saved != nil {
					return paint(style.FG(style.C.Accent), "★")
				}
				mark := ""
				if it.entry.Err != "" {
					mark = paint(style.FG(colBad()), "✕ ")
				}
				return mark + paint(style.S.Muted, ago(now.Sub(it.entry.At)))
			case 1:
				text := oneLine(safe.Line(it.sql()))
				if it.saved != nil {
					return paint(style.S.Bold, safe.Line(it.saved.Name)) + paint(style.S.Muted, "  "+text)
				}
				return paint(style.S.Text, text)
			case 2:
				if it.entry != nil {
					return paint(style.S.Subtle, safe.Line(it.entry.Conn))
				}
			}
			return ""
		},
	}
	info := fmt.Sprintf("%d of %d", len(p.items), len(p.saved)+len(p.entries))
	left := t.Render("History", info, lw, h, true)
	if lw == w {
		return left, hints
	}
	return layout.Row(left, m.histCard(w-lw-layout.GapX, h)), hints
}

// ago is how long ago something happened, in a few characters.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d d", int(d.Hours()/24))
}

func (m Model) histCard(w, h int) string {
	p := m.hist
	inner := widget.CardInner(w)
	if p.err != nil {
		return widget.Card("Statement", "", strings.Split(style.FG(colBad()).Width(inner).Render(p.err.Error()), "\n"), w, h, false)
	}
	if p.cur.Pos >= len(p.items) {
		var body []string
		where := []string{}
		if m.opts.History != nil {
			where = append(where, "History: "+tildePath(m.opts.History.Path()))
		}
		if m.opts.SavedDir != "" {
			where = append(where, "Saved queries: "+tildePath(m.opts.SavedDir)+", one .sql file each")
		}
		for _, l := range where {
			body = append(body, strings.Split(style.S.Muted.Width(inner).Render(l), "\n")...)
		}
		return widget.Card("Statement", "", body, w, h, false)
	}
	it := p.items[p.cur.Pos]
	var body []string
	row := func(k, v string) {
		body = append(body, style.S.Muted.Render(layout.Fit(k, 8))+style.S.Text.Render(layout.Fit(v, inner-8)))
	}
	title := "Statement"
	if it.saved != nil {
		title = safe.Line(it.saved.Name)
		row("saved", it.saved.Mod.Format("2006-01-02 15:04"))
		row("file", tildePath(it.saved.Path))
	} else {
		e := it.entry
		row("ran", e.At.Local().Format("2006-01-02 15:04:05"))
		row("on", safe.Line(e.Conn))
		res := took(time.Duration(e.Ms * float64(time.Millisecond)))
		if e.Rows >= 0 {
			res += ", " + plural64(e.Rows, "row") + " changed"
		}
		row("took", res)
		if e.Err != "" {
			body = append(body, strings.Split(style.FG(colBad()).Width(inner).Render(safe.Line(e.Err)), "\n")...)
		}
	}
	body = append(body, "")
	d := sqltext.Postgres
	if m.db != nil {
		d = m.db.Dialect
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(it.sql(), "\n"), "\n") {
		lines = append(lines, format.Wrap(safe.Line(strings.ReplaceAll(l, "\t", "    ")), inner)...)
	}
	body = append(body, editor.Highlight(strings.Join(lines, "\n"), d)...)
	return widget.Card(title, "", body, w, h, false)
}

// tildePath writes a path under the home folder with ~.
func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.Join("~", rel)
		}
	}
	return p
}
