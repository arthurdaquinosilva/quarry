package ui

import (
	"context"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/arthurdaquinosilva/quarry/internal/complete"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
)

// completion is the list of suggestions open under the cursor.
type completion struct {
	items []complete.Item
	sel   int
	from  int // the column the word being completed starts at
	// chosen: opened with ctrl+space, or moved through with the arrows.
	// Only then does enter accept; a list that opened by itself while
	// typing must not swallow the enter that ends a line.
	chosen bool
}

// compRows is the most suggestions shown at once.
const compRows = 6

// openCompletion suggests what may come at the cursor. Typing opens it
// only once a word has two letters or follows a dot; ctrl+space (explicit)
// opens it anywhere.
func (m Model) openCompletion(q *queryTab, explicit bool) tea.Cmd {
	q.comp = nil
	if m.cat == nil {
		return nil
	}
	if cmd, ok := m.completeValue(q, explicit); ok {
		return cmd
	}
	word, from := q.ed.WordBefore()
	if !explicit {
		row, col := q.ed.Cursor()
		line := []rune(q.ed.Line(row))
		dot := from > 0 && from <= len(line) && line[from-1] == '.'
		if len([]rune(word)) < 2 && !dot || col != from+len([]rune(word)) {
			return nil
		}
	}
	text, off := q.ed.Text(), q.ed.Offset()
	start, end := 0, len(text)
	if st, ok := sqltext.At(text, off, m.db.Dialect); ok && st.Start <= off {
		start, end = st.Start, max(st.End, off)
	}
	items := complete.Suggest(m.cat, m.db.Dialect, text[start:end], off-start)
	if len(items) == 0 {
		return nil
	}
	q.comp = &completion{items: items, from: from, chosen: explicit}
	return nil
}

type valuesMsg struct {
	tab    int
	key    string
	values []string
}

// completeValue offers the values of the column whose string the cursor
// is in (status = 'ne): read once a column, in the background, then
// narrowed as the string grows. ok is false outside such a string.
func (m Model) completeValue(q *queryTab, explicit bool) (tea.Cmd, bool) {
	text, off := q.ed.Text(), q.ed.Offset()
	start, end := 0, len(text)
	if st, ok := sqltext.At(text, off, m.db.Dialect); ok && st.Start <= off {
		start, end = st.Start, max(st.End, off)
	}
	slot, ok := complete.ValueSlot(m.cat, m.db.Dialect, text[start:end], off-start)
	if !ok {
		return nil, false
	}
	key := slot.Table.Schema + "\x00" + slot.Table.Name + "\x00" + slot.Column
	vs, known := m.values[key]
	if !known {
		d, id, t, col := m.db, q.id, slot.Table, slot.Column
		return func() tea.Msg {
			vs, _ := d.ColumnValues(context.Background(), t, col, "")
			if vs == nil {
				vs = []string{}
			}
			return valuesMsg{id, key, vs}
		}, true
	}
	items := complete.ValueItems(vs, slot.Typed)
	if len(items) == 0 {
		return nil, true
	}
	_, col := q.ed.Cursor()
	q.comp = &completion{items: items, from: max(0, col-len([]rune(slot.Typed))), chosen: explicit}
	return nil, true
}

func (m Model) updateValues(msg valuesMsg) (Model, tea.Cmd) {
	m.values[msg.key] = msg.values
	if q := m.q(); q.id == msg.tab && q.focus == focusEditor && q.ed.Typing() {
		return m, m.openCompletion(q, false)
	}
	return m, nil
}

// completionKey handles a key while the list is open; ok is false for
// keys it leaves to the editor.
func (m Model) completionKey(msg tea.KeyMsg) (Model, tea.Cmd, bool) {
	q := m.q()
	c := q.comp
	switch msg.String() {
	case "down", "ctrl+n":
		c.sel, c.chosen = (c.sel+1)%len(c.items), true
	case "up", "ctrl+p":
		c.sel, c.chosen = (c.sel+len(c.items)-1)%len(c.items), true
	case "enter":
		if !c.chosen {
			q.comp = nil
			return m, nil, false
		}
		q.ed.Replace(c.from, c.items[c.sel].Insert)
		q.comp = nil
	case "tab":
		q.ed.Replace(c.from, c.items[c.sel].Insert)
		q.comp = nil
	case "esc":
		q.comp = nil
	default:
		return m, nil, false
	}
	return m, nil, true
}

// drawCompletion lays the list over the editor's lines, below the cursor
// or above it when there is no room below.
func (m Model) drawCompletion(q *queryTab, lines []string, inner int) []string {
	c := q.comp
	row, col := q.ed.ScreenCursor()
	if w, _ := q.ed.WordBefore(); w != "" { // the list lines up with the word's start
		col = max(0, col-ansi.StringWidth(w))
	}
	n := min(compRows, len(c.items))
	top := c.sel - n + 1
	top = max(0, min(top, len(c.items)-n))
	labelW, detailW := 0, 0
	for _, it := range c.items[top : top+n] {
		labelW = max(labelW, ansi.StringWidth(it.Label))
		detailW = max(detailW, ansi.StringWidth(it.Detail))
	}
	boxW := min(inner, labelW+detailW+4)
	if col+boxW > inner {
		col = max(0, inner-boxW)
	}
	y := row + 1
	if y+n > len(lines) {
		y = row - n
	}
	if y < 0 {
		y, n = row+1, max(0, min(n, len(lines)-row-1))
	}
	out := append([]string(nil), lines...)
	for i := 0; i < n; i++ {
		it := c.items[top+i]
		label := layout.Fit(" "+it.Label, labelW+2)
		detail := layout.Fit(it.Detail+" ", max(0, boxW-labelW-2))
		var item string
		if top+i == c.sel {
			item = style.Selected().Render(label + detail)
		} else {
			item = style.Tile().Inherit(style.S.Text).Render(label) + style.Tile().Inherit(style.S.Muted).Render(detail)
		}
		item = layout.Fit(item, boxW)
		left := ansi.Truncate(out[y+i], col, "")
		left += strings.Repeat(" ", max(0, col-ansi.StringWidth(left)))
		out[y+i] = left + item
	}
	return out
}
