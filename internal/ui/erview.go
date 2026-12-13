package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/erd"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// erState is the relations diagram: a table in the middle, the tables it
// references on the left and those that reference it on the right, with
// a line from each foreign key's column to the key it points at.
type erState struct {
	center *db.Table
	back   []*db.Table // tables walked through, to go back to
	sel    int         // the neighbour selected: parents, then children
}

// neighbour is a table next to the centre, and the keys between them.
type neighbour struct {
	table *db.Table
	name  string // as drawn: schema-qualified when in another schema
	fks   []db.ForeignKey
	child bool // it references the centre
}

// neighbours lists the tables the centre references, then those that
// reference it, each once.
func (m Model) neighbours(t *db.Table) []neighbour {
	var out []neighbour
	at := map[string]int{}
	add := func(schema, name string, fk db.ForeignKey, child bool) {
		key := fmt.Sprintf("%v\x00%s\x00%s", child, schema, name)
		if i, ok := at[key]; ok {
			out[i].fks = append(out[i].fks, fk)
			return
		}
		label := name
		if schema != t.Schema {
			label = schema + "." + name
		}
		at[key] = len(out)
		out = append(out, neighbour{table: m.cat.Table(schema, name), name: label, fks: []db.ForeignKey{fk}, child: child})
	}
	for _, fk := range t.FKs {
		add(fk.RefSchema, fk.RefTable, fk, false)
	}
	for _, fk := range t.Refs {
		add(fk.Schema, fk.Table, fk, true)
	}
	return out
}

func (m Model) openER(t *db.Table) (Model, tea.Cmd) {
	if t == nil {
		return m, nil
	}
	m.er = &erState{center: t}
	return m, nil
}

func (m Model) erKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	e := m.er
	ns := m.neighbours(e.center)
	switch msg.String() {
	case "esc", "backspace", "left", "h":
		if len(e.back) > 0 {
			e.center = e.back[len(e.back)-1]
			e.back = e.back[:len(e.back)-1]
			e.sel = 0
			return m, nil
		}
		m.er = nil
	case "e":
		m.er = nil
	case "down", "j", "tab":
		if len(ns) > 0 {
			e.sel = (e.sel + 1) % len(ns)
		}
	case "up", "k", "shift+tab":
		if len(ns) > 0 {
			e.sel = (e.sel + len(ns) - 1) % len(ns)
		}
	case "enter", "right", "l":
		if e.sel < len(ns) {
			if n := ns[e.sel]; n.table != nil {
				e.back = append(e.back, e.center)
				e.center, e.sel = n.table, 0
			} else {
				m.note, m.noteErr = n.name+" is not in the catalog", true
			}
		}
	case "x":
		return m.askERExport()
	}
	return m, nil
}

