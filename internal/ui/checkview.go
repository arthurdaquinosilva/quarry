package ui

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

type checkMsg struct {
	tab  int
	stmt string
	r    *check.Report
	err  error
}

// checkCurrent judges the statement under the cursor without running it,
// in the Plan view.
func (m Model) checkCurrent() (Model, tea.Cmd) {
	q := m.q()
	st, ok := sqltext.At(q.ed.Text(), q.ed.Offset(), m.db.Dialect)
	if !ok {
		m.note, m.noteErr = "nothing to check here", false
		return m, nil
	}
	return m.withParams(q, st, func(m Model, st sqltext.Stmt) (Model, tea.Cmd) { return m.check(m.q(), st.Text) })
}

func (m Model) check(q *queryTab, stmt string) (Model, tea.Cmd) {
	switch {
	case q.running:
		m.note, m.noteErr = "a statement is running in this tab: ctrl+c cancels it", true
		return m, nil
	case q.sess == nil:
		m.note, m.noteErr = "the session is not open yet", true
		return m, nil
	case m.cat == nil:
		m.note, m.noteErr = "the catalog is still being read: try again in a moment", true
		return m, nil
	}
	if q.res != nil {
		q.res.Close()
		q.res = nil
	}
	m.tab = tabPlan
	m.plan = planState{stmt: stmt, tab: q.id, running: true, started: time.Now(), checking: true}
	q.running, q.started, q.script = true, time.Now(), nil
	q.ran, q.err = sqltext.Stmt{Start: -1, End: -1, Text: stmt}, nil
	s, id, cat, d := q.sess, q.id, m.cat, m.db.Dialect
	return m, tea.Batch(m.tick(), func() tea.Msg {
		r, err := check.Run(context.Background(), s, cat, d, stmt)
		return checkMsg{id, stmt, r, err}
	})
}

func (m Model) updateCheck(msg checkMsg) (Model, tea.Cmd) {
	if q := m.find(msg.tab); q != nil {
		q.running = false
		if msg.err != nil && db.IsConnLost(msg.err) {
			m.plan.running, m.plan.err = false, msg.err
			return m.lost(q)
		}
	}
	if msg.tab != m.plan.tab || msg.stmt != m.plan.stmt || !m.plan.running {
		return m, nil
	}
	s := &m.plan
	s.running, s.report, s.err = false, msg.r, msg.err
	if msg.r != nil && msg.r.Plan != nil && len(msg.r.Plan.Nodes) > 0 {
		s.p = msg.r.Plan
		s.prefix = treePrefix(s.p)
	}
	return m, nil
}

// toggleCheck goes between a check's report and the plan behind it, or
// checks the statement explained last.
func (m Model) toggleCheck() (Model, tea.Cmd) {
	s := &m.plan
	switch {
	case s.running:
	case s.measuring && s.report != nil:
		s.measuring, s.err, s.coff = false, nil, 0
	case s.measuring:
		if q := m.find(s.tab); q != nil {
			return m.check(q, s.stmt)
		}
	case s.report != nil && s.checking && s.p == nil:
		m.note, m.noteErr = "the statement reads no table, so it has no plan to show", false
	case s.report != nil:
		s.checking = !s.checking
	case s.stmt != "":
		if q := m.find(s.tab); q != nil {
			return m.check(q, s.stmt)
		}
	case m.state == connected:
		return m.checkCurrent()
	}
	return m, nil
}

// checkRows are the report's findings, and what it cannot see last.
func checkRows(r *check.Report) []check.Finding {
	if r == nil {
		return nil
	}
	out := append([]check.Finding(nil), r.Findings...)
	if len(r.Caveats) > 0 {
		out = append(out, check.Finding{Level: check.Info, Topic: "estimates", Title: "What this report cannot see", Text: r.Caveats})
	}
	return out
}

