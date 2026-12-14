// Package editor is quarry's SQL editor: a text buffer with a cursor,
// readline keys, undo, and a view that highlights SQL and marks the
// statement under the cursor, the one ctrl+r runs.
package editor

import (
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
)

// Editor is a buffer of lines and a cursor in it.
type Editor struct {
	lines    [][]rune
	row, col int // the cursor; col counts runes
	want     int // the column up and down aim for
	top      int // first line in view
	left     int // first column in view
	undo     []snap
	redo     []snap
	lastKind string // what the last edit was, to merge typing into one undo step
	version  int    // counts changes, for callers caching what they derive from the text
	vi       vi     // vi keys, when on
}

type snap struct {
	text     string
	row, col int
}

// New returns an editor holding text, the cursor at its end.
func New(text string) *Editor {
	e := &Editor{}
	e.SetText(text)
	return e
}

// SetText replaces the text and puts the cursor at its end.
func (e *Editor) SetText(text string) {
	e.lines = nil
	for _, l := range strings.Split(text, "\n") {
		e.lines = append(e.lines, []rune(l))
	}
	e.row = len(e.lines) - 1
	e.col = len(e.lines[e.row])
	e.want = e.col
	e.version++
}

// Text returns the text.
func (e *Editor) Text() string {
	parts := make([]string, len(e.lines))
	for i, l := range e.lines {
		parts[i] = string(l)
	}
	return strings.Join(parts, "\n")
}

// Version changes whenever the text does.
func (e *Editor) Version() int { return e.version }

// Cursor returns the cursor's line and column (in runes), from 0.
func (e *Editor) Cursor() (row, col int) { return e.row, e.col }

// Offset is the cursor's byte offset in Text.
func (e *Editor) Offset() int {
	n := 0
	for i := 0; i < e.row; i++ {
		n += len(string(e.lines[i])) + 1
	}
	return n + len(string(e.lines[e.row][:e.col]))
}

// SetOffset moves the cursor to byte offset off in Text.
func (e *Editor) SetOffset(off int) {
	for i, l := range e.lines {
		n := len(string(l))
		if off <= n {
			e.row, e.col = i, len([]rune(string(l)[:max(0, off)]))
			e.want = e.col
			return
		}
		off -= n + 1
	}
	e.row = len(e.lines) - 1
	e.col = len(e.lines[e.row])
}

// LineCol turns a byte offset in Text into a line and rune column.
func (e *Editor) LineCol(off int) (int, int) {
	for i, l := range e.lines {
		s := string(l)
		if off <= len(s) {
			return i, len([]rune(s[:max(0, off)]))
		}
		off -= len(s) + 1
	}
	return len(e.lines) - 1, len(e.lines[len(e.lines)-1])
}

// Lines is the number of lines.
func (e *Editor) Lines() int { return len(e.lines) }

// Line returns line i.
func (e *Editor) Line(i int) string { return string(e.lines[i]) }

// WordBefore returns the word the cursor ends, letters, digits, _ and $,
// and the column it starts at: what completion completes.
func (e *Editor) WordBefore() (string, int) {
	l := e.lines[e.row]
	i := e.col
	for i > 0 && isWord(l[i-1]) {
		i--
	}
	return string(l[i:e.col]), i
}

// Replace replaces the text from column from to the cursor, on the
// cursor's line, with s: completion accepting a choice.
func (e *Editor) Replace(from int, s string) {
	e.save("replace")
	l := e.lines[e.row]
	from = max(0, min(from, e.col))
	nl := append(append(append([]rune{}, l[:from]...), []rune(s)...), l[e.col:]...)
	e.lines[e.row] = nl
	e.col = from + len([]rune(s))
	e.want = e.col
	e.version++
}

// ReplaceRange puts s in place of Text's bytes [start, end), as one step
// undo takes back, and leaves the cursor at its start: formatting.
func (e *Editor) ReplaceRange(start, end int, s string) {
	text := e.Text()
	start, end = max(0, min(start, len(text))), max(0, min(end, len(text)))
	if start > end || text[start:end] == s {
		return
	}
	e.save("replace")
	text = text[:start] + s + text[end:]
	e.lines = e.lines[:0]
	for _, l := range strings.Split(text, "\n") {
		e.lines = append(e.lines, []rune(l))
	}
	e.SetOffset(start)
	e.version++
}

