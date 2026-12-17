package checkrun

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/measure"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// The widths cards are drawn at: wider lines are hard to read, and
// narrower ones have no room for a table.
const (
	MinWidth = 50
	maxWidth = 120
)

// Cards writes the results for a terminal w cells wide: a table for each
// file, then a card for each statement that needs a look.
func Cards(w io.Writer, rs []Result, width int) {
	width = max(MinWidth, min(maxWidth, width))
	var blocks []string
	for from := 0; from < len(rs); {
		to := from + 1
		for to < len(rs) && rs[to].File == rs[from].File {
			to++
		}
		blocks = append(blocks, fileCard(rs[from:to], width))
		for _, r := range rs[from:to] {
			if r.Err != nil || r.Report != nil && r.Report.Verdict >= check.Warn && r.Allow == "" {
				blocks = append(blocks, resultCard(r, width))
			}
			if r.Measured != nil {
				blocks = append(blocks, timesCard(r, width))
			}
		}
		from = to
	}
	foot := wrap(lipgloss.NewStyle(), totals(Tally(rs)), width-6)
	if s := smallest(rs); s != "" {
		foot = append(foot, wrap(style.S.Muted, s, width-6)...)
	}
	for i := range foot {
		foot[i] = "   " + strings.TrimRight(foot[i], " ") // in line with the cards' text
	}
	blocks = append(blocks, "\n"+strings.Join(foot, "\n"))
	fmt.Fprintln(w, strings.Join(blocks, "\n"))
}

// totals is the run in numbers, each in its verdict's colour.
func totals(c Count) string {
	if c.Judged() == 0 && c.Errors == 0 {
		return style.S.Big.Render(c.String())
	}
	parts := strings.Split(c.String(), ", ")
	for i, p := range parts {
		st := style.S.Muted
		switch _, what, _ := strings.Cut(p, " "); what {
		case "good":
			st = style.FG(style.C.Green)
		case "risky":
			st = style.FG(style.C.Yellow)
		case "bad", "too slow", "could not be checked":
			st = style.FG(style.C.Red)
		}
		parts[i] = st.Render(p)
	}
	return strings.Join(parts, style.S.Faint.Render("  ·  "))
}

func wrap(st lipgloss.Style, s string, w int) []string {
	return strings.Split(st.Width(w).Render(s), "\n")
}

// state is a result's mark, its word and their colour, which mean what
// they do in the Check view.
func state(r Result) (mark, word string, st lipgloss.Style) {
	switch {
	case r.Err != nil:
		return "!", "not checked", style.FG(style.C.Red)
	case r.Report == nil:
		return "–", "skipped", style.S.Muted
	case r.Report.Verdict < check.Warn && !r.TooSlow:
		return "✓", "good", style.FG(style.C.Green)
	case r.Allow != "":
		return "▲", "allowed", style.S.Muted
	case r.Report.Verdict < check.Warn:
		return "✕", "too slow", style.FG(style.C.Red)
	case r.Report.Verdict == check.Bad:
		return "✕", "bad", style.FG(style.C.Red)
	}
	return "▲", "risky", style.FG(style.C.Yellow)
}

// label is what a statement goes by: its name, or how it begins.
func label(r Result) string {
	if r.Name != "" {
		return safe.Line(r.Name)
	}
	return strings.Join(strings.Fields(safe.Line(strings.ReplaceAll(r.Stmt, "\n", " "))), " ")
}

func why(r Result) string {
	switch {
	case r.Err != nil:
		return safe.Line(r.Err.Error())
	case r.Report == nil:
		return safe.Line(r.Skipped)
	case (r.Report.Verdict >= check.Warn || r.TooSlow) && r.Allow != "":
		return safe.Line(r.Allow)
	case r.TooSlow && r.Report.Verdict < check.Warn:
		return safe.Line(r.Measured.Headline)
	}
	return safe.Line(r.Report.Headline)
}

func rows(n float64) string {
	n = math.Round(n)
	switch {
	case n < 0:
		return ""
	case n < 10_000:
		return strconv.Itoa(int(n))
	case n < 999_500:
		return fmt.Sprintf("%.0fk", n/1e3)
	case n < 999_500_000:
		return fmt.Sprintf("%.1fM", n/1e6)
	}
	return fmt.Sprintf("%.1fG", n/1e9)
}

// fileCard is the table of one file's statements.
func fileCard(rs []Result, w int) string {
	inner := widget.CardInner(w)
	name := 5
	for _, r := range rs {
		name = max(name, layout.Width(label(r)))
	}
	cols := widget.FitColumns([]widget.Column{
		{ID: 0, Width: 1},
		{ID: 1, Title: "Line", Width: 4, Right: true, Prio: 2},
		{ID: 2, Title: "Query", Width: min(name, inner/3)},
		{ID: 3, Title: "Verdict", Width: 11},
		{ID: 4, Title: "Reads", Width: 6, Right: true, Prio: 1},
		{ID: 5, Title: "Why", Width: 20, Flex: true, Prio: 3},
	}, inner)
	line := func(cell func(widget.Column) string) string {
		var out []string
		for _, c := range cols {
			if c.Right {
				out = append(out, layout.FitLeft(cell(c), c.Width))
			} else {
				out = append(out, layout.Fit(cell(c), c.Width))
			}
		}
		return strings.Join(out, strings.Repeat(" ", widget.TableGap))
	}
	body := []string{line(func(c widget.Column) string { return style.S.Muted.Render(c.Title) })}
	for _, r := range rs {
		mark, word, st := state(r)
		body = append(body, line(func(c widget.Column) string {
			switch c.ID {
			case 0:
				return st.Render(mark)
			case 1:
				return style.S.Muted.Render(strconv.Itoa(r.Line))
			case 2:
				return style.S.Text.Render(label(r))
			case 3:
				return st.Render(word)
			case 4:
				if r.Report != nil {
					return style.S.Subtle.Render(rows(r.Report.Reads))
				}
				return ""
			}
			return style.S.Subtle.Render(why(r))
		}))
	}
	info := fmt.Sprintf("%d statements", len(rs))
	if len(rs) == 1 {
		info = "1 statement"
	}
	return card(safe.Line(rs[0].File), style.S.Muted.Render(info), body, w)
}

