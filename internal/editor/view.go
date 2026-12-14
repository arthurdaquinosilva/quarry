package editor

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
)

// ViewOptions say how to draw the editor.
type ViewOptions struct {
	Dialect sqltext.Dialect
	Focused bool // draw the cursor
	// Mark is the byte range of the statement under the cursor, marked in
	// the gutter; End 0 marks nothing.
	Mark struct{ Start, End int }
	// Error is the byte offset of an error the database reported, drawn
	// underlined in red; -1 for none.
	Error       int
	Placeholder string
}

// What each colour means in the editor (see ../ui/theme.go): keywords
// purple, strings teal, numbers orange, parameters cyan, comments muted.
type class int

const (
	cText class = iota
	cKeyword
	cString
	cNumber
	cParam
	cComment
	cPunct
	cError
	cSelect
)

func styles() [9]lipgloss.Style {
	sel := lipgloss.NewStyle().Background(style.C.SelectBg).Foreground(style.C.Text)
	if style.Mono() {
		sel = lipgloss.NewStyle().Reverse(true)
	}
	return [9]lipgloss.Style{
		cSelect:  sel,
		cText:    style.S.Text,
		cKeyword: style.FG(style.C.Purple).Bold(style.Mono()),
		cString:  style.FG(style.C.Teal),
		cNumber:  style.FG(style.C.Orange),
		cParam:   style.FG(style.C.Cyan),
		cComment: style.S.Muted.Italic(!style.Mono()).Faint(style.Mono()),
		cPunct:   style.S.Subtle,
		cError:   style.FG(style.C.Red).Underline(true),
	}
}

// classes returns, for each line, the class of each rune.
func (e *Editor) classes(o ViewOptions) [][]class {
	out := make([][]class, len(e.lines))
	for i, l := range e.lines {
		out[i] = make([]class, len(l))
	}
	row, col := 0, 0
	text := e.Text()
	for _, t := range sqltext.Lex(text, o.Dialect) {
		c := cText
		switch t.Kind {
		case sqltext.Word:
			if sqltext.IsKeyword(t) {
				c = cKeyword
			}
		case sqltext.String:
			c = cString
		case sqltext.Number:
			c = cNumber
		case sqltext.Param:
			c = cParam
		case sqltext.Comment:
			c = cComment
		case sqltext.Punct:
			c = cPunct
		}
		off := t.Pos
		for _, r := range t.Text {
			if r == '\n' {
				row, col = row+1, 0
			} else {
				if row < len(out) && col < len(out[row]) {
					cc := c
					if o.Error >= 0 && off >= o.Error && off < errEnd(text, o.Error) {
						cc = cError
					}
					out[row][col] = cc
				}
				col++
			}
			off += len(string(r))
		}
	}
	return out
}

// errEnd is where the word an error points at ends.
func errEnd(text string, at int) int {
	i := at
	for i < len(text) && !strings.ContainsRune(" \t\n,;()", rune(text[i])) {
		i++
	}
	if i == at {
		i++
	}
	return i
}

// gutter is the width of the line numbers and the mark beside them.
func (e *Editor) gutter() int { return len(fmt.Sprint(len(e.lines))) + 3 }