// Insert types s at the cursor; s may hold newlines (a paste).
func (e *Editor) Insert(s string) {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	s = strings.ReplaceAll(s, "\t", "    ")
	kind := "type"
	switch {
	case len(s) > 1:
		kind = "paste"
	case s == " ":
		kind = "space" // a word typed is one undo step
	}
	e.save(kind)
	parts := strings.Split(s, "\n")
	l := e.lines[e.row]
	head, tail := append([]rune{}, l[:e.col]...), append([]rune{}, l[e.col:]...)
	var keep []rune
	for _, r := range parts[0] {
		if r >= 0x20 && r != 0x7f || r == ' ' {
			keep = append(keep, r)
		}
	}
	head = append(head, keep...)
	if len(parts) == 1 {
		e.lines[e.row] = append(head, tail...)
		e.col = len(head)
	} else {
		var mid [][]rune
		for _, p := range parts[1:] {
			mid = append(mid, clean(p))
		}
		last := mid[len(mid)-1]
		e.col = len(last)
		mid[len(mid)-1] = append(append([]rune{}, last...), tail...)
		rest := append([][]rune{head}, mid...)
		e.lines = append(e.lines[:e.row], append(rest, e.lines[e.row+1:]...)...)
		e.row += len(parts) - 1
	}
	e.want = e.col
	e.version++
}

func clean(s string) []rune {
	var out []rune
	for _, r := range s {
		if r >= 0x20 && r != 0x7f {
			out = append(out, r)
		}
	}
	return out
}

// Newline breaks the line at the cursor, indenting the new line as the
// old one was.
func (e *Editor) Newline() {
	l := e.lines[e.row]
	indent := 0
	for indent < len(l) && indent < e.col && l[indent] == ' ' {
		indent++
	}
	e.Insert("\n" + strings.Repeat(" ", indent))
	e.lastKind = "newline"
}

// save records the state before an edit for undo; edits of the same
// kind in a row, such as typing a word, undo together.
func (e *Editor) save(kind string) {
	if e.vi.session && kind != "vi" {
		// Typing in one vi insert is one undo step, saved as it began.
		e.redo = nil
		e.lastKind = kind
		return
	}
	if kind != e.lastKind || kind != "type" {
		e.undo = append(e.undo, snap{e.Text(), e.row, e.col})
		if len(e.undo) > 500 {
			e.undo = e.undo[1:]
		}
	}
	e.redo = nil
	e.lastKind = kind
}

func (e *Editor) restore(s snap) {
	e.SetText(s.text)
	e.row = min(s.row, len(e.lines)-1)
	e.col = min(s.col, len(e.lines[e.row]))
	e.want = e.col
}

// Undo undoes the last edit.
func (e *Editor) Undo() {
	if len(e.undo) == 0 {
		return
	}
	e.redo = append(e.redo, snap{e.Text(), e.row, e.col})
	s := e.undo[len(e.undo)-1]
	e.undo = e.undo[:len(e.undo)-1]
	e.restore(s)
	e.lastKind = ""
}

// Redo redoes what Undo undid.
func (e *Editor) Redo() {
	if len(e.redo) == 0 {
		return
	}
	e.undo = append(e.undo, snap{e.Text(), e.row, e.col})
	s := e.redo[len(e.redo)-1]
	e.redo = e.redo[:len(e.redo)-1]
	e.restore(s)
	e.lastKind = ""
}

