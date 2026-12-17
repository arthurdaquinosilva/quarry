package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/measure"
	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// planState is the Plan view: the plan of the statement explained last.
type planState struct {
	p       *plan.Plan
	prefix  []string // each step's tree lines: "│ ├ "
	stmt    string
	tab     int // the query tab it was explained in
	running bool
	started time.Time
	err     error
	cur     widget.Cursor
	before  *plan.Plan // the same statement's plan last time, to compare

	checking bool          // the statement was checked, not explained: the report shows
	report   *check.Report // the check's, with its plan in p
	ccur     widget.Cursor // the report's finding
	coff     int           // how far its text is scrolled

	measuring bool            // the statement was run for its times: they show
	measured  *measure.Result // its times, kept while the report is looked at
	mcur      widget.Cursor   // the finding about them
}

type planMsg struct {
	tab  int
	stmt string
	p    *plan.Plan
	err  error
}

// explainCurrent explains the statement under the cursor in the active
// query tab, and shows the Plan view.
func (m Model) explainCurrent() (Model, tea.Cmd) {
	q := m.q()
	st, ok := sqltext.At(q.ed.Text(), q.ed.Offset(), m.db.Dialect)
	if !ok {
		m.note, m.noteErr = "nothing to explain here", false
		return m, nil
	}
	return m.withParams(q, st, func(m Model, st sqltext.Stmt) (Model, tea.Cmd) { return m.explain(m.q(), st.Text) })
}

func (m Model) explain(q *queryTab, stmt string) (Model, tea.Cmd) {
	if q.running {
		m.note, m.noteErr = "a statement is running in this tab: ctrl+c cancels it", true
		return m, nil
	}
	if q.sess == nil {
		m.note, m.noteErr = "the session is not open yet", true
		return m, nil
	}
	if q.res != nil {
		q.res.Close()
		q.res = nil
	}
	m.tab = tabPlan
	var before *plan.Plan
	if old := m.plan; old.p != nil && old.p.Analyzed && sameStmt(old.stmt, stmt) {
		before = old.p
	} else if old.before != nil && sameStmt(old.stmt, stmt) {
		before = old.before
	}
	m.plan = planState{stmt: stmt, tab: q.id, running: true, started: time.Now(), before: before}
	q.running, q.started, q.script = true, time.Now(), nil
	q.ran, q.err = sqltext.Stmt{Start: -1, End: -1, Text: stmt}, nil
	s, id := q.sess, q.id
	return m, tea.Batch(m.tick(), func() tea.Msg {
		p, err := s.Explain(context.Background(), stmt)
		return planMsg{id, stmt, p, err}
	})
}

func (m Model) updatePlan(msg planMsg) (Model, tea.Cmd) {
	if q := m.find(msg.tab); q != nil {
		q.running = false
		if msg.err != nil && db.IsConnLost(msg.err) {
			m.plan.running, m.plan.err = false, msg.err
			return m.lost(q)
		}
	}
	if msg.tab != m.plan.tab || msg.stmt != m.plan.stmt {
		return m, nil
	}
	m.plan.running, m.plan.p, m.plan.err = false, msg.p, msg.err
	if msg.p != nil && m.plan.before != nil {
		if c := plan.Compare(m.plan.before, msg.p); c != "" {
			msg.p.Notes = append([]plan.Note{{Level: plan.Info, Text: c}}, msg.p.Notes...)
		}
	}
	m.plan.cur = widget.Cursor{}
	if msg.p != nil {
		m.plan.prefix = treePrefix(msg.p)
		// Start on the step that took longest.
		best := 0
		for i, n := range msg.p.Nodes {
			if n.Self > msg.p.Nodes[best].Self {
				best = i
			}
		}
		if !msg.p.Analyzed {
			// Without times, the step with the strongest note says most.
			best = 0
			rank := func(n *plan.Node) int {
				r := -1
				for _, no := range n.Notes {
					r = max(r, int(no.Level))
				}
				if n.Kind == plan.Other && len(n.Children) > 0 {
					r-- // a grouping step, such as SQLite's "Query"
				}
				return r
			}
			for i, n := range msg.p.Nodes {
				if rank(n) > rank(msg.p.Nodes[best]) {
					best = i
				}
			}
		}
		m.plan.cur.Pos = best
		m.plan.cur.Scroll(len(msg.p.Nodes), m.planRows())
	}
	return m, nil
}

