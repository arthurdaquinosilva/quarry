package ui

import (
	"fmt"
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

// mapState is the whole schema as columns of tables, each to the right of
// the tables it references.
type mapState struct {
	schema string
	layers [][]*db.Table
	col    int // the selected table: its column…
	row    int // …and its place in it
	xoff   int // the first column shown
	yoff   int // the first row shown
}

func (m Model) openMap() (Model, tea.Cmd) {
	schema := m.cat.Current
	if it := m.schema.selected(); it.table != nil {
		schema = it.table.Schema
	} else if it.schema != nil {
		schema = it.schema.Name
	}
	tables := erd.Tables(m.cat, schema)
	if len(tables) == 0 {
		m.note = "no tables in " + safe.Line(schema)
		return m, nil
	}
	s := &mapState{schema: schema, layers: erd.Layers(tables)}
	if it := m.schema.selected(); it.table != nil {
		s.selectTable(it.table)
	}
	m.erMap = s
	return m, nil
}

func (s *mapState) selected() *db.Table {
	if s.col < len(s.layers) && s.row < len(s.layers[s.col]) {
		return s.layers[s.col][s.row]
	}
	return nil
}

func (s *mapState) selectTable(t *db.Table) bool {
	for i, col := range s.layers {
		for j, x := range col {
			if x.Schema == t.Schema && x.Name == t.Name {
				s.col, s.row = i, j
				return true
			}
		}
	}
	return false
}

func (m Model) mapKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	s := m.erMap
	switch msg.String() {
	case "esc", "q", "m":
		m.erMap = nil
	case "down", "j":
		s.row = min(s.row+1, len(s.layers[s.col])-1)
	case "up", "k":
		s.row = max(0, s.row-1)
	case "pgdown":
		s.row = min(s.row+10, len(s.layers[s.col])-1)
	case "pgup":
		s.row = max(0, s.row-10)
	case "right", "l", "tab":
		if s.col+1 < len(s.layers) {
			s.col++
			s.row = min(s.row, len(s.layers[s.col])-1)
		}
	case "left", "h", "shift+tab":
		if s.col > 0 {
			s.col--
			s.row = min(s.row, len(s.layers[s.col])-1)
		}
	case "home", "g":
		s.col, s.row = 0, 0
	case "enter", "r":
		if t := s.selected(); t != nil {
			m.erMap = nil
			return m.openER(t)
		}
	case "x":
		return m.askERExport()
	}
	return m, nil
}

// mapRelation says how t stands to the selected table.
func mapRelation(sel, t *db.Table) (parent, child bool) {
	if sel == nil || t == sel {
		return false, false
	}
	for _, fk := range sel.FKs {
		if fk.RefSchema == t.Schema && fk.RefTable == t.Name {
			parent = true
		}
	}
	for _, fk := range t.FKs {
		if fk.RefSchema == sel.Schema && fk.RefTable == sel.Name {
			child = true
		}
	}
	return parent, child
}

func (m Model) mapView(w, h int) (string, []string) {
	s := m.erMap
	hints := []string{chrome.Hint("↑↓←→", "move"), chrome.Hint("enter", "its relations"), chrome.Hint("x", "export"),
		chrome.Hint("esc", "back"), chrome.Hint("?", "all keys")}
	sel := s.selected()
	dw := 0
	if w >= 90 {
		dw = max(34, min(52, w/3))
	}
	mw := w - dw
	if dw > 0 {
		mw -= layout.GapX
	}
	inner, rows := widget.CardInner(mw), max(1, widget.CardBody(h)-2)

	// Each column as wide as its longest name, within reason.
	widths := make([]int, len(s.layers))
	for i, col := range s.layers {
		widths[i] = 8
		for _, t := range col {
			widths[i] = max(widths[i], displayWidth(safe.Line(t.Name))+2)
		}
		widths[i] = min(widths[i], 30)
	}
	const gap = 4
	// Scroll sideways so the selected column shows, and down to its row.
	s.xoff = min(s.xoff, s.col)
	for {
		used := 0
		for i := s.xoff; i <= s.col; i++ {
			used += widths[i] + gap
		}
		if used-gap <= inner || s.xoff == s.col {
			break
		}
		s.xoff++
	}
	if s.row < s.yoff {
		s.yoff = s.row
	} else if s.row >= s.yoff+rows {
		s.yoff = s.row - rows + 1
	}

	lines := make([]string, rows)
	x := 0
	for i := s.xoff; i < len(s.layers) && x < inner; i++ {
		cw := min(widths[i], inner-x)
		for r := 0; r < rows; r++ {
			cell := strings.Repeat(" ", cw)
			if j := s.yoff + r; j < len(s.layers[i]) {
				t := s.layers[i][j]
				name := layout.Fit(safe.Line(t.Name), cw-2)
				parent, child := mapRelation(sel, t)
				switch {
				case t == sel:
					cell = style.Selected().Render(layout.Fit(" "+name, cw))
				case parent:
					cell = style.FG(style.C.Accent).Render(layout.Fit("◂ "+name, cw))
				case child:
					cell = style.FG(colOK()).Render(layout.Fit("▸ "+name, cw))
				default:
					cell = style.S.Text.Render(layout.Fit("  "+name, cw))
				}
			}
			pad := ""
			if x > 0 {
				pad = strings.Repeat(" ", gap)
			}
			if x > 0 && x+gap+cw > inner {
				continue
			}
			lines[r] += pad + cell
		}
		x += cw + gap
	}
	head := style.S.Muted.Render(layout.Fit(fmt.Sprintf("%d columns: each table sits right of the tables it references", len(s.layers)), inner))
	body := append([]string{head, ""}, lines...)
	info := style.FG(style.C.Accent).Render("◂ references") + style.S.Faint.Render("  ·  ") + style.FG(colOK()).Render("▸ referenced by")
	left := widget.Card("Schema map: "+safe.Line(s.schema), info, body, mw, h, true)
	if dw == 0 {
		return left, hints
	}
	return layout.Row(left, m.mapCard(sel, dw, h)), hints
}

// mapCard lists the selected table's references both ways.
func (m Model) mapCard(t *db.Table, w, h int) string {
	if t == nil {
		return widget.Card("Table", "", nil, w, h, false)
	}
	inner := widget.CardInner(w)
	var body []string
	line := func(st lipgloss.Style, s string) {
		body = append(body, strings.Split(st.Width(inner).Render(s), "\n")...)
	}
	line(style.S.Muted, fmt.Sprintf("%s, %s", plural(len(t.Columns), "column"), plural(len(t.Indexes), "index")))
	body = append(body, "")
	if len(t.FKs) > 0 {
		body = append(body, style.FG(style.C.Accent).Render("References"))
		for _, fk := range t.FKs {
			line(style.S.Text, fmt.Sprintf("  %s → %s (%s)", strings.Join(fk.Columns, ", "), safe.Line(fk.RefTable), strings.Join(fk.RefColumns, ", ")))
		}
		body = append(body, "")
	}
	if len(t.Refs) > 0 {
		body = append(body, style.FG(colOK()).Render("Referenced by"))
		for _, fk := range t.Refs {
			line(style.S.Text, fmt.Sprintf("  %s.%s", safe.Line(fk.Table), strings.Join(fk.Columns, ", ")))
		}
	}
	if len(t.FKs) == 0 && len(t.Refs) == 0 {
		line(style.S.Muted, "No foreign keys either way: it stands alone.")
	}
	return widget.Card(safe.Line(t.Name), "", body, w, h, false)
}