func isWord(r rune) bool { return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// Key handles an editing or moving key, and reports whether it was one.
// page is how many lines a page up or down moves. With vi keys on, every
// key is vi's outside insert mode.
func (e *Editor) Key(msg tea.KeyMsg, page int) bool {
	if e.vi.on {
		if e.vi.mode == Insert {
			return e.insertKey(msg, page)
		}
		return e.viKey(msg, page)
	}
	return e.plainKey(msg, page)
}

// plainKey is a key as readline has it: what typing does without vi, and
// in vi's insert mode.
func (e *Editor) plainKey(msg tea.KeyMsg, page int) bool {
	l := e.lines[e.row]
	move := func(row, col int) {
		e.row = max(0, min(len(e.lines)-1, row))
		e.col = max(0, min(len(e.lines[e.row]), col))
		e.lastKind = ""
	}
	switch msg.String() {
	case "left", "ctrl+b":
		if e.col > 0 {
			move(e.row, e.col-1)
		} else if e.row > 0 {
			move(e.row-1, len(e.lines[e.row-1]))
		}
	case "right", "ctrl+f":
		if e.col < len(l) {
			move(e.row, e.col+1)
		} else if e.row < len(e.lines)-1 {
			move(e.row+1, 0)
		}
	case "up", "ctrl+p":
		move(e.row-1, e.want)
		return true
	case "down", "ctrl+n":
		move(e.row+1, e.want)
		return true
	case "pgup":
		move(e.row-page, e.want)
		return true
	case "pgdown":
		move(e.row+page, e.want)
		return true
	case "home", "ctrl+a":
		ind := 0
		for ind < len(l) && l[ind] == ' ' {
			ind++
		}
		if e.col == ind { // home toggles between the indent and column 0
			ind = 0
		}
		move(e.row, ind)
	case "end", "ctrl+e":
		move(e.row, len(l))
	case "ctrl+home":
		move(0, 0)
	case "ctrl+end":
		move(len(e.lines)-1, len(e.lines[len(e.lines)-1]))
	case "alt+left", "ctrl+left", "alt+b":
		c := e.col
		for c > 0 && !isWord(l[c-1]) {
			c--
		}
		for c > 0 && isWord(l[c-1]) {
			c--
		}
		if c == e.col && e.row > 0 {
			move(e.row-1, len(e.lines[e.row-1]))
		} else {
			move(e.row, c)
		}
	case "alt+right", "ctrl+right", "alt+f":
		c := e.col
		for c < len(l) && !isWord(l[c]) {
			c++
		}
		for c < len(l) && isWord(l[c]) {
			c++
		}
		if c == e.col && e.row < len(e.lines)-1 {
			move(e.row+1, 0)
		} else {
			move(e.row, c)
		}
	case "enter":
		e.Newline()
	case "tab":
		e.Insert(strings.Repeat(" ", 4-e.col%4))
	case "backspace", "ctrl+h":
		e.save("delete")
		if e.col > 0 {
			// Delete back to the tab stop through spaces, one rune
			// otherwise.
			n := 1
			if allSpace(l[:e.col]) && e.col%4 == 0 && e.col >= 4 {
				n = 4
			}
			e.lines[e.row] = append(l[:e.col-n:e.col-n], l[e.col:]...)
			e.col -= n
		} else if e.row > 0 {
			prev := e.lines[e.row-1]
			e.col = len(prev)
			e.lines[e.row-1] = append(prev, l...)
			e.lines = append(e.lines[:e.row], e.lines[e.row+1:]...)
			e.row--
		}
		e.version++
	case "delete", "ctrl+d":
		e.save("delete")
		if e.col < len(l) {
			e.lines[e.row] = append(l[:e.col:e.col], l[e.col+1:]...)
		} else if e.row < len(e.lines)-1 {
			e.lines[e.row] = append(l, e.lines[e.row+1]...)
			e.lines = append(e.lines[:e.row+1], e.lines[e.row+2:]...)
		}
		e.version++
	case "alt+backspace", "ctrl+backspace":
		_, from := e.WordBefore()
		if from == e.col {
			for from > 0 && !isWord(l[from-1]) {
				from--
			}
			for from > 0 && isWord(l[from-1]) {
				from--
			}
		}
		e.save("cut")
		e.lines[e.row] = append(l[:from:from], l[e.col:]...)
		e.col = from
		e.version++
	case "ctrl+k":
		e.save("cut")
		if e.col == len(l) && e.row < len(e.lines)-1 {
			e.lines[e.row] = append(l, e.lines[e.row+1]...)
			e.lines = append(e.lines[:e.row+1], e.lines[e.row+2:]...)
		} else {
			e.lines[e.row] = l[:e.col:e.col]
		}
		e.version++
	case "ctrl+u":
		e.save("cut")
		e.lines[e.row] = append([]rune{}, l[e.col:]...)
		e.col = 0
		e.version++
	case "ctrl+z":
		e.Undo()
	case "ctrl+y":
		e.Redo()
	case " ":
		e.Insert(" ")
	default:
		if msg.Type == tea.KeyRunes {
			e.Insert(string(msg.Runes))
			return true
		}
		return false
	}
	e.want = e.col
	return true
}

func allSpace(rs []rune) bool {
	for _, r := range rs {
		if r != ' ' {
			return false
		}
	}
	return true
}