// treePrefix draws each step's place in the tree: "│ └ ".
func treePrefix(p *plan.Plan) []string {
	out := make([]string, len(p.Nodes))
	var walk func(n *plan.Node, lead string, last bool, top bool, i *int)
	walk = func(n *plan.Node, lead string, last bool, top bool, i *int) {
		switch {
		case top:
			out[*i] = ""
		case last:
			out[*i] = lead + "└ "
		default:
			out[*i] = lead + "├ "
		}
		*i++
		next := lead
		if !top {
			if last {
				next += "  "
			} else {
				next += "│ "
			}
		}
		for j, c := range n.Children {
			walk(c, next, j == len(n.Children)-1, false, i)
		}
	}
	if p.Root != nil {
		i := 0
		walk(p.Root, "", true, true, &i)
	}
	return out
}

func (m Model) planRows() int {
	_, bh := chrome.BodySize(m.w, m.h)
	return widget.TableRows(bh, 2)
}

func (m Model) planKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	s := &m.plan
	if msg.String() == "c" {
		return m.toggleCheck()
	}
	if s.measuring {
		return m.measureKey(msg)
	}
	if s.checking {
		return m.checkKey(msg)
	}
	n := 0
	if s.p != nil {
		n = len(s.p.Nodes)
	}
	rows := m.planRows()
	switch msg.String() {
	case "down", "j":
		s.cur.Move(1, n, rows)
	case "up", "k":
		s.cur.Move(-1, n, rows)
	case "home", "g":
		s.cur.Move(-n, n, rows)
	case "end", "G":
		s.cur.Move(n, n, rows)
	case "pgdown":
		s.cur.Move(rows, n, rows)
	case "pgup":
		s.cur.Move(-rows, n, rows)
	case "r":
		if s.stmt != "" {
			if q := m.find(s.tab); q != nil {
				return m.explain(q, s.stmt)
			}
		}
	case "ctrl+c":
		if q := m.find(s.tab); q != nil && s.running {
			return m.cancel(q)
		}
		return m, tea.Quit
	case "e":
		m.tab = tabQuery
	}
	return m, nil
}

