package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/complete"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// schemaView is the Schema tab: schemas and their tables as a tree, and
// the selected table in detail.
type schemaView struct {
	open   map[string]bool // schemas expanded
	items  []schemaItem
	cur    widget.Cursor
	detail bool // keys go to the detail card
	off    int  // the detail's first line
	ddl    bool // the detail shows DDL instead of the structure
	ddls   map[string]ddlMsg
	filter string
}

// schemaItem is a line of the tree: a schema, or a table in one.
type schemaItem struct {
	schema *db.Schema
	table  *db.Table
}

type ddlMsg struct {
	key  string
	text string
	err  error
}

func key(t *db.Table) string { return t.Schema + "." + t.Name }

// reset shows a newly read catalog, keeping the selection where it can.
func (s *schemaView) reset(c *db.Catalog) {
	var was string
	if it := s.selected(); it.table != nil {
		was = key(it.table)
	}
	if len(s.open) == 0 && c != nil {
		s.open[c.Current] = true
		if len(c.Schemas) == 1 {
			s.open[c.Schemas[0].Name] = true
		}
	}
	s.ddls = map[string]ddlMsg{}
	s.flatten(c)
	for i, it := range s.items {
		if it.table != nil && key(it.table) == was {
			s.cur.Pos = i
		}
	}
}

func (s *schemaView) flatten(c *db.Catalog) {
	s.items = nil
	if c == nil {
		return
	}
	f := strings.ToLower(s.filter)
	for _, sc := range c.Schemas {
		var tables []*db.Table
		for _, t := range sc.Tables {
			if f == "" || strings.Contains(strings.ToLower(t.Name), f) {
				tables = append(tables, t)
			}
		}
		if f != "" && len(tables) == 0 {
			continue
		}
		s.items = append(s.items, schemaItem{schema: sc})
		if s.open[sc.Name] || f != "" {
			for _, t := range tables {
				s.items = append(s.items, schemaItem{schema: sc, table: t})
			}
		}
	}
	s.cur.Pos = min(s.cur.Pos, max(0, len(s.items)-1))
}

func (s *schemaView) selected() schemaItem {
	if s.cur.Pos < len(s.items) {
		return s.items[s.cur.Pos]
	}
	return schemaItem{}
}

func schemaSplit(w int) (lw, dw int) {
	lw = max(30, min(56, w*2/5))
	return lw, w - lw - layout.GapX
}

func (m Model) schemaRows() int {
	_, bh := chrome.BodySize(m.w, m.h)
	return widget.TableRows(bh, 0)
}

func (m Model) schemaKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.diff != nil {
		return m.diffKey(msg)
	}
	if m.erMap != nil {
		return m.mapKey(msg)
	}
	if m.er != nil {
		return m.erKey(msg)
	}
	s := &m.schema
	k := msg.String()
	n, rows := len(s.items), m.schemaRows()
	it := s.selected()
	switch k {
	case "d":
		s.ddl, s.off = !s.ddl, 0
		return m, m.loadDDL()
	case "R":
		m.note = "reloading the catalog…"
		return m, m.reloadCatalog()
	case "=":
		return m.pickToCompare()
	case "m":
		return m.openMap()
	case "r":
		if it.table != nil && !it.table.IsView() {
			return m.openER(it.table)
		}
		return m, nil
	case "x":
		if it.table != nil {
			return m.askExport("select * from "+m.sqlName(it.table), it.table.Name)
		}
		return m, nil
	case "i":
		return m.askImport(it.table)
	case "/":
		in := newInput()
		in.Prompt = ""
		in.Placeholder = "part of a table's name"
		in.SetValue(s.filter)
		in.CursorEnd()
		in.Focus()
		m.prompt = &prompt{label: "find", in: in, done: func(m Model, v string) (Model, tea.Cmd) {
			m.schema.filter = strings.TrimSpace(v)
			m.schema.cur = widget.Cursor{}
			m.schema.flatten(m.cat)
			return m, m.loadDDL()
		}}
		return m, textinput.Blink
	}
	if s.detail {
		switch k {
		case "down", "j":
			s.off++
		case "up", "k":
			s.off = max(0, s.off-1)
		case "pgdown", " ":
			s.off += rows
		case "pgup":
			s.off = max(0, s.off-rows)
		case "left", "esc", "h":
			s.detail = false
		case "enter":
			return m.browse(it.table)
		}
		return m, nil
	}
	switch k {
	case "down", "j":
		s.cur.Move(1, n, rows)
	case "up", "k":
		s.cur.Move(-1, n, rows)
	case "pgdown", ".":
		s.cur.Move(rows, n, rows)
	case "pgup", ",":
		s.cur.Move(-rows, n, rows)
	case "home", "g", "<":
		s.cur.Move(-n, n, rows)
	case "end", "G", ">":
		s.cur.Move(n, n, rows)
	case "esc":
		if s.filter != "" {
			s.filter = ""
			s.flatten(m.cat)
		}
	case "enter", " ", "right", "l":
		switch {
		case it.table == nil && it.schema != nil:
			s.open[it.schema.Name] = !s.open[it.schema.Name]
			s.flatten(m.cat)
		case k == "enter":
			return m.browse(it.table)
		default:
			s.detail = true
		}
		return m, nil
	case "left", "h":
		if it.schema != nil && s.open[it.schema.Name] {
			s.open[it.schema.Name] = false
			s.flatten(m.cat)
			for i, x := range s.items {
				if x.table == nil && x.schema == it.schema {
					s.cur.Pos = i
				}
			}
			s.cur.Scroll(len(s.items), rows)
		}
	}
	s.off = 0
	return m, m.loadDDL()
}

