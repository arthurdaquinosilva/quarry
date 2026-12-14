package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// profileState is a column of the result being described.
type profileState struct {
	col, typ string
	p        *db.ColumnProfile
	err      error
	running  bool
	cancel   context.CancelFunc
}

type profileMsg struct {
	tab int
	col string
	p   *db.ColumnProfile
	err error
}

// profileColumn describes the result's selected column, reading the
// whole result again, not only the rows fetched.
func (m Model) profileColumn(q *queryTab) (Model, tea.Cmd) {
	if q.res == nil || q.col >= len(q.res.Columns) {
		return m, nil
	}
	f := q.res.Columns[q.col]
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	q.profile = &profileState{col: f.Name, typ: f.Type, running: true, cancel: cancel}
	d, query, id := m.db, q.ran.Text, q.id
	return m, func() tea.Msg {
		defer cancel()
		p, err := d.ProfileColumn(ctx, query, f.Name)
		return profileMsg{id, f.Name, p, err}
	}
}

func (m Model) updateProfile(msg profileMsg) (Model, tea.Cmd) {
	q := m.find(msg.tab)
	if q == nil || q.profile == nil || q.profile.col != msg.col {
		return m, nil
	}
	q.profile.p, q.profile.err, q.profile.running = msg.p, msg.err, false
	return m, nil
}

func (m Model) profileCard(q *queryTab, w, h int) string {
	s := q.profile
	inner := widget.CardInner(w)
	title := "Profile: " + safe.Line(s.col)
	switch {
	case s.running:
		return widget.Card(title, "", []string{style.S.Muted.Render("reading the whole result… ctrl+c stops")}, w, h, true)
	case s.err != nil:
		return widget.Card(title, "", strings.Split(style.S.Text.Width(inner).Render(safe.Text(s.err.Error())), "\n"), w, h, true)
	}
	p := s.p
	pct := func(n int64) string {
		if p.Rows == 0 {
			return "–"
		}
		return format.Percent(100 * float64(n) / float64(p.Rows))
	}
	fact := func(label, v string) string {
		return style.S.Muted.Render(fmt.Sprintf("%-10s", label)) + "  " + style.S.Text.Render(v)
	}
	body := []string{
		style.S.Big.Render(exact(int(p.Rows)) + " rows"),
		"",
		fact("nulls", fmt.Sprintf("%s (%s)", exact(int(p.Nulls)), pct(p.Nulls))),
	}
	if p.Distinct >= 0 {
		d := exact(int(p.Distinct)) + " distinct"
		switch {
		case p.Distinct == p.Rows-p.Nulls && p.Distinct > 1:
			d += ": every value is different, a key could be made of it"
		case p.Distinct == 1:
			d += ": one value only"
		}
		body = append(body, fact("values", d))
	}
	if p.Min != "" || p.Max != "" {
		body = append(body, fact("range", layout1(safe.Line(p.Min), inner/2-8)+"  …  "+layout1(safe.Line(p.Max), inner/2-8)))
	}
	if p.Lengths != nil && isTextType(s.typ) {
		body = append(body, fact("length", fmt.Sprintf("%d to %d characters, %d on average", p.Lengths[0], p.Lengths[2], p.Lengths[1])))
	}
	if len(p.Common) > 0 && p.Distinct != p.Rows {
		body = append(body, "", style.S.Muted.Render("Most common"))
		barW := max(4, min(24, inner/4))
		valW, top := 4, int64(1)
		for _, c := range p.Common {
			valW = max(valW, displayWidth(safe.Line(c.Value)))
			top = max(top, c.N)
		}
		valW = min(valW, max(8, inner-barW-12))
		for _, c := range p.Common {
			v := safe.Line(c.Value)
			st := style.S.Text
			if c.Null {
				v, st = "NULL", style.S.Faint
			}
			n := max(1, int(float64(barW)*float64(c.N)/float64(top)+0.5)) // against the most common
			bar := style.FG(style.C.Accent).Render(strings.Repeat("━", n)) + style.S.Faint.Render(strings.Repeat("─", barW-n))
			body = append(body, st.Render(fmt.Sprintf("%-*s", valW, layout1(v, valW)))+"  "+bar+"  "+style.S.Muted.Render(fmt.Sprintf("%7s", pct(c.N))))
		}
	}
	info := style.S.Muted.Render(strings.ToLower(s.typ) + " · esc closes")
	return widget.Card(title, info, body, w, h, true)
}

// layout1 cuts s to n columns.
func layout1(s string, n int) string {
	if displayWidth(s) <= n {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && displayWidth(string(r))+1 > n {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

func isTextType(t string) bool {
	t = strings.ToLower(t)
	return t == "" || strings.Contains(t, "char") || strings.Contains(t, "text") || strings.Contains(t, "string") || strings.Contains(t, "name")
}