// planView draws the plan's steps beside the selected step's card.
func (m Model) planView(w, h int) (string, []string) {
	s := m.plan
	if s.measuring {
		return m.measureView(w, h)
	}
	if s.checking {
		return m.checkView(w, h)
	}
	hints := []string{chrome.Hint("↑↓", "step"), chrome.Hint("r", "explain again"), chrome.Hint("c", "check"), chrome.Hint("e", "editor"),
		chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, t string) []string { return strings.Split(st.Width(inner).Render(t), "\n") }
	switch {
	case s.running:
		body := []string{style.S.Big.Render(took(time.Since(s.started))), style.S.Muted.Render("explaining · ctrl+c cancels it"), ""}
		body = append(body, wrap(style.S.Subtle, oneLine(safe.Line(s.stmt)))...)
		return widget.Card("Plan", style.FG(colWait()).Render("●"), body, w, h, true), hints
	case s.err != nil:
		body := wrap(style.FG(colBad()), s.err.Error())
		if hint := db.ErrorHint(s.err); hint != "" {
			body = append(body, "")
			body = append(body, wrap(style.S.Subtle, hint)...)
		}
		body = append(body, "")
		body = append(body, wrap(style.S.Muted, "EXPLAIN shows plans for SELECT, INSERT, UPDATE, DELETE and the like; not for CREATE or SET.")...)
		return widget.Card("Plan", "", body, w, h, true), hints
	case s.p == nil:
		body := wrap(style.S.Subtle, "How the database runs a statement: the steps it takes, the rows each one returns, and where the time goes.")
		body = append(body, "")
		body = append(body, wrap(style.S.Muted, "In the Query view, put the cursor in a statement and press ctrl+x (or f7). A statement that only reads runs, as EXPLAIN ANALYZE, for real times and row counts; one that writes is only planned, so nothing changes.")...)
		body = append(body, "")
		body = append(body, wrap(style.S.Muted, "To know whether a statement is safe to put in an app, press ctrl+f (or f9) instead: quarry checks it without running it, and says what it reads, how that grows, and what it locks. There, m runs it with common and rare values from your data, for real times.")...)
		return widget.Card("Plan", "", body, w, h, true), hints
	}
	p := s.p
	lw := max(44, w*3/5)
	if w-lw < 30 {
		lw = w
	}
	sel := p.Nodes[min(s.cur.Pos, len(p.Nodes)-1)]
	summary := p.Source
	if p.Analyzed {
		summary = plan.Ms(p.Execution) + " · " + summary
		if p.Planning > 0 {
			summary += " · planning " + plan.Ms(p.Planning)
		}
	}
	t := widget.Table{
		Columns: []widget.Column{
			{ID: 0, Title: "Step", Width: 16, Flex: true},
			{ID: 1, Title: "Self", Width: 9, Right: true, Prio: 1},
			{ID: 2, Title: "", Width: 8, Prio: 3},
			{ID: 3, Title: "Rows", Width: 9, Right: true, Prio: 2},
			{ID: 4, Title: "Estimate", Width: 8, Right: true, Prio: 2},
		},
		Rows:   len(p.Nodes),
		Cursor: s.cur,
		Above: []string{
			style.S.Subtle.Render(layout.Fit(oneLine(safe.Line(s.stmt)), widget.CardInner(lw))),
			style.S.Muted.Render(layout.Fit(summary, widget.CardInner(lw))),
		},
		Cell: func(i int, c widget.Column, selected bool) string {
			n := p.Nodes[i]
			paint := func(st lipgloss.Style, v string) string {
				if selected {
					return v
				}
				return st.Render(v)
			}
			switch c.ID {
			case 0:
				op := paint(style.S.Text, safe.Line(n.Op))
				if p.Hot(n) && !selected {
					op = style.FG(colBad()).Bold(true).Render(safe.Line(n.Op))
				}
				on := ""
				if n.On != "" {
					on = " " + paint(style.S.Muted, safe.Line(n.On))
				}
				return paint(style.S.Faint, s.prefix[i]) + op + on
			case 1:
				if !p.Analyzed {
					return ""
				}
				if n.Never() {
					return paint(style.S.Faint, "never")
				}
				return paint(style.S.Subtle, plan.Ms(n.Self))
			case 2:
				if !p.Analyzed {
					return ""
				}
				if selected {
					return widget.PlainBar(p.Share(n), c.Width)
				}
				col := style.C.Accent
				if p.Hot(n) {
					col = colBad()
				}
				return widget.Bar(p.Share(n), c.Width, col)
			case 3:
				if !p.Analyzed {
					if n.EstRows < 0 {
						return ""
					}
					return paint(style.S.Muted, "~"+compact(n.EstRows))
				}
				if n.Never() {
					return ""
				}
				return paint(style.S.Text, compact(n.Total()))
			case 4:
				off := n.Misestimate()
				switch {
				case off >= 10 && !n.Early:
					return paint(style.FG(colWait()), fmt.Sprintf("%.0f× off", off))
				case p.Analyzed && n.EstRows >= 0 && !n.Never():
					return paint(style.S.Faint, compact(n.EstRows*max(1, n.Loops)))
				}
				return ""
			}
			return ""
		},
	}
	left := t.Render("Plan", "", lw, h, true)
	if lw == w {
		return left, hints
	}
	return layout.Row(left, m.stepCard(p, sel, w-lw-layout.GapX, h)), hints
}