func (m Model) checkKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	s := &m.plan
	list := checkRows(s.report)
	n := len(list)
	_, bh := chrome.BodySize(m.w, m.h)
	bw, _ := chrome.BodySize(m.w, m.h)
	lw, lh := checkSplit(bw, bh)
	rows := widget.TableRows(lh, checkAbove(lw < bw))
	was := s.ccur.Pos
	defer func() {
		if s.ccur.Pos != was {
			s.coff = 0
		}
	}()
	switch k := msg.String(); k {
	case "down", "j":
		s.ccur.Move(1, n, rows)
	case "up", "k":
		s.ccur.Move(-1, n, rows)
	case "home", "g":
		s.ccur.Move(-n, n, rows)
	case "end", "G":
		s.ccur.Move(n, n, rows)
	case "pgdown", " ", ".":
		if s.ccur.Pos < n {
			w, h := bw, bh-lh-layout.GapY
			if lw < bw {
				w, h = bw-lw-layout.GapX, bh
			}
			over := len(m.findingText(list[s.ccur.Pos], widget.CardInner(w), lw < bw)) - widget.CardBody(h)
			s.coff = min(max(0, over), s.coff+max(1, widget.CardBody(h)-1))
		}
	case "pgup", ",":
		s.coff = max(0, s.coff-5)
	case "f":
		if s.ccur.Pos >= n || list[s.ccur.Pos].Fix == "" {
			m.note, m.noteErr = "no SQL is suggested for this one", false
			return m, nil
		}
		q := m.newQuery(list[s.ccur.Pos].Fix)
		m.tab = tabQuery
		m.note, m.noteErr = "not run: read it, then ctrl+r. Check the query again afterwards", false
		return m, m.openSession(q)
	case "m":
		return m.measureStmt()
	case "r", "x":
		q := m.find(s.tab)
		if q == nil || s.stmt == "" || s.running {
			return m, nil
		}
		if k == "r" {
			return m.check(q, s.stmt)
		}
		if sqltext.Classify(s.stmt, m.db.Dialect).Writes {
			m.note, m.noteErr = "it writes, so it is not run here: ctrl+r in the editor previews it", false
			return m, nil
		}
		return m.explain(q, s.stmt)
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

// checkAbove is the number of lines over the findings: the verdict, the
// headline in two, the statement and the totals; or, where the terminal is
// narrow, the verdict with the headline, and the totals.
func checkAbove(wide bool) int {
	if wide {
		return 5
	}
	return 2
}

// checkSplit is the size of the list of findings: beside the selected
// one's card, or above it where the terminal is narrow.
func checkSplit(w, h int) (lw, lh int) {
	if w >= 100 {
		return max(54, w*11/20), h
	}
	return w, max(min(h, 10), h/2)
}

func levelMark(l check.Level) (string, lipgloss.Style) {
	switch l {
	case check.Bad:
		return "✕", style.FG(colBad())
	case check.Warn:
		return "▲", style.FG(colWait())
	case check.Good:
		return "✓", style.FG(colOK())
	}
	return "·", style.S.Muted
}

func (m Model) checkView(w, h int) (string, []string) {
	s := m.plan
	hints := []string{chrome.Hint("↑↓", "finding"), chrome.Hint("c", "plan"), chrome.Hint("r", "check again"), chrome.Hint("e", "editor"),
		chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, t string, w int) []string { return strings.Split(st.Width(w).Render(t), "\n") }
	switch {
	case s.running:
		body := []string{style.S.Big.Render(took(time.Since(s.started))), style.S.Muted.Render("checking, without running it · ctrl+c cancels"), ""}
		body = append(body, wrap(style.S.Subtle, oneLine(safe.Line(s.stmt)), inner)...)
		return widget.Card("Check", style.FG(colWait()).Render("●"), body, w, h, true), hints
	case s.err != nil || s.report == nil:
		msg := "the check gave no report"
		if s.err != nil {
			msg = s.err.Error()
		}
		body := wrap(style.FG(colBad()), safe.Text(msg), inner)
		if hint := db.ErrorHint(s.err); s.err != nil && hint != "" {
			body = append(body, "")
			body = append(body, wrap(style.S.Subtle, hint, inner)...)
		}
		return widget.Card("Check", "", body, w, h, true), hints
	}
	r := s.report
	list := checkRows(r)
	lw, lh := checkSplit(w, h)
	in := widget.CardInner(lw)
	word := map[check.Level]string{check.Good: "Looks good", check.Warn: "Risky", check.Bad: "Bad"}[r.Verdict]
	mark, col := levelMark(r.Verdict)
	head := wrap(style.S.Text, safe.Line(r.Headline), in)
	if len(head) > 2 {
		head = []string{head[0], layout.Fit(strings.TrimRight(head[1], " "), max(0, in-1)) + "…"}
	}
	for len(head) < 2 {
		head = append(head, "")
	}
	totals := "not run"
	if r.Reads >= 0 {
		totals += " · reads about " + compact(math.Round(r.Reads))
	}
	if r.Returns >= 0 {
		verb := " · returns about "
		if r.Write != "" {
			verb = " · writes about "
		}
		totals += verb + compact(math.Round(r.Returns))
	}
	if r.Reads >= 0 || r.Returns >= 0 {
		totals += " rows"
	}
	above := []string{
		col.Bold(true).Render(mark + " " + word),
		head[0], head[1],
		style.S.Subtle.Render(layout.Fit(oneLine(safe.Line(s.stmt)), in)),
		style.S.Muted.Render(layout.Fit(totals, in)),
	}
	if lw == w {
		first := mark + " " + word + "  "
		above = []string{col.Bold(true).Render(first) + style.S.Text.Render(layout.Fit(safe.Line(r.Headline), max(0, in-lipgloss.Width(first)))), above[4]}
	}
	var sel check.Finding
	if len(list) > 0 {
		sel = list[min(s.ccur.Pos, len(list)-1)]
	}
	if sel.Fix != "" {
		hints = append([]string{hints[0], chrome.Hint("f", "open the fix")}, hints[1:]...)
	}
	if r.Write == "" {
		hints = append(hints[:len(hints)-2:len(hints)-2], append([]string{chrome.Hint("m", "measure")}, hints[len(hints)-2:]...)...)
	}
	t := widget.Table{
		Columns: []widget.Column{
			{ID: 0, Title: "", Width: 1},
			{ID: 1, Title: "Finding", Width: 20, Flex: true},
			{ID: 2, Title: "Cost", Width: 16, Prio: 1},
		},
		Rows: len(list), Cursor: s.ccur, Empty: "nothing to say",
		Above: above,
		Cell: func(i int, c widget.Column, selected bool) string {
			f := list[i]
			paint := func(st lipgloss.Style, v string) string {
				if selected {
					return v
				}
				return st.Render(v)
			}
			switch c.ID {
			case 0:
				mark, st := levelMark(f.Level)
				return paint(st, mark)
			case 1:
				return paint(style.S.Text, layout.Fit(safe.Line(f.Title), c.Width))
			case 2:
				return paint(style.S.Muted, f.Growth)
			}
			return ""
		},
	}
	left := t.Render("Check", "", lw, lh, true)
	if lw < w {
		return layout.Row(left, m.findingCard(sel, w-lw-layout.GapX, h, true)), hints
	}
	if h-lh-layout.GapY < 5 {
		return t.Render("Check", "", w, h, true), hints
	}
	return layout.Stack(left, m.findingCard(sel, w, h-lh-layout.GapY, false)), hints
}

// findingCard says one finding in full, scrolled by pgdn when it is long.
func (m Model) findingCard(f check.Finding, w, h int, wide bool) string {
	body := m.findingText(f, widget.CardInner(w), wide)
	info := ""
	if over := len(body) - widget.CardBody(h); over > 0 {
		off := min(m.plan.coff, over)
		body = body[off:]
		info = style.S.Muted.Render("pgdn more")
		if off == over {
			info = style.S.Muted.Render("pgup back")
		}
	}
	return widget.Card(safe.Line(f.Topic), info, body, w, h, false)
}

// findingText is a finding in full, and the SQL that would help.
func (m Model) findingText(f check.Finding, inner int, wide bool) (body []string) {
	line := func(st lipgloss.Style, s string) {
		body = append(body, strings.Split(st.Width(inner).Render(s), "\n")...)
	}
	line(style.S.Big, safe.Line(f.Title))
	if f.Growth != "" && wide { // else the list beside it has room to say so
		what := fmt.Sprintf("its cost grows %s", f.Growth)
		if f.Growth == check.Flat {
			what = "its cost stays flat as the data grows"
		}
		line(style.S.Muted, what)
	}
	if f.Fix != "" { // first, so a short card still shows it
		body = append(body, "", style.FG(style.C.Accent).Render("Would help")+style.S.Muted.Render("  f opens it in a tab"))
		line(style.S.Text, safe.Text(f.Fix))
		if m.db != nil && m.db.Dialect == sqltext.Postgres && strings.HasPrefix(f.Fix, "CREATE INDEX ON") {
			line(style.S.Muted, "On a live table, CREATE INDEX CONCURRENTLY builds it without blocking writes.")
		}
	}
	for _, p := range f.Text {
		body = append(body, "")
		line(style.S.Text, safe.Text(p))
	}
	return body
}
