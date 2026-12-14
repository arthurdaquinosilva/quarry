package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// topState is the Activity view's list of statements by total time.
type topState struct {
	on      bool
	list    []db.TopQuery
	note    string
	err     error
	loading bool
	cur     widget.Cursor
}

type topMsg struct {
	list []db.TopQuery
	note string
	err  error
}

func (m Model) loadTop() (Model, tea.Cmd) {
	m.top.loading = true
	d := m.db
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		list, note, err := d.TopQueries(ctx)
		return topMsg{list, note, err}
	}
}

func (m Model) topKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	t := &m.top
	n, rows := len(t.list), m.activityRows()
	switch msg.String() {
	case "down", "j":
		t.cur.Move(1, n, rows)
	case "up", "k":
		t.cur.Move(-1, n, rows)
	case "home", "g":
		t.cur.Move(-n, n, rows)
	case "end", "G":
		t.cur.Move(n, n, rows)
	case "pgdown":
		t.cur.Move(rows, n, rows)
	case "pgup":
		t.cur.Move(-rows, n, rows)
	case "t", "esc":
		t.on = false
		m.activity.at = time.Time{}
		return m.activityAfterKey()
	case "r":
		return m.loadTop()
	case "e", "enter":
		if t.cur.Pos < n {
			q := m.newQuery(t.list[t.cur.Pos].Query)
			m.tab = tabQuery
			m.note = "the statement as the server keeps it: its literals are placeholders ($1, ?), which ctrl+r asks for"
			return m, m.openSession(q)
		}
	case "X":
		m.question = &question{msg: "Start the statistics again, for every user of this database server?", yes: func(m Model) (Model, tea.Cmd) {
			d := m.db
			m.top.loading = true
			return m, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := d.ResetTopQueries(ctx); err != nil {
					return topMsg{err: err}
				}
				list, note, err := d.TopQueries(ctx)
				return topMsg{list, note, err}
			}
		}}
	}
	return m, nil
}

func (m Model) topView(w, h int) (string, []string) {
	t := m.top
	hints := []string{chrome.Hint("↑↓", "select"), chrome.Hint("e", "open in a tab"), chrome.Hint("r", "read again"),
		chrome.Hint("X", "reset"), chrome.Hint("t", "sessions"), chrome.Hint("?", "all keys")}
	top, bottom := activitySplit(h)
	var total float64
	for _, q := range t.list {
		total += q.Total
	}
	info := fmt.Sprintf("%s in %s statements", plan.Ms(total), compact(float64(len(t.list))))
	if t.loading {
		info = "reading…"
	}
	var above string
	switch {
	case t.err != nil:
		above = widget.Card("Top queries", "", strings.Split(style.FG(colBad()).Width(widget.CardInner(w)).Render(safe.Text(t.err.Error())), "\n"), w, top, true)
	case t.list == nil && t.note != "":
		above = widget.Card("Top queries", "", strings.Split(style.S.Muted.Width(widget.CardInner(w)).Render(t.note), "\n"), w, top, true)
	default:
		tb := widget.Table{
			Columns: []widget.Column{
				{ID: 0, Title: "Statement", Width: 20, Flex: true},
				{ID: 1, Title: "Total", Width: 9, Right: true},
				{ID: 2, Title: "", Width: 8, Prio: 4},
				{ID: 3, Title: "Calls", Width: 8, Right: true, Prio: 1},
				{ID: 4, Title: "Mean", Width: 9, Right: true, Prio: 2},
				{ID: 5, Title: "Rows", Width: 8, Right: true, Prio: 3},
			},
			Rows:   len(t.list),
			Cursor: t.cur,
			Empty:  "no statements yet",
			Cell: func(i int, c widget.Column, sel bool) string {
				q := t.list[i]
				paint := func(st lipgloss.Style, v string) string {
					if sel {
						return v
					}
					return st.Render(v)
				}
				switch c.ID {
				case 0:
					return paint(style.S.Text, layout.Fit(oneLine(safe.Line(q.Query)), c.Width))
				case 1:
					return paint(style.S.Text, plan.Ms(q.Total))
				case 2:
					frac := 0.0
					if total > 0 {
						frac = q.Total / total
					}
					if sel {
						return widget.PlainBar(frac, c.Width)
					}
					return widget.Bar(frac, c.Width, style.C.Accent)
				case 3:
					return paint(style.S.Subtle, compact(float64(q.Calls)))
				case 4:
					return paint(style.S.Subtle, plan.Ms(q.Mean))
				case 5:
					return paint(style.S.Subtle, compact(float64(q.Rows)))
				}
				return ""
			},
		}
		above = tb.Render("Top queries", info, w, top, true)
	}
	if bottom == 0 {
		return above, hints
	}
	return layout.Stack(above, m.topCard(w, bottom, total)), hints
}

// topCard explains the selected statement: where its time goes.
func (m Model) topCard(w, h int, total float64) string {
	t := m.top
	inner := widget.CardInner(w)
	if t.cur.Pos >= len(t.list) {
		body := strings.Split(style.S.Muted.Width(inner).Render("The statements that took most time in all, since the statistics were reset: a quick statement run a million times can cost more than one slow report. Tune from the top."), "\n")
		return widget.Card("Statement", "", body, w, h, false)
	}
	q := t.list[t.cur.Pos]
	var body []string
	body = append(body, strings.Split(style.S.Subtle.Width(inner).Render(safe.Text(sqltext.Format(q.Query, m.db.Dialect))), "\n")...)
	body = append(body, "")
	share := 0.0
	if total > 0 {
		share = 100 * q.Total / total
	}
	facts := []string{fmt.Sprintf("%s in all (%.0f%% of the listed time), %s calls of %s each", plan.Ms(q.Total), share, compact(float64(q.Calls)), plan.Ms(q.Mean))}
	if q.Calls > 0 {
		per := float64(q.Rows) / float64(max(1, q.Calls))
		unit := " rows a call"
		if per == 1 {
			unit = " row a call"
		}
		facts = append(facts, compact(per)+unit)
	}
	if q.Examined >= 0 && q.Rows > 0 && q.Examined > 10*q.Rows {
		facts = append(facts, fmt.Sprintf("read %s rows to return %s: %.0f× more than it needed, an index may be missing (e opens it, ctrl+x explains it)",
			compact(float64(q.Examined)), compact(float64(q.Rows)), float64(q.Examined)/float64(q.Rows)))
	}
	if q.HitPct >= 0 && q.HitPct < 90 {
		facts = append(facts, fmt.Sprintf("%.0f%% of its pages were in memory: the rest came from the disk or the OS cache", q.HitPct))
	}
	for _, f := range facts {
		body = append(body, strings.Split(style.S.Muted.Width(inner).Render("· "+f), "\n")...)
	}
	return widget.Card("Statement", "", body, w, h, false)
}
