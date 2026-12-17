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
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

type measureMsg struct {
	tab  int
	stmt string
	r    *measure.Result
	err  error
}

// measureStmt runs the statement checked for its times, asking first on
// production.
func (m Model) measureStmt() (Model, tea.Cmd) {
	s := m.plan
	q := m.find(s.tab)
	switch {
	case q == nil || s.stmt == "" || s.running:
		return m, nil
	case q.running:
		m.note, m.noteErr = "a statement is running in this tab: ctrl+c cancels it", true
		return m, nil
	case q.sess == nil || m.cat == nil:
		m.note, m.noteErr = "not connected yet: try again in a moment", true
		return m, nil
	}
	if err := db.OnlyReads(s.stmt, m.db.Dialect); err != nil {
		m.note, m.noteErr = "not measured: "+err.Error(), false
		return m, nil
	}
	if m.prof.Env == profile.Production {
		m.question = &question{msg: "PRODUCTION: run this statement several times, with common and rare values, to time it?",
			yes: func(m Model) (Model, tea.Cmd) { return m.runMeasure(m.find(s.tab), s.stmt) }}
		return m, nil
	}
	return m.runMeasure(q, s.stmt)
}

func (m Model) runMeasure(q *queryTab, stmt string) (Model, tea.Cmd) {
	if q == nil || q.sess == nil || q.running {
		return m, nil
	}
	if q.res != nil {
		q.res.Close()
		q.res = nil
	}
	p := &m.plan
	p.measuring, p.measured, p.err, p.running, p.started, p.mcur, p.coff = true, nil, nil, true, time.Now(), widget.Cursor{}, 0
	q.running, q.started, q.script = true, time.Now(), nil
	s, id, cat, d, o := q.sess, q.id, m.cat, m.db.Dialect, m.opts.Measure
	return m, tea.Batch(m.tick(), func() tea.Msg {
		r, err := measure.Run(context.Background(), s, cat, d, stmt, o)
		return measureMsg{id, stmt, r, err}
	})
}

func (m Model) updateMeasure(msg measureMsg) (Model, tea.Cmd) {
	if q := m.find(msg.tab); q != nil {
		q.running = false
		if msg.err != nil && db.IsConnLost(msg.err) {
			m.plan.running, m.plan.err = false, msg.err
			return m.lost(q)
		}
	}
	if s := &m.plan; msg.tab == s.tab && msg.stmt == s.stmt && s.running && s.measuring {
		s.running, s.measured, s.err = false, msg.r, msg.err
	}
	return m, nil
}

// measureRows are what the times mean, and what they cannot say last.
func measureRows(r *measure.Result) []check.Finding {
	if r == nil {
		return nil
	}
	out := append([]check.Finding(nil), r.Findings...)
	if len(r.Caveats) > 0 {
		out = append(out, check.Finding{Level: check.Info, Topic: "measurement", Title: "How far to trust this", Text: r.Caveats})
	}
	return out
}

// measureSplit is the sizes of the card of times, over the findings and
// the selected one's text beside or under them.
func measureSplit(w, h, cases int) (th, fw, fh int) {
	th = min(widget.CardChrome+cases+4, max(widget.CardChrome+2, h-layout.GapY-widget.CardChrome-3))
	rest := h - th - layout.GapY
	if w >= 100 {
		return th, max(48, w*9/20), rest
	}
	return th, w, rest
}

func (m Model) measureKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	s := &m.plan
	list := measureRows(s.measured)
	n := len(list)
	bw, bh := chrome.BodySize(m.w, m.h)
	cases := 1
	if s.measured != nil {
		cases = len(s.measured.Cases)
	}
	_, _, fh := measureSplit(bw, bh, cases)
	rows := max(1, widget.TableRows(fh, 0))
	was := s.mcur.Pos
	switch msg.String() {
	case "down", "j":
		s.mcur.Move(1, n, rows)
	case "up", "k":
		s.mcur.Move(-1, n, rows)
	case "home", "g":
		s.mcur.Move(-n, n, rows)
	case "end", "G":
		s.mcur.Move(n, n, rows)
	case "pgdown", " ", ".":
		s.coff += 5 // measureView stops at the end
	case "pgup", ",":
		s.coff = max(0, s.coff-5)
	case "m", "r":
		return m.measureStmt()
	case "x":
		if q := m.find(s.tab); q != nil && !s.running {
			return m.explain(q, s.stmt)
		}
	case "ctrl+c":
		if q := m.find(s.tab); q != nil && s.running {
			return m.cancel(q)
		}
		return m, tea.Quit
	case "e":
		m.tab = tabQuery
	}
	if s.mcur.Pos != was {
		s.coff = 0
	}
	return m, nil
}

