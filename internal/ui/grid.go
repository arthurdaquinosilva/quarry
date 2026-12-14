package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/spill"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

func displayWidth(s string) int { return runewidth.StringWidth(s) }

// queryView draws the editor over the result.
func (m Model) queryView(w, h int) (string, []string) {
	q := m.q()
	eh, gh := queryLayout(h)
	o := editor.ViewOptions{Dialect: m.db.Dialect, Focused: q.focus == focusEditor, Error: q.errAt,
		Placeholder: "Write SQL here; ctrl+r runs the statement under the cursor."}
	if st, ok := sqltext.At(q.ed.Text(), q.ed.Offset(), m.db.Dialect); ok {
		o.Mark.Start, o.Mark.End = st.Start, st.End
	}
	lines := q.ed.View(widget.CardInner(w), widget.CardBody(eh), o)
	if q.comp != nil && q.focus == focusEditor {
		lines = m.drawCompletion(q, lines, widget.CardInner(w))
	}
	var info string
	if len(m.queries) > 1 {
		info = style.S.Muted.Render(fmt.Sprintf("‹ %d of %d ›", m.qi+1, len(m.queries)))
	}
	if b := txBadge(q); b != "" {
		if info != "" {
			info = b + style.S.Faint.Render("  ·  ") + info
		} else {
			info = b
		}
	}
	if st := q.ed.ViStatus(); st != "" {
		mode := style.S.Key.Render(safe.Line(st))
		if q.ed.Mode() == editor.Insert {
			mode = style.FG(style.C.Green).Render(st)
		} else if q.ed.Mode() != editor.Normal {
			mode = style.FG(style.C.Purple).Render(st)
		}
		if info != "" {
			info = mode + style.S.Faint.Render("  ·  ") + info
		} else {
			info = mode
		}
	}
	ed := widget.Card(q.name, info, lines, w, eh, q.focus == focusEditor)
	grid := m.resultCard(q, w, gh)

	var hints []string
	if q.focus == focusEditor {
		hints = []string{chrome.Hint("ctrl+r", "run"), chrome.Hint("ctrl+g", "script"), chrome.Hint("ctrl+space", "complete"), chrome.Hint("ctrl+t", "new tab"),
			chrome.Hint("ctrl+w", "close tab"), chrome.Hint("esc", "to the result")}
		switch q.ed.Mode() {
		case editor.Insert:
			if q.ed.Vi() {
				hints[len(hints)-1] = chrome.Hint("esc", "normal mode")
			}
		default:
			hints = []string{chrome.Hint("ctrl+r", "run"), chrome.Hint("i", "insert"), chrome.Hint("v V", "select"), chrome.Hint("/", "search"),
				chrome.Hint("u", "undo"), chrome.Hint("ctrl+v", "vi off"), chrome.Hint("esc", "to the result")}
		}
		if q.comp != nil {
			accept := "tab"
			if q.comp.chosen {
				accept = "tab enter"
			}
			hints = []string{chrome.Hint("↑↓", "choose"), chrome.Hint(accept, "accept"), chrome.Hint("esc", "close")}
		}
	} else if q.edits != nil && q.edits.review {
		hints = []string{chrome.Hint("y", "apply"), chrome.Hint("any key", "back to the rows")}
	} else if q.unapplied() {
		hints = []string{chrome.Hint("↑↓←→", "move"), chrome.Hint("c", "change"), chrome.Hint("N", "NULL"), chrome.Hint("D", "delete row"),
			chrome.Hint("u", "undo"), chrome.Hint("w", "review and apply"), chrome.Hint("U", "discard"), chrome.Hint("?", "all keys")}
	} else {
		hints = []string{chrome.Hint("↑↓←→", "move"), chrome.Hint("enter", "value"), chrome.Hint("s", "sort"),
			chrome.Hint("/", "filter"), chrome.Hint("f", "freeze"), chrome.Hint("x", "export"), chrome.Hint("e", "editor"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	}
	if q.focus != focusEditor {
		hints = append(txHints(q), hints...)
	}
	if q.profile != nil {
		hints = []string{chrome.Hint("esc", "close the profile")}
	}
	if q.preview != nil && !q.preview.running {
		hints = []string{chrome.Hint("enter", "run it"), chrome.Hint("esc", "drop it")}
	}
	if q.running || (q.res != nil && q.res.Fetching()) {
		hints = append([]string{chrome.Hint("ctrl+c", "cancel")}, hints...)
	}
	return layout.Stack(ed, grid), hints
}

// resultCard draws what the tab's statement gave: rows, a count of rows
// changed, an error, or how to start.
func (m Model) resultCard(q *queryTab, w, h int) string {
	focused := q.focus == focusGrid
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, s string) []string { return strings.Split(st.Width(inner).Render(s), "\n") }
	switch {
	case q.preview != nil:
		return m.previewCard(q, w, h)
	case q.script != nil && (q.running || q.err != nil || q.res == nil):
		return m.scriptCard(q, w, h, focused)
	case q.running:
		el := time.Since(q.started)
		body := []string{style.S.Big.Render(took(el)), style.S.Muted.Render("running · ctrl+c cancels it"), ""}
		body = append(body, wrap(style.S.Subtle, oneLine(q.ran.Text))...)
		return widget.Card("Running", style.FG(colWait()).Render("●"), body, w, h, focused)
	case q.err != nil && (q.res == nil || q.res.Len() == 0):
		return widget.Card("Error", "", m.errorBody(q, inner), w, h, focused)
	case q.res == nil:
		body := wrap(style.S.Muted, "Results appear here. Put the cursor in a statement and press ctrl+r; a script's statements end with semicolons, and the one under the cursor is marked ▎ in the margin.")
		return widget.Card("Result", "", body, w, h, focused)
	case len(q.res.Columns) == 0:
		return widget.Card("Done", "", m.execBody(q, inner), w, h, focused)
	case q.edits != nil && q.edits.review:
		return m.editsCard(q, w, h)
	case q.profile != nil:
		return m.profileCard(q, w, h)
	case q.detail:
		return m.valueCard(q, w, h)
	}
	return m.grid(q, w, h, focused)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func (m Model) errorBody(q *queryTab, inner int) []string {
	wrap := func(st lipgloss.Style, s string) []string { return strings.Split(st.Width(inner).Render(s), "\n") }
	body := wrap(style.FG(colBad()), q.err.Error())
	if q.errAt >= 0 {
		l, c := q.ed.LineCol(q.errAt)
		body = append(body, "", style.S.Muted.Render(fmt.Sprintf("at line %d, column %d: underlined in the editor", l+1, c+1)))
	}
	if hint := db.ErrorHint(q.err); hint != "" {
		body = append(body, "")
		body = append(body, wrap(style.S.Subtle, hint)...)
	}
	return body
}

func (m Model) execBody(q *queryTab, inner int) []string {
	n, _ := q.res.Affected()
	in := style.S.Muted.Render("  in " + took(q.res.Took()))
	verb := map[string]string{"UPDATE": "updated", "DELETE": "deleted", "INSERT": "inserted", "MERGE": "merged", "REPLACE": "replaced"}[q.res.Info.Verb]
	var head string
	if verb != "" {
		unit := "rows"
		if n == 1 {
			unit = "row"
		}
		head = style.S.Big.Render(count(n)+" "+unit) + style.S.Muted.Render(" "+verb) + in
	} else {
		head = style.FG(colOK()).Render("✓ ") + style.S.Big.Render(strings.ToUpper(q.res.Info.Verb)) + in
	}
	body := []string{head, ""}
	body = append(body, strings.Split(style.S.Subtle.Width(inner).Render(oneLine(q.ran.Text)), "\n")...)
	return body
}

// grid draws rows under column titles, the selected cell highlighted.
func (m Model) grid(q *queryTab, w, h int, focused bool) string {
	inner := widget.CardInner(w)
	r := q.res
	rows := max(0, widget.CardBody(h)-1)
	cur := q.row
	cur.Scroll(r.Len(), rows)
	vis := q.visibleCols(inner)
	gap := strings.Repeat(" ", widget.TableGap)
	frozenEdge := style.S.Faint.Render(" │")

	var head strings.Builder
	for i, v := range vis {
		if i > 0 {
			if v.c == q.frozen && q.frozen > 0 && vis[i-1].c < q.frozen {
				head.WriteString(frozenEdge)
			} else {
				head.WriteString(gap)
			}
		}
		col := r.Columns[v.c]
		title := col.Name
		st := style.S.Muted
		if v.c == q.sortCol {
			st = style.FG(style.C.Accent)
			title += map[bool]string{false: " ▲", true: " ▼"}[q.sortDesc]
		} else if v.c == q.col && focused {
			st = style.S.Text
		}
		head.WriteString(st.Render(fitCell(title, v.w, numericCol(q, v.c))))
	}
	body := []string{head.String()}
	for i := cur.Offset; i < r.Len() && i < cur.Offset+rows; i++ {
		row, err := r.Row(i)
		if err != nil {
			break
		}
		body = append(body, q.rowLine(i, row, vis, i == cur.Pos, focused, inner))
	}
	if r.Len() == 0 && r.Done() {
		body = append(body, "", style.S.Muted.Render("no rows"))
	}
	info := q.info(cur, rows)
	if q.unapplied() {
		info = style.FG(colWait()).Render(plural(q.edits.count(), "row")+" changed, not applied") + style.S.Faint.Render("  ·  ") + info
	}
	return widget.Card(q.title(), info, body, w, h, focused)
}

// rowLine draws one row; the selected one in the selection's colours and
// its selected cell in the accent.
func (q *queryTab) rowLine(ri int, row []spill.Cell, vis []visCol, sel, focused bool, inner int) string {
	var b strings.Builder
	selSt := style.Selected()
	used := 0
	for i, v := range vis {
		if i > 0 {
			sep := strings.Repeat(" ", widget.TableGap)
			if v.c == q.frozen && q.frozen > 0 && vis[i-1].c < q.frozen {
				sep = " │"
				if !sel {
					sep = style.S.Faint.Render(sep)
				}
			}
			if sel {
				sep = selSt.Render(sep)
			}
			b.WriteString(sep)
			used += widget.TableGap
		}
		var c spill.Cell
		if v.c < len(row) {
			c = row[v.c]
		}
		text := c.Text
		if c.Null {
			text = "NULL"
		}
		nv, edited, deleted := q.editedCell(ri, v.c)
		if edited {
			text = "NULL"
			if nv != nil {
				text = safe.Line(*nv)
			}
		}
		cell := fitCell(text, v.w, numericCol(q, v.c))
		switch {
		case sel && v.c == q.col && focused:
			st := cellStyle()
			if edited || deleted {
				st = st.Bold(true).Underline(edited).Strikethrough(deleted)
			}
			cell = st.Render(cell)
		case deleted:
			// Struck through, so mono shows it too.
			st := style.FG(colBad()).Strikethrough(true)
			if sel {
				st = selSt.Strikethrough(true)
			}
			cell = st.Render(cell)
		case edited:
			// Bold and underlined, so mono shows it too.
			st := style.FG(colWait()).Bold(true).Underline(true)
			if sel {
				st = selSt.Bold(true).Underline(true)
			}
			cell = st.Render(cell)
		case sel:
			cell = selSt.Render(cell)
		case c.Null:
			cell = style.S.Faint.Render(cell)
		}
		b.WriteString(cell)
		used += v.w
	}
	if sel && used < inner {
		b.WriteString(selSt.Render(strings.Repeat(" ", inner-used)))
	}
	return b.String()
}

func numericCol(q *queryTab, c int) bool {
	return q.res != nil && c < len(q.res.Columns) && q.res.Columns[c].Numeric
}

// fitCell cuts or pads s to w cells, numbers on the right.
func fitCell(s string, w int, right bool) string {
	if displayWidth(s) > w {
		return runewidth.Truncate(s, w, "…")
	}
	if right {
		return layout.FitLeft(s, w)
	}
	return layout.Fit(s, w)
}

func (q *queryTab) title() string {
	if q.filter != "" {
		return "Result where " + q.filter
	}
	return "Result"
}

// info is the result card's info: the rows in view, of how many, and how
// long the statement took.
func (q *queryTab) info(cur widget.Cursor, rows int) string {
	r := q.res
	n := r.Len()
	total := exact(n)
	if !r.Done() || r.Stopped() {
		total += "+"
	}
	var parts []string
	if n > 0 {
		parts = append(parts, fmt.Sprintf("%s–%s of %s", exact(cur.Offset+1), exact(min(n, cur.Offset+rows)), total))
	}
	if r.Stopped() {
		parts = append(parts, "stopped")
	}
	if r.Fetching() {
		parts = append(parts, style.FG(colWait()).Render("fetching"))
	} else {
		parts = append(parts, took(r.Took()))
	}
	if s := r.Spilled(); s > 0 {
		parts = append(parts, format.Bytes(uint64(s))+" on disk")
	}
	return style.S.Muted.Render(strings.Join(parts, style.S.Faint.Render("  ·  ")))
}

// valueCard shows the selected value in full.
func (m Model) valueCard(q *queryTab, w, h int) string {
	inner := widget.CardInner(w)
	row, err := q.res.Row(q.row.Pos)
	if err != nil || q.col >= len(row) {
		return widget.Card("Value", "", nil, w, h, true)
	}
	col := q.res.Columns[q.col]
	c := row[q.col]
	var body []string
	if c.Null {
		body = []string{style.S.Faint.Render("NULL"), "", style.S.Muted.Render("no value: NULL is not empty text, and NULL = NULL is not true")}
	} else {
		text := strings.ReplaceAll(c.Text, "↵", "\n")
		for _, l := range strings.Split(text, "\n") {
			body = append(body, format.Wrap(l, inner)...)
		}
		body = append(body, "", style.S.Muted.Render(fmt.Sprintf("%s characters", exact(len([]rune(c.Text))))))
	}
	info := style.S.Muted.Render(fmt.Sprintf("row %s · %s", exact(q.row.Pos+1), strings.ToLower(col.Type)))
	return widget.Card(col.Name, info, body, w, h, true)
}