// resultCard says what is wrong with one statement, and what would help.
func resultCard(r Result, w int) string {
	inner := widget.CardInner(w)
	mark, word, st := state(r)
	title := fmt.Sprintf("line %d", r.Line)
	if r.Name != "" {
		title = safe.Line(r.Name) + " · " + title
	}
	info := st.Render(mark + " " + word)
	var body []string
	if r.Name == "" { // the table cuts it short
		body = append(wrap(style.S.Muted, label(r), inner), "")
		if len(body) > 4 {
			body = append(body[:3], style.S.Muted.Render("…"), "")
		}
	}
	if r.Err != nil {
		return card(title, info, append(body, wrap(style.S.Text, safe.Text(r.Err.Error()), inner)...), w)
	}
	said := len(body)
	fixed := map[string]bool{}
	for _, f := range r.Report.Findings {
		if f.Level < check.Warn {
			continue
		}
		if len(body) > said {
			body = append(body, "")
		}
		body = append(body, wrap(style.S.Big, safe.Line(f.Title), inner)...)
		about := safe.Line(f.Topic)
		if f.Growth == check.Flat {
			about += " · its cost stays flat as the data grows"
		} else if f.Growth != "" {
			about += " · its cost grows " + f.Growth
		}
		body = append(body, wrap(style.S.Muted, about, inner)...)
		for _, t := range f.Text {
			body = append(body, wrap(style.S.Subtle, safe.Text(t), inner)...)
		}
		if f.Fix != "" && !fixed[f.Fix] {
			fixed[f.Fix] = true
			body = append(body, "", style.FG(style.C.Accent).Render("Would help"))
			body = append(body, wrap(style.S.Text, safe.Text(f.Fix), inner)...)
		}
	}
	return card(title, info, body, w)
}

// timesCard is how long a statement took with each set of values, and
// what that means.
func timesCard(r Result, w int) string {
	inner := widget.CardInner(w)
	m := r.Measured
	cols := widget.FitColumns(measure.Columns(m), inner)
	row := func(cells []string, st func(id int) lipgloss.Style) string {
		var out []string
		for _, c := range cols {
			cell := st(c.ID).Render(cells[c.ID])
			if c.Right {
				out = append(out, layout.FitLeft(cell, c.Width))
			} else {
				out = append(out, layout.Fit(cell, c.Width))
			}
		}
		return strings.Join(out, strings.Repeat(" ", widget.TableGap))
	}
	var titles []string
	for _, c := range measure.Columns(m) {
		titles = append(titles, c.Title)
	}
	colour := map[check.Level]lipgloss.Style{check.Good: style.FG(style.C.Green), check.Warn: style.FG(style.C.Yellow), check.Bad: style.FG(style.C.Red)}
	body := append(wrap(style.S.Big, safe.Line(m.Headline), inner), "", row(titles, func(int) lipgloss.Style { return style.S.Muted }))
	for _, c := range m.Cases {
		body = append(body, row(measure.Cells(m, c), func(id int) lipgloss.Style {
			switch id {
			case measure.ColTime:
				return colour[measure.Level(c)]
			case measure.ColCase:
				return style.S.Text
			}
			return style.S.Subtle
		}))
	}
	for _, f := range m.Findings {
		if f.Level < check.Warn && f.Topic != "plan" && f.Topic != "load" || f.Topic == "time" {
			continue
		}
		body = append(body, "")
		body = append(body, wrap(style.S.Text, safe.Line(f.Title), inner)...)
		if f.Level >= check.Warn || f.Topic == "plan" {
			for _, t := range f.Text {
				body = append(body, wrap(style.S.Muted, safe.Text(t), inner)...)
			}
		}
	}
	title := fmt.Sprintf("line %d", r.Line)
	if r.Name != "" {
		title = safe.Line(r.Name) + " · " + title
	}
	info := style.S.Muted.Render("measured")
	if r.TooSlow {
		info = style.FG(style.C.Red).Render("✕ too slow")
	}
	return card(title, info, body, w)
}

// card is as tall as its body, with a blank row before the bottom edge.
func card(title, info string, body []string, w int) string {
	if room := w - 8 - layout.Width(info) - 4; layout.Width(title) > room { // the info is worth more than a path's start
		r := []rune(title)
		for len(r) > 0 && layout.Width(string(r)) > room-1 {
			r = r[1:]
		}
		title = "…" + string(r)
	}
	return widget.Card(title, info, append(body, ""), w, len(body)+1+widget.CardChrome, false)
}