func (m Model) measureView(w, h int) (string, []string) {
	s := m.plan
	hints := []string{chrome.Hint("↑↓", "finding"), chrome.Hint("c", "check"), chrome.Hint("m", "measure again"), chrome.Hint("x", "its plan"),
		chrome.Hint("e", "editor"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, t string) []string { return strings.Split(st.Width(inner).Render(t), "\n") }
	switch {
	case s.running:
		body := []string{style.S.Big.Render(took(time.Since(s.started))), ""}
		body = append(body, wrap(style.S.Muted, "running it a few times with common and rare values, read-only · ctrl+c cancels")...)
		body = append(body, "")
		body = append(body, wrap(style.S.Subtle, oneLine(safe.Line(s.stmt)))...)
		return widget.Card("Measure", style.FG(colWait()).Render("●"), body, w, h, true), hints
	case s.err != nil || s.measured == nil:
		msg := "nothing was measured"
		if s.err != nil {
			msg = s.err.Error()
		}
		body := wrap(style.FG(colBad()), safe.Text(msg))
		if hint := db.ErrorHint(s.err); s.err != nil && hint != "" {
			body = append(body, "")
			body = append(body, wrap(style.S.Subtle, hint)...)
		}
		return widget.Card("Measure", "", body, w, h, true), hints
	}
	r := s.measured
	th, fw, fh := measureSplit(w, h, len(r.Cases))
	top := m.measureCard(r, w, th)
	if fh < widget.CardChrome+2 {
		return m.measureCard(r, w, h), hints
	}
	list := measureRows(r)
	sel := list[min(s.mcur.Pos, len(list)-1)]
	text := func(w, h int) string {
		body := m.findingText(sel, widget.CardInner(w), false)
		info := ""
		if over := len(body) - widget.CardBody(h); over > 0 {
			off := min(s.coff, over)
			body = body[off:]
			info = style.S.Muted.Render("pgdn more")
			if off == over {
				info = style.S.Muted.Render("pgup back")
			}
		}
		return widget.Card(safe.Line(sel.Topic), info, body, w, h, false)
	}
	if fw == w { // narrow: the selected finding alone, the arrows going through them
		return layout.Stack(top, text(w, fh)), hints
	}
	t := widget.Table{
		Columns: []widget.Column{{ID: 0, Width: 1}, {ID: 1, Title: "What it means", Width: 20, Flex: true}},
		Rows:    len(list), Cursor: s.mcur,
		Cell: func(i int, c widget.Column, selected bool) string {
			mark, st := levelMark(list[i].Level)
			v := mark
			if c.ID == 1 {
				v, st = layout.Fit(safe.Line(list[i].Title), c.Width), style.S.Text
			}
			if selected {
				return v
			}
			return st.Render(v)
		},
	}
	return layout.Stack(top, layout.Row(t.Render("Findings", "", fw, fh, true), text(w-fw-layout.GapX, fh))), hints
}

// measureCard is the headline over the times of each case.
func (m Model) measureCard(r *measure.Result, w, h int) string {
	inner := widget.CardInner(w)
	word := map[check.Level]string{check.Good: "Quick", check.Warn: "Slow", check.Bad: "Too slow"}[r.Verdict]
	mark, col := levelMark(r.Verdict)
	first := mark + " " + word + "  "
	cols := measure.Columns(r)
	row := func(cells []string, st func(id int) lipgloss.Style) string {
		var out []string
		for _, c := range widget.FitColumns(cols, inner) {
			fit := layout.Fit
			if c.Right {
				fit = layout.FitLeft
			}
			out = append(out, fit(st(c.ID).Render(layout.Fit(cells[c.ID], min(c.Width, lipgloss.Width(cells[c.ID])))), c.Width))
		}
		return strings.Join(out, strings.Repeat(" ", widget.TableGap))
	}
	titles := make([]string, len(cols))
	for i, c := range cols {
		titles[i] = c.Title
	}
	body := []string{
		col.Bold(true).Render(first) + style.S.Text.Render(layout.Fit(safe.Line(r.Headline), max(0, inner-lipgloss.Width(first)))),
		style.S.Subtle.Render(layout.Fit(oneLine(safe.Line(m.plan.stmt)), inner)), "",
		row(titles, func(int) lipgloss.Style { return style.S.Muted }),
	}
	if widget.CardBody(h) < len(body)+len(r.Cases) {
		body = append(body[:1], body[3:]...)
	}
	for _, c := range r.Cases {
		lev, st := style.S.Text, levelOf(c)
		body = append(body, row(measure.Cells(r, c), func(id int) lipgloss.Style {
			switch id {
			case measure.ColTime:
				return st
			case measure.ColCase:
				return lev
			}
			return style.S.Subtle
		}))
	}
	info := ""
	if n := len(r.Cases[0].Took); n > 0 {
		info = style.S.Muted.Render(fmt.Sprintf("ran for real, read-only · %s there and back", measure.Ms(r.RoundTrip)))
	}
	return widget.Card("Measure", info, body, w, h, false)
}

func levelOf(c measure.Case) lipgloss.Style {
	_, st := levelMark(measure.Level(c))
	return st.Bold(true)
}