// browse opens a query tab that reads the table, and runs it: the rows
// stream, so there is no need for a LIMIT.
func (m Model) browse(t *db.Table) (tea.Model, tea.Cmd) {
	if t == nil {
		return m, nil
	}
	name := db.QuoteIfNeeded(m.db.Dialect, t.Name)
	if t.Schema != m.cat.Current {
		name = db.QuoteIfNeeded(m.db.Dialect, t.Schema) + "." + name
	}
	text := "select * from " + name + ";"
	q := m.q()
	if strings.TrimSpace(q.ed.Text()) != "" {
		q = m.newQuery(text)
	} else {
		q.ed.SetText(text)
	}
	q.name = t.Name
	m.tab = tabQuery
	mm, cmd := m.runCurrent()
	if q.sess == nil {
		return mm, tea.Batch(m.openSession(q), cmd)
	}
	return mm, cmd
}

// loadDDL reads the selected table's DDL when the detail shows it.
func (m Model) loadDDL() tea.Cmd {
	it := m.schema.selected()
	if !m.schema.ddl || it.table == nil || m.db == nil {
		return nil
	}
	k := key(it.table)
	if _, ok := m.schema.ddls[k]; ok {
		return nil
	}
	d, t := m.db, it.table
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		text, err := d.DDL(ctx, t)
		return ddlMsg{k, text, err}
	}
}

func (m Model) updateSchema(msg tea.Msg) (tea.Model, tea.Cmd) {
	if d, ok := msg.(ddlMsg); ok {
		m.schema.ddls[d.key] = d
	}
	return m, nil
}