// View draws the editor in w×h cells: line numbers, the mark beside the
// statement under the cursor, and the text, scrolled to keep the cursor in
// view.
func (e *Editor) View(w, h int, o ViewOptions) []string {
	if h <= 0 || w <= 0 {
		return nil
	}
	g := e.gutter()
	tw := max(1, w-g)
	// Scroll so the cursor shows.
	if e.row < e.top {
		e.top = e.row
	}
	if e.row >= e.top+h {
		e.top = e.row - h + 1
	}
	e.top = max(0, min(e.top, len(e.lines)-1))
	cx := runewidth.StringWidth(string(e.lines[e.row][:e.col]))
	if cx < e.left {
		e.left = max(0, cx-tw/3)
	}
	if cx >= e.left+tw {
		e.left = cx - tw + tw/3
	}
	st := styles()
	cls := e.classes(o)
	markFrom, markTo := -1, -1
	if o.Mark.End > o.Mark.Start {
		markFrom, _ = e.LineCol(o.Mark.Start)
		markTo, _ = e.LineCol(o.Mark.End)
	}
	selFrom, selTo, selOK := e.Selection()
	numW := g - 3
	out := make([]string, 0, h)
	for i := e.top; i < e.top+h; i++ {
		if i >= len(e.lines) {
			out = append(out, "")
			continue
		}
		num := style.S.Faint.Render(fmt.Sprintf("%*d", numW, i+1))
		if i == e.row && o.Focused {
			num = style.S.Muted.Render(fmt.Sprintf("%*d", numW, i+1))
		}
		mark := "  "
		if i >= markFrom && i <= markTo {
			mark = " " + style.FG(style.C.Accent).Render("▎")
		}
		sel := [2]int{-1, -1}
		if selOK {
			start := e.lineStart(i)
			if a, b := max(selFrom, start), min(selTo, start+len(e.lines[i])+1); a < b {
				sel = [2]int{a - start, b - start}
			}
		}
		out = append(out, num+mark+" "+e.lineView(i, cls[i], st, tw, o.Focused, sel))
	}
	if len(e.lines) == 1 && len(e.lines[0]) == 0 && o.Placeholder != "" && h > 0 {
		out[0] = layout.Fit(out[0], g+1) + style.S.Muted.Render(o.Placeholder)
	}
	return out
}

// lineView draws line i from column e.left, tw cells wide.
func (e *Editor) lineView(i int, cls []class, st [9]lipgloss.Style, tw int, focused bool, sel [2]int) string {
	l := e.lines[i]
	var b strings.Builder
	x := 0 // display column
	run := []rune{}
	runClass := class(-1)
	flush := func() {
		if len(run) > 0 {
			b.WriteString(st[runClass].Render(string(run)))
			run = run[:0]
		}
	}
	cursorDrawn := false
	for j, r := range l {
		rw := runewidth.RuneWidth(r)
		if x+rw <= e.left {
			x += rw
			continue
		}
		if x-e.left+rw > tw {
			break
		}
		if x < e.left { // a wide rune cut by the left edge
			x += rw
			continue
		}
		if focused && i == e.row && j == e.col {
			flush()
			b.WriteString(cursor().Render(string(r)))
			cursorDrawn = true
		} else {
			c := cText
			if j < len(cls) {
				c = cls[j]
			}
			if j >= sel[0] && j < sel[1] {
				c = cSelect
			}
			if c != runClass {
				flush()
				runClass = c
			}
			run = append(run, r)
		}
		x += rw
	}
	flush()
	if sel[1] > len(l) && x-e.left < tw && !(focused && i == e.row && e.col >= len(l)) {
		b.WriteString(st[cSelect].Render(" ")) // the selected newline
		x++
	}
	if focused && i == e.row && !cursorDrawn && x-e.left < tw {
		b.WriteString(strings.Repeat(" ", max(0, runewidth.StringWidth(string(l[:min(e.col, len(l))]))-x)))
		b.WriteString(cursor().Render(" "))
	}
	return b.String()
}

func cursor() lipgloss.Style {
	if style.Mono() {
		return lipgloss.NewStyle().Reverse(true)
	}
	return lipgloss.NewStyle().Background(style.C.Accent).Foreground(style.C.DarkFg)
}

// ScreenCursor is where the last View drew the cursor: its row in the
// view, and its column counting the gutter.
func (e *Editor) ScreenCursor() (row, col int) {
	cx := runewidth.StringWidth(string(e.lines[e.row][:e.col]))
	return e.row - e.top, e.gutter() + cx - e.left
}

// Highlight colours SQL text as the editor does, line by line, for DDL
// shown outside an editor.
func Highlight(text string, d sqltext.Dialect) []string {
	e := New(text)
	cls := e.classes(ViewOptions{Dialect: d, Error: -1})
	st := styles()
	out := make([]string, len(e.lines))
	for i, l := range e.lines {
		var b strings.Builder
		start := 0
		for j := 1; j <= len(l); j++ {
			if j == len(l) || cls[i][j] != cls[i][start] {
				b.WriteString(st[cls[i][start]].Render(string(l[start:j])))
				start = j
			}
		}
		out[i] = b.String()
	}
	return out
}