// askERExport writes the current schema's diagram to a file: .mmd or
// .md (Mermaid), .dot or .gv (Graphviz).
func (m Model) askERExport() (Model, tea.Cmd) {
	in := newInput()
	in.Prompt = ""
	in.SetValue(fileStem(m.cat.Current) + "-erd.md")
	in.CursorEnd()
	in.Focus()
	m.prompt = &prompt{label: "write the schema's diagram to (.md .mmd .dot)", in: in, done: func(m Model, v string) (Model, tea.Cmd) {
		if strings.TrimSpace(v) == "" {
			return m, nil
		}
		path := expandPath(v)
		tables := erd.Tables(m.cat, m.cat.Current)
		var text string
		switch strings.ToLower(filepath.Ext(path)) {
		case ".mmd", ".mermaid":
			text = erd.Mermaid(tables)
		case ".md", ".markdown":
			text = "# " + m.cat.Current + "\n\n```mermaid\n" + erd.Mermaid(tables) + "```\n"
		case ".dot", ".gv":
			text = erd.DOT(tables)
		default:
			m.note, m.noteErr = "name the file .md or .mmd (Mermaid), or .dot (Graphviz)", true
			return m, nil
		}
		write := func(m Model) (Model, tea.Cmd) {
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				m.note, m.noteErr = err.Error(), true
				return m, nil
			}
			m.note, m.noteErr = fmt.Sprintf("wrote %s: %s", tildePath(path), plural(len(tables), "table")), false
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

// erCard is a card drawn in the diagram, and where its rows are.
type erCard struct {
	lines []string
	rows  map[string]int // a column's line within the card
}

const erGap = 7 // the lanes between columns of cards

// tableCard draws a card listing rows, each a column name with a marker.
func erTable(title string, rows []string, marks map[string]string, types map[string]string, w int, focused bool, more int) erCard {
	inner := widget.CardInner(w)
	var body []string
	at := map[string]int{}
	nameW := 0
	for _, r := range rows {
		nameW = max(nameW, lipgloss.Width(safe.Line(r)))
	}
	nameW = min(nameW, max(4, inner*3/5))
	for i, r := range rows {
		mark := marks[r]
		if mark == "" {
			mark = " "
		}
		ms := style.S.Muted
		switch mark {
		case "●":
			ms = style.FG(style.C.Accent)
		case "→":
			ms = style.FG(colWait())
		}
		name := safe.Line(r)
		typ := ""
		if t := types[r]; t != "" {
			typ = safe.Line(strings.ToLower(t))
		}
		nw := min(nameW, inner-2)
		line := ms.Render(mark) + " " + style.S.Text.Render(layout.Fit(name, nw))
		if typ != "" && inner-2-nw-1 > 3 {
			line += " " + style.S.Muted.Render(layout.Fit(typ, inner-2-nw-1))
		}
		body = append(body, line)
		at[r] = 2 + i
	}
	if more > 0 {
		body = append(body, style.S.Muted.Render(fmt.Sprintf("  … %d more", more)))
	}
	h := len(body) + widget.CardChrome + 1
	return erCard{lines: strings.Split(widget.Card(title, "", body, w, h, focused), "\n"), rows: at}
}

func (m Model) erView(w, h int) (string, []string) {
	e := m.er
	t := e.center
	ns := m.neighbours(t)
	hints := []string{chrome.Hint("↑↓", "select a table"), chrome.Hint("enter", "go to it"), chrome.Hint("esc", "back"),
		chrome.Hint("x", "export the diagram"), chrome.Hint("?", "all keys")}
	// Narrow: the centre alone, its neighbours listed under it.
	cw := max(26, min(48, w*2/5))
	if (w-cw-2*erGap)/2 < 20 {
		cw = max(26, w-2*erGap-2*20) // the sides keep 20 columns, the centre gives way
	}
	sw := (w - cw - 2*erGap) / 2
	if sw < 20 {
		return m.erNarrow(w, h, ns), hints
	}
	// The centre: keys first, then the rest, as many as fit.
	fks := map[string]bool{}
	for _, fk := range t.FKs {
		for _, c := range fk.Columns {
			fks[c] = true
		}
	}
	marks, types := map[string]string{}, map[string]string{}
	var keys, rest []string
	for _, c := range t.Columns {
		types[c.Name] = c.Type
		switch {
		case c.PK:
			marks[c.Name] = "●"
			keys = append(keys, c.Name)
		case fks[c.Name]:
			marks[c.Name] = "→"
			keys = append(keys, c.Name)
		default:
			rest = append(rest, c.Name)
		}
	}
	rows := append(keys, rest...)
	room := max(1, h-widget.CardChrome-2)
	more := 0
	if len(rows) > room {
		more, rows = len(rows)-(room-1), rows[:room-1]
	}
	title := safe.Line(t.Name)
	if t.Schema != m.cat.Current {
		title = safe.Line(t.Schema + "." + t.Name)
	}
	center := erTable(title, rows, marks, types, cw, false, more)
	// The sides: each neighbour with the columns that join it.
	side := func(child bool) ([]string, []int, []map[string]int) {
		var cards []erCard
		var idx []int
		for i, n := range ns {
			if n.child != child {
				continue
			}
			var rows []string
			nm := map[string]string{}
			for _, fk := range n.fks {
				cols := fk.RefColumns
				mark := "●"
				if child {
					cols, mark = fk.Columns, "→"
				}
				for _, c := range cols {
					if _, dup := nm[c]; !dup {
						rows = append(rows, c)
						nm[c] = mark
					}
				}
			}
			cards = append(cards, erTable(safe.Line(n.name), rows, nm, nil, sw, i == e.sel, 0))
			idx = append(idx, i)
		}
		// From the first card, or later so the selected one shows.
		fits := func(from, to int) bool {
			n := 0
			for _, c := range cards[from : to+1] {
				n += len(c.lines) + 1
			}
			if from > 0 {
				n++
			}
			return n <= h-1 // a row kept for "… more"
		}
		start := 0
		for k, i := range idx {
			if i == e.sel {
				for start < k && !fits(start, k) {
					start++
				}
			}
		}
		var lines []string
		var shown []int
		var at []map[string]int
		if start > 0 {
			lines = append(lines, style.S.Muted.Render(fmt.Sprintf("  … %d above", start)))
		}
		for k := start; k < len(cards); k++ {
			c := cards[k]
			if len(lines)+len(c.lines) > h-1 && k > start {
				lines = append(lines, style.S.Muted.Render(fmt.Sprintf("  … %d more", len(cards)-k)))
				break
			}
			for col, r := range c.rows {
				c.rows[col] = r + len(lines)
			}
			shown = append(shown, idx[k])
			at = append(at, c.rows)
			lines = append(lines, c.lines...)
			lines = append(lines, "")
		}
		return lines, shown, at
	}
	left, lidx, lat := side(false)
	right, ridx, rat := side(true)
	// The lanes: a line from each key's column to the column it meets.
	lanes := func(fromRows []map[string]int, idx []int, child bool) []string {
		g := newGrid(erGap, h)
		lane := 0
		for k, i := range idx {
			n := ns[i]
			for _, fk := range n.fks {
				var cy, sy int
				var ok1, ok2 bool
				if child {
					cy, ok1 = center.rows[firstOf(fk.RefColumns)]
					sy, ok2 = fromRows[k][firstOf(fk.Columns)]
				} else {
					cy, ok1 = center.rows[firstOf(fk.Columns)]
					sy, ok2 = fromRows[k][firstOf(fk.RefColumns)]
				}
				if !ok1 || !ok2 {
					continue
				}
				x := 1 + lane%(erGap-2)
				lane++
				// The referenced table is on the left of both lanes: the
				// parent left of the centre, the centre left of a child.
				if child {
					g.connect(cy, sy, x, i == e.sel)
				} else {
					g.connect(sy, cy, x, i == e.sel)
				}
			}
		}
		return g.lines()
	}
	col := func(lines []string, w int) string {
		out := make([]string, h)
		for i := range out {
			if i < len(lines) {
				out[i] = layout.Fit(lines[i], w)
			} else {
				out[i] = strings.Repeat(" ", w)
			}
		}
		return strings.Join(out, "\n")
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top,
		col(left, sw), col(lanes(lat, lidx, false), erGap), col(center.lines, cw),
		col(lanes(rat, ridx, true), erGap), col(right, w-sw-cw-2*erGap))
	if len(ns) == 0 {
		hints = []string{chrome.Hint("esc", "back"), chrome.Hint("x", "export the diagram"), chrome.Hint("?", "all keys")}
	}
	return body, hints
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// erNarrow lists the centre's neighbours when the diagram does not fit.
func (m Model) erNarrow(w, h int, ns []neighbour) string {
	t := m.er.center
	inner := widget.CardInner(w)
	var body []string
	for i, n := range ns {
		var cols []string
		for _, fk := range n.fks {
			cols = append(cols, strings.Join(fk.Columns, ", "))
		}
		arrow := "→ "
		if n.child {
			arrow = "← "
		}
		name, keys := safe.Line(n.name), " ("+safe.Line(strings.Join(cols, "; "))+")"
		line := arrow + name + style.S.Muted.Render(keys)
		if i == m.er.sel {
			line = style.Selected().Render(layout.Fit(arrow+name+keys, inner))
		}
		body = append(body, line)
	}
	if len(body) == 0 {
		body = []string{style.S.Muted.Render("no foreign keys to or from it")}
	} else {
		body = append(body, "", style.S.Muted.Render("→ it references   ← references it"))
	}
	return widget.Card("Relations of "+safe.Line(t.Name), "", body, w, h, true)
}

// grid is a small canvas of box-drawing lines.
type grid struct {
	w, h  int
	cells [][]rune
	hot   [][]bool
}

func newGrid(w, h int) *grid {
	g := &grid{w: w, h: h}
	for range h {
		g.cells = append(g.cells, []rune(strings.Repeat(" ", w)))
		g.hot = append(g.hot, make([]bool, w))
	}
	return g
}

// Box-drawing pieces as the directions they reach.
const (
	up = 1 << iota
	down
	left
	right
)

var pieces = map[rune]int{
	'─': left | right, '│': up | down,
	'┐': left | down, '┌': right | down, '┘': left | up, '└': right | up,
	'┬': left | right | down, '┴': left | right | up, '┤': up | down | left, '├': up | down | right,
	'┼': up | down | left | right,
}

var byMask = func() map[int]rune {
	m := map[int]rune{}
	for r, k := range pieces {
		m[k] = r
	}
	m[left] = '─'
	m[right] = '─'
	m[up] = '│'
	m[down] = '│'
	return m
}()

// join merges two line pieces drawn in one cell: ┐ and ─ make ┬.
func join(a, b rune) rune {
	ka, oka := pieces[a]
	kb, okb := pieces[b]
	if !oka || !okb {
		if a == ' ' {
			return b
		}
		return a
	}
	return byMask[ka|kb]
}

func (g *grid) set(y, x int, r rune, hot bool) {
	if y < 0 || y >= g.h || x < 0 || x >= g.w {
		return
	}
	g.cells[y][x] = join(g.cells[y][x], r)
	g.hot[y][x] = g.hot[y][x] || hot
}

// connect draws a line from the left edge at row ly to the right edge at
// row ry, turning at column x, with an arrow at the left: the side the
// foreign key references.
func (g *grid) connect(ly, ry, x int, hot bool) {
	for i := 0; i < x; i++ {
		g.set(ly, i, '─', hot)
	}
	for i := x + 1; i < g.w; i++ {
		g.set(ry, i, '─', hot)
	}
	switch {
	case ly == ry:
		g.set(ly, x, '─', hot)
	case ly < ry:
		g.set(ly, x, '┐', hot)
		g.set(ry, x, '└', hot)
		for y := ly + 1; y < ry; y++ {
			g.set(y, x, '│', hot)
		}
	default:
		g.set(ly, x, '┘', hot)
		g.set(ry, x, '┌', hot)
		for y := ry + 1; y < ly; y++ {
			g.set(y, x, '│', hot)
		}
	}
	if ly >= 0 && ly < g.h {
		g.cells[ly][0] = '◀'
		g.hot[ly][0] = g.hot[ly][0] || hot
	}
}

func (g *grid) lines() []string {
	out := make([]string, g.h)
	for y := range g.cells {
		var b strings.Builder
		for x, r := range g.cells[y] {
			st := style.S.Faint
			if g.hot[y][x] {
				st = style.FG(style.C.Accent)
			}
			if r == ' ' {
				b.WriteRune(' ')
				continue
			}
			b.WriteString(st.Render(string(r)))
		}
		out[y] = b.String()
	}
	return out
}