func (m Model) schemaView(w, h int) (string, []string) {
	s := m.schema
	lw, dw := schemaSplit(w)
	t := widget.Table{
		Columns: []widget.Column{
			{ID: 0, Title: "Name", Width: 14, Flex: true},
			{ID: 1, Title: "Rows", Width: 7, Right: true, Prio: 1},
			{ID: 2, Title: "Size", Width: 9, Right: true, Prio: 2},
		},
		Rows:   len(s.items),
		Cursor: s.cur,
		Empty:  "no tables",
		Cell: func(i int, c widget.Column, sel bool) string {
			it := s.items[i]
			plain := func(st func(...string) string, v string) string {
				if sel {
					return v
				}
				return st(v)
			}
			if it.table == nil {
				switch c.ID {
				case 0:
					arrow := "▸ "
					if s.open[it.schema.Name] || s.filter != "" {
						arrow = "▾ "
					}
					return plain(style.S.Bold.Render, arrow+it.schema.Name)
				case 1:
					return plain(style.S.Muted.Render, fmt.Sprint(len(it.schema.Tables)))
				}
				return ""
			}
			tb := it.table
			switch c.ID {
			case 0:
				return "  " + plain(style.S.Text.Render, tb.Name)
			case 1:
				if tb.Kind != "table" && tb.Kind != "partitioned table" {
					return plain(style.S.Muted.Render, shortKind(tb.Kind))
				}
				if tb.Rows < 0 {
					return plain(style.S.Faint.Render, "?")
				}
				return plain(style.S.Subtle.Render, count(tb.Rows))
			case 2:
				if tb.Bytes < 0 {
					return ""
				}
				return plain(style.S.Muted.Render, format.Bytes(uint64(tb.Bytes)))
			}
			return ""
		},
	}
	title := "Schema"
	if s.filter != "" {
		title = "Tables matching " + s.filter
	}
	list := t.Render(title, "", lw, h, !s.detail)
	detail := m.tableDetail(s.selected(), dw, h)
	hints := []string{chrome.Hint("↑↓", "select"), chrome.Hint("enter", "browse rows"), chrome.Hint("→", "detail"),
		chrome.Hint("d", "DDL"), chrome.Hint("x", "export"), chrome.Hint("i", "import"), chrome.Hint("r", "relations"), chrome.Hint("=", "compare"), chrome.Hint("/", "find"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	if s.detail {
		hints = []string{chrome.Hint("↑↓", "scroll"), chrome.Hint("d", "DDL"), chrome.Hint("enter", "browse rows"),
			chrome.Hint("esc", "back"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	}
	return layout.Row(list, detail), hints
}

func shortKind(k string) string {
	switch k {
	case "materialized view":
		return "mat view"
	case "foreign table":
		return "foreign"
	}
	return k
}

// tableDetail draws the selected table: its size, then its columns,
// indexes and foreign keys, or its DDL.
func (m Model) tableDetail(it schemaItem, w, h int) string {
	s := m.schema
	inner := widget.CardInner(w)
	if it.table == nil {
		var body []string
		if it.schema != nil {
			body = append(body, style.S.Big.Render(fmt.Sprint(len(it.schema.Tables)))+style.S.Muted.Render(" tables and views"), "")
			if it.schema.Name == m.cat.Current {
				body = append(body, strings.Split(style.S.Muted.Width(inner).Render("The current schema: names without a schema are looked up here first."), "\n")...)
			}
		}
		return widget.Card("Schema", "", body, w, h, s.detail)
	}
	t := it.table
	var lines []string
	info := style.S.Muted.Render(t.Kind)
	if s.ddl {
		info = style.S.Muted.Render("DDL")
		d, ok := s.ddls[key(t)]
		switch {
		case !ok:
			lines = []string{style.S.Muted.Render("reading…")}
		case d.err != nil:
			lines = strings.Split(style.FG(colBad()).Width(inner).Render(d.err.Error()), "\n")
		default:
			lines = editor.Highlight(d.text, m.db.Dialect)
		}
	} else {
		lines = m.structure(t, inner)
	}
	rows := widget.CardBody(h)
	off := max(0, min(s.off, len(lines)-rows))
	if len(lines) > rows {
		info += style.S.Faint.Render("  ·  ") + style.S.Muted.Render(fmt.Sprintf("%d–%d of %d", off+1, min(len(lines), off+rows), len(lines)))
	}
	return widget.Card(t.Name, info, lines[off:], w, h, s.detail)
}

func (m Model) structure(t *db.Table, inner int) []string {
	var out []string
	sep := style.S.Faint.Render("  ·  ")
	switch {
	case t.IsView():
		out = append(out, style.S.Big.Render(fmt.Sprint(len(t.Columns)))+style.S.Muted.Render(" columns, computed on every read"))
	case t.Rows < 0:
		head := style.S.Big.Render("?") + style.S.Muted.Render(" rows")
		if t.Bytes >= 0 {
			head += sep + style.S.Subtle.Render(format.Bytes(uint64(t.Bytes))) + style.S.Muted.Render(" on disk")
		}
		out = append(out, head)
		out = append(out, style.S.Muted.Render("no statistics yet: ANALYZE counts the rows"))
	default:
		head := style.S.Big.Render(count(t.Rows)) + style.S.Muted.Render(" rows, estimated")
		if t.Bytes >= 0 {
			head += sep + style.S.Subtle.Render(format.Bytes(uint64(t.Bytes))) + style.S.Muted.Render(" on disk")
		}
		out = append(out, head)
	}
	if t.Comment != "" {
		out = append(out, "")
		for _, l := range format.Wrap(t.Comment, inner) {
			out = append(out, style.S.Subtle.Render(l))
		}
	}

	fkOf := map[string]string{}
	for _, fk := range t.FKs {
		for i, c := range fk.Columns {
			if i < len(fk.RefColumns) {
				fkOf[c] = fk.RefTable + "." + fk.RefColumns[i]
			}
		}
	}
	nameW, typeW := 4, 4
	for _, c := range t.Columns {
		nameW = max(nameW, displayWidth(c.Name))
		typeW = max(typeW, displayWidth(c.Type))
	}
	nameW, typeW = min(nameW, inner/3), min(typeW, inner/4)
	out = append(out, "", style.S.Title.Render("Columns"))
	for _, c := range t.Columns {
		name := style.S.Text.Render(fitCell(c.Name, nameW, false))
		if c.PK {
			name = style.S.Bold.Render(fitCell(c.Name, nameW, false))
		}
		line := name + "  " + style.S.Muted.Render(fitCell(strings.ToLower(c.Type), typeW, false))
		var tags []string
		if c.PK {
			tags = append(tags, style.S.Subtle.Render("primary key"))
		}
		if ref, ok := fkOf[c.Name]; ok {
			tags = append(tags, style.S.Subtle.Render("→ "+ref))
		}
		if c.Nullable {
			tags = append(tags, style.S.Faint.Render("null"))
		}
		if c.Default != "" {
			tags = append(tags, style.S.Muted.Render("= "+c.Default))
		}
		out = append(out, line+"  "+strings.Join(tags, "  "))
	}
	if len(t.Indexes) > 0 {
		out = append(out, "", style.S.Title.Render("Indexes"))
		for _, ix := range t.Indexes {
			l := style.S.Text.Render(ix.Name) + style.S.Muted.Render(" ("+strings.Join(ix.Columns, ", ")+")")
			var tags []string
			switch {
			case ix.Primary:
				tags = append(tags, "primary key")
			case ix.Unique:
				tags = append(tags, "unique")
			}
			if ix.Method != "" && ix.Method != "btree" {
				tags = append(tags, ix.Method)
			}
			if len(tags) > 0 {
				l += "  " + style.S.Subtle.Render(strings.Join(tags, ", "))
			}
			out = append(out, l)
		}
	}
	if len(t.FKs) > 0 {
		out = append(out, "", style.S.Title.Render("References"))
		for _, fk := range t.FKs {
			l := style.S.Text.Render(strings.Join(fk.Columns, ", ")) + style.S.Muted.Render(" → ") +
				style.S.Text.Render(fk.RefTable) + style.S.Muted.Render(" ("+strings.Join(fk.RefColumns, ", ")+")")
			if fk.OnDelete != "" {
				l += "  " + style.S.Subtle.Render("on delete "+strings.ToLower(fk.OnDelete))
			}
			out = append(out, l)
		}
	}
	if len(t.Refs) > 0 {
		out = append(out, "", style.S.Title.Render("Referenced by"))
		for _, fk := range t.Refs {
			out = append(out, style.S.Text.Render(fk.Table)+style.S.Muted.Render(" ("+strings.Join(fk.Columns, ", ")+")"))
		}
	}
	if len(t.FKs)+len(t.Refs) > 0 {
		taken := map[string]bool{}
		a := complete.Alias(t.Name, taken)
		out = append(out, "")
		for _, l := range format.Wrap("In the editor, after from "+t.Name+" "+a+" join, ctrl+space offers these as whole join clauses.", inner) {
			out = append(out, style.S.Muted.Render(l))
		}
	}
	return out
}