// compact writes a row count in at most six characters: 950, 12.3k, 4.1M.
func compact(v float64) string {
	switch {
	case v >= 1e9:
		return fmt.Sprintf("%.1fG", v/1e9)
	case v >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 1e4:
		return fmt.Sprintf("%.1fk", v/1e3)
	}
	return plan.Rows(v)
}

// labelW is the width of a step's labels, with the gap after them.
const labelW = 13

// shortLabels fit the plan's labels in labelW.
var shortLabels = map[string]string{
	"index condition": "index cond", "hash condition": "hash cond", "merge condition": "merge cond",
	"compared with": "compared to",
}

// stepCard shows one step: its numbers, what it reads, and the notes
// that explain it.
func (m Model) stepCard(p *plan.Plan, n *plan.Node, w, h int) string {
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, t string) []string { return strings.Split(st.Width(inner).Render(t), "\n") }
	var body []string
	head := style.S.Big.Render(safe.Line(n.Op))
	body = append(body, wrap(lipgloss.NewStyle(), head)...)
	if n.On != "" {
		body = append(body, wrap(style.S.Subtle, safe.Line(n.On))...)
	}
	body = append(body, "")
	row := func(k, v string) {
		if short, ok := shortLabels[k]; ok {
			k = short
		}
		for i, l := range wrap(style.S.Text, v) {
			label := ""
			if i == 0 {
				label = k
			}
			body = append(body, style.S.Muted.Render(layout.Fit(label, labelW))+l)
		}
	}
	inner -= labelW
	if p.Analyzed && !n.Never() {
		t := plan.Ms(n.Self)
		if len(n.Children) > 0 {
			t += " here, " + plan.Ms(n.Time) + " with the steps below"
		}
		if p.Execution > 0 {
			t += fmt.Sprintf(" (%.0f%%)", 100*p.Share(n))
		}
		row("time", t)
		r := plan.Rows(n.Total())
		if n.EstRows >= 0 {
			r += ", estimated " + plan.Rows(n.EstRows*max(1, n.Loops))
		}
		row("rows", r)
		switch {
		case n.Parallel:
			row("processes", plan.Rows(n.Loops)+fmt.Sprintf(" at once, %s rows each", plan.Rows(n.Rows)))
		case n.Loops > 1:
			row("loops", plan.Rows(n.Loops)+fmt.Sprintf(", %s rows each", plan.Rows(n.Rows)))
		}
		if n.Removed > 0 {
			row("dropped", plan.Rows(n.Removed*max(1, n.Loops))+" rows read and filtered out")
		}
	} else if n.EstRows >= 0 {
		row("rows", "about "+plan.Rows(n.EstRows)+", estimated")
	}
	if n.Cost >= 0 {
		row("cost", fmt.Sprintf("%.1f, in the planner's units", n.Cost))
	}
	if n.Hit+n.Read > 0 {
		row("pages", fmt.Sprintf("%s in memory, %s read", plan.Rows(float64(n.Hit)), plan.Rows(float64(n.Read))))
	}
	for _, d := range n.Details {
		row(d.Label, safe.Line(d.Value))
	}
	inner += labelW
	notes := n.Notes
	if n == p.Root {
		notes = append(append([]plan.Note(nil), notes...), p.Notes...)
	}
	if len(notes) > 0 {
		body = append(body, "")
	}
	for _, no := range notes {
		mark, st := "· ", style.S.Subtle
		switch no.Level {
		case plan.Tip:
			mark, st = "→ ", style.FG(style.C.Accent)
		case plan.Warn:
			mark, st = "▲ ", style.FG(colWait())
		}
		lines := strings.Split(style.S.Text.Width(inner-2).Render(no.Text), "\n")
		for i, l := range lines {
			lead := "  "
			if i == 0 {
				lead = st.Render(mark)
			}
			body = append(body, lead+l)
		}
	}
	return widget.Card("Step", "", body, w, h, false)
}

// sameStmt says whether a and b are one statement, spacing aside.
func sameStmt(a, b string) bool {
	return strings.Join(strings.Fields(a), " ") == strings.Join(strings.Fields(b), " ")
}
