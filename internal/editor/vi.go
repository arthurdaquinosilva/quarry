package editor

import (
	"strconv"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
)

// Mode is where vi keys stand: typing (Insert), commanding (Normal), or
// selecting (Visual, VisualLine).
type Mode int

const (
	Insert Mode = iota
	Normal
	Visual
	VisualLine
)

func (m Mode) String() string {
	switch m {
	case Normal:
		return "NORMAL"
	case Visual:
		return "VISUAL"
	case VisualLine:
		return "V-LINE"
	}
	return "INSERT"
}

// vi is the state of vi keys. Every edit goes through the editor's text,
// so undo, the statement marker and completion see it as any other edit.
type vi struct {
	on    bool
	mode  Mode
	count int    // a count typed before a command; 0 for none
	op    string // the operator waiting for a motion: d c y > < gu gU g~
	opN   int    // the count typed before the operator
	pend  string // a key waiting for the next: g, f F t T, r, i a (a text object), z
	reg   []rune // the unnamed register
	line  bool   // the register holds whole lines
	find  struct {
		kind string // f F t T
		ch   rune
	}
	searching bool // typing a / or ? search
	back      bool // the search runs backwards
	query     []rune
	last      string // the last search
	lastBack  bool
	anchor    int    // where a visual selection started, as an offset
	msg       string // what the last command said: "not found"
	// Repeating with .: the keys of the command being typed, and those of
	// the last change.
	keys      []tea.KeyMsg
	changed   bool
	inserting bool // insert mode entered by a change, still recorded
	dot       []tea.KeyMsg
	replaying bool
	session   bool // an insert under way: its typing is one undo step
}

// SetVi turns vi keys on (starting in normal mode) or off.
func (e *Editor) SetVi(on bool) {
	e.vi = vi{on: on, reg: e.vi.reg, line: e.vi.line}
	if on {
		e.vi.mode = Normal
		e.clampNormal()
	}
}

// Vi reports whether vi keys are on.
func (e *Editor) Vi() bool { return e.vi.on }

// Mode is the vi mode; Insert when vi keys are off.
func (e *Editor) Mode() Mode {
	if !e.vi.on {
		return Insert
	}
	return e.vi.mode
}

// ViStatus is what to show of vi's state: the mode and what is being
// typed ("NORMAL d2", "/orders"), and what the last command said.
func (e *Editor) ViStatus() string {
	v := &e.vi
	if !v.on {
		return ""
	}
	if v.searching {
		p := "/"
		if v.back {
			p = "?"
		}
		return p + string(v.query)
	}
	s := v.mode.String()
	pend := ""
	if v.opN > 0 {
		pend += strconv.Itoa(v.opN)
	}
	pend += v.op
	if v.count > 0 {
		pend += strconv.Itoa(v.count)
	}
	pend += v.pend
	if pend != "" {
		s += " " + pend
	}
	if v.msg != "" {
		s += " · " + v.msg
	}
	return s
}

// WantsEsc reports whether esc means something to vi here: leaving
// insert or visual mode, or dropping a half-typed command. Otherwise esc
// is the caller's (quarry leaves the editor).
func (e *Editor) WantsEsc() bool {
	v := &e.vi
	return v.on && (v.mode != Normal || v.searching || v.op != "" || v.pend != "" || v.count > 0)
}

// Idle reports whether vi is in normal mode with nothing half typed: a
// key it has no use for is the caller's.
func (e *Editor) Idle() bool { return e.vi.on && !e.WantsEsc() }

// AfterG reports whether a lone g was typed in normal mode, and waits for
// the next key: gt and gT are the caller's.
func (e *Editor) AfterG() bool {
	v := &e.vi
	return v.on && v.mode == Normal && !v.searching && v.op == "" && v.count == 0 && v.pend == "g"
}

// ToNormal takes vi back to normal mode, dropping what is half typed.
func (e *Editor) ToNormal() {
	for i := 0; i < 3 && e.WantsEsc(); i++ {
		e.Key(tea.KeyMsg{Type: tea.KeyEsc}, 1)
	}
}

// Typing reports whether keys type text: vi keys off, or in insert mode.
func (e *Editor) Typing() bool { return !e.vi.on || e.vi.mode == Insert }

// Selection is the visual selection as rune offsets [from, to); ok is
// false outside visual mode.
func (e *Editor) Selection() (from, to int, ok bool) {
	v := &e.vi
	if !v.on || (v.mode != Visual && v.mode != VisualLine) {
		return 0, 0, false
	}
	a, b := v.anchor, e.cur()
	if a > b {
		a, b = b, a
	}
	if v.mode == VisualLine {
		return e.lineStart(e.at(a).row), e.lineEnd(e.at(b).row), true
	}
	return a, min(b+1, e.size()), true
}

// ── positions ─────────────────────────────────────────────────────────

type pos struct{ row, col int }

func (e *Editor) flat() []rune { return []rune(e.Text()) }

func (e *Editor) size() int {
	n := len(e.lines) - 1
	for _, l := range e.lines {
		n += len(l)
	}
	return n
}

// off is p as a rune offset into the text.
func (e *Editor) off(p pos) int {
	o := 0
	for i := 0; i < p.row && i < len(e.lines); i++ {
		o += len(e.lines[i]) + 1
	}
	return o + p.col
}

func (e *Editor) cur() int { return e.off(pos{e.row, e.col}) }

// at is the position of rune offset o.
func (e *Editor) at(o int) pos {
	o = max(0, o)
	for i, l := range e.lines {
		if o <= len(l) {
			return pos{i, o}
		}
		o -= len(l) + 1
	}
	last := len(e.lines) - 1
	return pos{last, len(e.lines[last])}
}

func (e *Editor) lineStart(row int) int { return e.off(pos{row, 0}) }

// lineEnd is the offset past row's newline, or the text's end.
func (e *Editor) lineEnd(row int) int {
	if row >= len(e.lines)-1 {
		return e.size()
	}
	return e.lineStart(row + 1)
}

func (e *Editor) goTo(o int) {
	p := e.at(o)
	e.row, e.col = p.row, p.col
}

// clampNormal keeps the cursor on a character, as normal mode does.
func (e *Editor) clampNormal() {
	e.row = max(0, min(e.row, len(e.lines)-1))
	e.col = max(0, min(e.col, len(e.lines[e.row])-1))
}

func firstNonBlank(l []rune) int {
	i := 0
	for i < len(l) && (l[i] == ' ' || l[i] == '\t') {
		i++
	}
	if i == len(l) && i > 0 {
		return i - 1
	}
	return i
}

// ── editing ───────────────────────────────────────────────────────────

// splice replaces the runes [a, b) with s, as one undo step, and returns
// what it removed.
func (e *Editor) splice(a, b int, s string) []rune {
	e.save("vi")
	t := e.flat()
	a, b = max(0, min(a, len(t))), max(0, min(b, len(t)))
	gone := append([]rune{}, t[a:b]...)
	nt := string(t[:a]) + s + string(t[b:])
	e.lines = nil
	for _, l := range strings.Split(nt, "\n") {
		e.lines = append(e.lines, []rune(l))
	}
	e.version++
	e.goTo(a)
	e.vi.changed = true
	return gone
}

func (e *Editor) yank(r []rune, line bool) {
	e.vi.reg, e.vi.line = append([]rune{}, r...), line
}

// startInsert enters insert mode; its typing undoes as one step.
func (e *Editor) startInsert(saved bool) {
	if !saved {
		e.save("vi")
	}
	e.vi.mode = Insert
	e.vi.session = true
	e.lastKind = "type"
	if e.vi.changed || len(e.vi.keys) > 0 {
		e.vi.inserting = true
		e.vi.changed = true
	}
}

// ── classes of characters ────────────────────────────────────────────

func charClass(r rune, big bool) int {
	switch {
	case r == ' ' || r == '\t' || r == '\n':
		return 0
	case big || isWord(r):
		return 1
	}
	return 2
}

func nextWord(t []rune, o int, big bool) int {
	if o >= len(t) {
		return len(t)
	}
	c := charClass(t[o], big)
	if c != 0 {
		for o < len(t) && charClass(t[o], big) == c {
			o++
		}
	}
	for o < len(t) && charClass(t[o], big) == 0 {
		if t[o] == '\n' && o+1 < len(t) && t[o+1] == '\n' {
			return o + 1 // an empty line is a word
		}
		o++
	}
	return o
}

func prevWord(t []rune, o int, big bool) int {
	if o <= 0 {
		return 0
	}
	o--
	for o > 0 && charClass(t[o], big) == 0 {
		o--
	}
	c := charClass(t[o], big)
	for o > 0 && charClass(t[o-1], big) == c && c != 0 {
		o--
	}
	return o
}

func wordEnd(t []rune, o int, big bool) int {
	if o >= len(t)-1 {
		return max(0, len(t)-1)
	}
	o++
	for o < len(t)-1 && charClass(t[o], big) == 0 {
		o++
	}
	c := charClass(t[o], big)
	for o+1 < len(t) && charClass(t[o+1], big) == c && c != 0 {
		o++
	}
	return o
}

// ── motions ──────────────────────────────────────────────────────────

type kind int

const (
	exclusive kind = iota
	inclusive
	linewise
)

// motion is where key moves the cursor n times, and how an operator
// takes the text up to it. ok is false when key is not a motion.
func (e *Editor) motion(key string, n int, page int) (to int, k kind, ok bool) {
	t := e.flat()
	o := e.cur()
	l := e.lines[e.row]
	cnt := max(1, n)
	switch key {
	case "h", "left", "backspace", "ctrl+h":
		return e.off(pos{e.row, max(0, e.col-cnt)}), exclusive, true
	case "l", "right", " ":
		return e.off(pos{e.row, min(len(l), e.col+cnt)}), exclusive, true
	case "j", "down", "ctrl+n", "ctrl+j":
		r := min(len(e.lines)-1, e.row+cnt)
		return e.off(pos{r, min(e.want, len(e.lines[r]))}), linewise, true
	case "k", "up", "ctrl+p":
		r := max(0, e.row-cnt)
		return e.off(pos{r, min(e.want, len(e.lines[r]))}), linewise, true
	case "+", "enter":
		r := min(len(e.lines)-1, e.row+cnt)
		return e.off(pos{r, firstNonBlank(e.lines[r])}), linewise, true
	case "-":
		r := max(0, e.row-cnt)
		return e.off(pos{r, firstNonBlank(e.lines[r])}), linewise, true
	case "0", "home":
		return e.lineStart(e.row), exclusive, true
	case "^":
		return e.off(pos{e.row, firstNonBlank(l)}), exclusive, true
	case "$", "end":
		r := min(len(e.lines)-1, e.row+cnt-1)
		return e.off(pos{r, max(0, len(e.lines[r])-1)}), inclusive, true
	case "w", "W":
		big := key == "W"
		to = o
		for i := 0; i < cnt; i++ {
			to = nextWord(t, to, big)
		}
		return to, exclusive, true
	case "b", "B":
		to = o
		for i := 0; i < cnt; i++ {
			to = prevWord(t, to, key == "B")
		}
		return to, exclusive, true
	case "e", "E":
		to = o
		for i := 0; i < cnt; i++ {
			to = wordEnd(t, to, key == "E")
		}
		return to, inclusive, true
	case "G":
		r := len(e.lines) - 1
		if n > 0 {
			r = min(n-1, r)
		}
		return e.off(pos{r, firstNonBlank(e.lines[r])}), linewise, true
	case "gg":
		r := 0
		if n > 0 {
			r = min(n-1, len(e.lines)-1)
		}
		return e.off(pos{r, firstNonBlank(e.lines[r])}), linewise, true
	case "}":
		r := e.row
		for i := 0; i < cnt; i++ {
			r++
			for r < len(e.lines) && len(strings.TrimSpace(string(e.lines[r]))) != 0 {
				r++
			}
		}
		if r >= len(e.lines) {
			return e.size(), exclusive, true
		}
		return e.lineStart(r), exclusive, true
	case "{":
		r := e.row
		for i := 0; i < cnt; i++ {
			r--
			for r > 0 && len(strings.TrimSpace(string(e.lines[r]))) != 0 {
				r--
			}
		}
		return e.lineStart(max(0, r)), exclusive, true
	case "%":
		if m, ok := matchBracket(t, o); ok {
			return m, inclusive, true
		}
		return o, exclusive, false
	case "n", "N":
		back := e.vi.lastBack
		if key == "N" {
			back = !back
		}
		to = o
		for i := 0; i < cnt; i++ {
			at, found := search(t, e.vi.last, to, back)
			if !found {
				e.vi.msg = "not found: " + e.vi.last
				return o, exclusive, false
			}
			to = at
		}
		return to, exclusive, true
	case "ctrl+d":
		r := min(len(e.lines)-1, e.row+max(1, page/2))
		return e.off(pos{r, firstNonBlank(e.lines[r])}), linewise, true
	case "ctrl+u":
		r := max(0, e.row-max(1, page/2))
		return e.off(pos{r, firstNonBlank(e.lines[r])}), linewise, true
	case "pgdown", "ctrl+f":
		r := min(len(e.lines)-1, e.row+page)
		return e.off(pos{r, firstNonBlank(e.lines[r])}), linewise, true
	case "pgup", "ctrl+b":
		r := max(0, e.row-page)
		return e.off(pos{r, firstNonBlank(e.lines[r])}), linewise, true
	}
	return o, exclusive, false
}

// findIn moves to the n-th ch on the line: f and t forwards, F and T
// backwards; t and T stop before it.
func (e *Editor) findIn(kind string, ch rune, n int) (int, bool) {
	l := e.lines[e.row]
	c := e.col
	for i := 0; i < max(1, n); i++ {
		switch kind {
		case "f", "t":
			start := c + 1
			if kind == "t" && i == 0 {
				start = c + 2 // t lands before ch: from beside it, look past
			}
			j := -1
			for k := start; k < len(l); k++ {
				if l[k] == ch {
					j = k
					break
				}
			}
			if j < 0 {
				return 0, false
			}
			c = j
		default:
			start := c - 1
			if kind == "T" && i == 0 {
				start = c - 2
			}
			j := -1
			for k := start; k >= 0; k-- {
				if l[k] == ch {
					j = k
					break
				}
			}
			if j < 0 {
				return 0, false
			}
			c = j
		}
	}
	switch kind {
	case "t":
		c--
	case "T":
		c++
	}
	return e.off(pos{e.row, c}), true
}

func matchBracket(t []rune, o int) (int, bool) {
	pairs := map[rune]rune{'(': ')', '[': ']', '{': '}', ')': '(', ']': '[', '}': '{'}
	// From the cursor, the first bracket on the line.
	for o < len(t) && t[o] != '\n' {
		if _, ok := pairs[t[o]]; ok {
			break
		}
		o++
	}
	if o >= len(t) || t[o] == '\n' {
		return 0, false
	}
	open := t[o]
	close := pairs[open]
	step := 1
	if open == ')' || open == ']' || open == '}' {
		step = -1
	}
	depth := 0
	for i := o; i >= 0 && i < len(t); i += step {
		switch t[i] {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

// search finds q from o: forwards past o, or backwards before it,
// wrapping round. Lower case q matches either case.
func search(t []rune, q string, o int, back bool) (int, bool) {
	if q == "" {
		return 0, false
	}
	pat := []rune(q)
	fold := strings.ToLower(q) == q
	match := func(i int) bool {
		if i+len(pat) > len(t) {
			return false
		}
		for j, r := range pat {
			c := t[i+j]
			if fold {
				c = unicode.ToLower(c)
			}
			if c != r {
				return false
			}
		}
		return true
	}
	n := len(t)
	if n == 0 {
		return 0, false
	}
	for k := 1; k <= n; k++ {
		i := o + k
		if back {
			i = o - k
		}
		i = ((i % n) + n) % n
		if match(i) {
			return i, true
		}
	}
	return 0, false
}

// textObject is the range of iw, a", i( and the like around the cursor.
func (e *Editor) textObject(which string, obj rune) (int, int, bool) {
	t := e.flat()
	o := e.cur()
	inner := which == "i"
	switch obj {
	case 'w', 'W':
		big := obj == 'W'
		if o >= len(t) {
			return 0, 0, false
		}
		c := charClass(t[o], big)
		a, b := o, o
		for a > 0 && charClass(t[a-1], big) == c && t[a-1] != '\n' {
			a--
		}
		for b < len(t) && charClass(t[b], big) == c && t[b] != '\n' {
			b++
		}
		if !inner {
			if b < len(t) && (t[b] == ' ' || t[b] == '\t') {
				for b < len(t) && (t[b] == ' ' || t[b] == '\t') {
					b++
				}
			} else {
				for a > 0 && (t[a-1] == ' ' || t[a-1] == '\t') {
					a--
				}
			}
		}
		return a, b, true
	case '"', '\'', '`':
		l := e.lines[e.row]
		var qs []int
		for i, r := range l {
			if r == obj {
				qs = append(qs, i)
			}
		}
		for i := 0; i+1 < len(qs); i += 2 {
			if e.col <= qs[i+1] {
				a, b := qs[i], qs[i+1]
				base := e.lineStart(e.row)
				if inner {
					return base + a + 1, base + b, true
				}
				return base + a, base + b + 1, true
			}
		}
		return 0, 0, false
	case '(', ')', 'b', '[', ']', '{', '}', 'B':
		open, close := '(', ')'
		switch obj {
		case '[', ']':
			open, close = '[', ']'
		case '{', '}', 'B':
			open, close = '{', '}'
		}
		depth := 0
		a := -1
		for i := min(o, len(t)-1); i >= 0; i-- {
			if t[i] == close && i != o {
				depth++
			} else if t[i] == open {
				if depth == 0 {
					a = i
					break
				}
				depth--
			}
		}
		if a < 0 {
			return 0, 0, false
		}
		b, ok := matchBracket(t, a)
		if !ok {
			return 0, 0, false
		}
		if inner {
			return a + 1, b, true
		}
		return a, b + 1, true
	case 'p':
		r1, r2 := e.row, e.row
		blank := func(r int) bool { return len(strings.TrimSpace(string(e.lines[r]))) == 0 }
		for r1 > 0 && !blank(r1-1) {
			r1--
		}
		for r2 < len(e.lines)-1 && !blank(r2+1) {
			r2++
		}
		if !inner {
			for r2 < len(e.lines)-1 && blank(r2+1) {
				r2++
			}
		}
		return e.lineStart(r1), e.lineEnd(r2), true
	}
	return 0, 0, false
}

// ── operators ────────────────────────────────────────────────────────

// apply runs op over [a, b); line says whole lines.
func (e *Editor) apply(op string, a, b int, line bool) {
	t := e.flat()
	if a > b {
		a, b = b, a
	}
	if line {
		// [a, b) runs from a line's start to past another's newline.
		r1, r2 := e.at(a).row, e.at(max(a, b-1)).row
		a, b = e.lineStart(r1), e.lineEnd(r2)
		switch op {
		case ">", "<":
			e.save("vi")
			for r := r1; r <= r2; r++ {
				l := e.lines[r]
				if op == ">" {
					if len(l) > 0 {
						e.lines[r] = append([]rune("    "), l...)
					}
				} else {
					n := 0
					for n < 4 && n < len(l) && l[n] == ' ' {
						n++
					}
					e.lines[r] = l[n:]
				}
			}
			e.version++
			e.vi.changed = true
			e.row, e.col = r1, firstNonBlank(e.lines[r1])
			return
		}
		text := string(t[a:b])
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		e.yank([]rune(text), true)
		switch op {
		case "y":
			if e.row != r1 {
				e.row, e.col = r1, firstNonBlank(e.lines[r1])
			}
			return
		case "d":
			if b == len(t) && a > 0 {
				a-- // the last lines: take the newline before them
			}
			e.splice(a, b, "")
			r := min(r1, len(e.lines)-1)
			e.row, e.col = r, firstNonBlank(e.lines[r])
			return
		case "c":
			indent := e.lines[r1][:0:0]
			for _, ch := range e.lines[r1] {
				if ch != ' ' {
					break
				}
				indent = append(indent, ch)
			}
			end := b
			if end > a && t[end-1] == '\n' {
				end--
			}
			e.splice(a, end, string(indent))
			e.row, e.col = r1, len(indent)
			e.startInsert(true)
			return
		}
		e.caseOp(op, a, b)
		e.row, e.col = r1, firstNonBlank(e.lines[r1])
		return
	}
	switch op {
	case "y":
		e.yank(t[a:b], false)
		e.goTo(a)
	case "d":
		e.yank(t[a:b], false)
		e.splice(a, b, "")
	case "c":
		e.yank(t[a:b], false)
		e.splice(a, b, "")
		e.startInsert(true)
	case ">", "<":
		e.apply(op, a, b, true)
	default:
		e.caseOp(op, a, b)
		e.goTo(a)
	}
}

func (e *Editor) caseOp(op string, a, b int) {
	t := e.flat()
	seg := t[a:b]
	out := make([]rune, len(seg))
	for i, r := range seg {
		switch op {
		case "gu":
			r = unicode.ToLower(r)
		case "gU":
			r = unicode.ToUpper(r)
		default:
			if unicode.IsUpper(r) {
				r = unicode.ToLower(r)
			} else {
				r = unicode.ToUpper(r)
			}
		}
		out[i] = r
	}
	if string(out) != string(seg) {
		e.splice(a, b, string(out))
	}
}

func (e *Editor) put(after bool, n int) {
	if len(e.vi.reg) == 0 {
		return
	}
	text := strings.Repeat(string(e.vi.reg), max(1, n))
	if e.vi.line {
		r := e.row
		at := e.lineStart(r)
		if after {
			at = e.lineEnd(r)
			if r == len(e.lines)-1 {
				// The last line has no newline to put after: add one.
				text = "\n" + strings.TrimSuffix(text, "\n")
			}
		}
		e.splice(at, at, text)
		nr := r
		if after {
			nr = r + 1
		}
		e.row, e.col = nr, firstNonBlank(e.lines[min(nr, len(e.lines)-1)])
		return
	}
	at := e.cur()
	if after && len(e.lines[e.row]) > 0 {
		at++
	}
	e.splice(at, at, text)
	e.goTo(at + len([]rune(text)) - 1)
}

// ── keys ─────────────────────────────────────────────────────────────

func (e *Editor) viKey(msg tea.KeyMsg, page int) bool {
	v := &e.vi
	k := msg.String()
	if !v.replaying && !v.searching {
		v.keys = append(v.keys, msg)
	}
	v.msg = ""
	if v.searching {
		e.searchKey(msg)
		return true
	}
	if k == "esc" || k == "ctrl+c" {
		if v.mode == Visual || v.mode == VisualLine {
			v.mode = Normal
		}
		e.reset()
		return true
	}
	n := v.count
	if v.opN > 0 {
		n = max(1, v.opN) * max(1, v.count)
	}
	// A key the last one waits for.
	if v.pend != "" {
		p := v.pend
		v.pend = ""
		var ch rune
		if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 {
			ch = msg.Runes[0]
		} else if k == " " {
			ch = ' '
		} else {
			e.reset()
			return true
		}
		switch p {
		case "g":
			switch k {
			case "g":
				if v.op != "" {
					e.operatorMotion("gg", n, page)
					return true
				}
				e.move("gg", page)
			case "u", "U", "~":
				op := "g" + k
				if v.mode == Visual || v.mode == VisualLine {
					e.visualOp(op)
				} else if v.op == op {
					e.lineOp(op)
				} else {
					v.opN, v.op = v.count, op
					v.count = 0
				}
				return true
			case "J":
				e.join(false)
			default:
				e.reset()
			}
		case "f", "F", "t", "T":
			v.find.kind, v.find.ch = p, ch
			e.findMove(p, ch)
		case "r":
			e.replaceChars(ch)
		case "i", "a":
			a, b, ok := e.textObject(p, ch)
			if !ok {
				e.reset()
				return true
			}
			if v.mode == Visual || v.mode == VisualLine {
				v.anchor = a
				e.goTo(max(a, b-1))
				return true
			}
			e.operate(a, b, false)
		case "z":
			e.reset()
		}
		e.done()
		return true
	}
	// Counts.
	if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 && unicode.IsDigit(msg.Runes[0]) && (msg.Runes[0] != '0' || v.count > 0) {
		v.count = v.count*10 + int(msg.Runes[0]-'0')
		if v.count > 99999 {
			v.count = 99999
		}
		return true
	}
	visual := v.mode == Visual || v.mode == VisualLine
	// Waiting for a motion or a text object.
	if v.op != "" {
		switch {
		case k == v.op || (len(v.op) == 2 && k == v.op[1:]):
			e.lineOp(v.op)
			return true
		case k == "i" || k == "a":
			v.pend = k
			return true
		case k == "f" || k == "F" || k == "t" || k == "T":
			v.pend = k
			return true
		case k == "g":
			v.pend = "g"
			return true
		}
	}
	switch k {
	case "f", "F", "t", "T", "r", "g", "z":
		v.pend = k
		return true
	case "i", "a":
		if visual {
			v.pend = k
			return true
		}
	}
	if v.op != "" {
		e.operatorMotion(k, n, page)
		return true
	}
	if visual {
		if e.visualKey(k, n, page) {
			return true
		}
	}
	switch k {
	case ";", ",":
		if v.find.kind != "" {
			kind := v.find.kind
			if k == "," {
				kind = map[string]string{"f": "F", "F": "f", "t": "T", "T": "t"}[kind]
			}
			v.count = n
			e.findMove(kind, v.find.ch)
		}
	case "d", "c", "y", ">", "<":
		if visual {
			e.visualOp(k)
			return true
		}
		v.op, v.opN, v.count = k, v.count, 0
		return true
	case "x", "delete":
		if len(e.lines[e.row]) > 0 {
			e.apply("d", e.cur(), min(e.lineStart(e.row)+len(e.lines[e.row]), e.cur()+max(1, n)), false)
		}
	case "X":
		if e.col > 0 {
			e.apply("d", e.cur()-min(e.col, max(1, n)), e.cur(), false)
		}
	case "s":
		e.apply("c", e.cur(), min(e.lineStart(e.row)+len(e.lines[e.row]), e.cur()+max(1, n)), false)
	case "S":
		e.lineOpN("c", n)
	case "D":
		end, _, _ := e.motion("$", n, page)
		e.apply("d", e.cur(), min(end+1, e.lineStart(e.at(end).row)+len(e.lines[e.at(end).row])), false)
	case "C":
		end, _, _ := e.motion("$", n, page)
		e.apply("c", e.cur(), min(end+1, e.lineStart(e.at(end).row)+len(e.lines[e.at(end).row])), false)
	case "Y":
		e.lineOpN("y", n)
	case "p", "P":
		e.put(k == "p", n)
	case "J":
		for i := 0; i < max(1, n-1); i++ {
			e.join(true)
		}
	case "~":
		l := e.lines[e.row]
		if len(l) > 0 {
			end := min(len(l), e.col+max(1, n))
			e.caseOp("~", e.cur(), e.lineStart(e.row)+end)
			e.col = min(end, len(l)-1)
		}
	case "u", "ctrl+z":
		e.Undo()
		v.changed = false
	case "ctrl+y", "U":
		e.Redo()
		v.changed = false
	case "i":
		e.startInsert(false)
		v.changed = true
	case "a":
		if len(e.lines[e.row]) > 0 {
			e.col++
		}
		e.startInsert(false)
		v.changed = true
	case "I":
		e.col = firstNonBlank(e.lines[e.row])
		if strings.TrimSpace(string(e.lines[e.row])) == "" {
			e.col = len(e.lines[e.row])
		}
		e.startInsert(false)
		v.changed = true
	case "A":
		e.col = len(e.lines[e.row])
		e.startInsert(false)
		v.changed = true
	case "o", "O":
		indent := []rune{}
		for _, ch := range e.lines[e.row] {
			if ch != ' ' {
				break
			}
			indent = append(indent, ch)
		}
		if k == "o" {
			at := e.lineStart(e.row) + len(e.lines[e.row])
			e.splice(at, at, "\n"+string(indent))
			e.goTo(at + 1 + len(indent))
		} else {
			at := e.lineStart(e.row)
			e.splice(at, at, string(indent)+"\n")
			e.goTo(at + len(indent))
		}
		e.startInsert(true)
	case "v", "V":
		v.mode = Visual
		if k == "V" {
			v.mode = VisualLine
		}
		v.anchor = e.cur()
	case "/", "?":
		v.searching, v.back, v.query = true, k == "?", nil
		v.keys = nil // a search is not part of a change to repeat
		return true
	case "*", "#":
		a, b, ok := e.textObject("i", 'w')
		if ok && b > a {
			v.last, v.lastBack = strings.ToLower(string(e.flat()[a:b])), k == "#"
			e.goTo(a)
			e.move("n", page)
		}
	case ".":
		e.repeat(page)
		return true
	default:
		if !e.move(k, page) {
			e.reset()
			return true
		}
	}
	e.done()
	return true
}

// reset drops what was half typed.
func (e *Editor) reset() {
	v := &e.vi
	v.count, v.op, v.opN, v.pend = 0, "", 0, ""
	if v.mode == Normal {
		e.clampNormal()
	}
	v.keys, v.changed = nil, false
}

// done ends a command: the cursor settles, and a change is kept for dot.
func (e *Editor) done() {
	v := &e.vi
	v.count, v.op, v.opN, v.pend = 0, "", 0, ""
	if v.mode == Insert {
		return // recorded until esc
	}
	if v.mode == Normal {
		e.clampNormal()
	}
	if v.changed && !v.replaying && v.mode == Normal {
		v.dot = v.keys
	}
	v.keys, v.changed = nil, false
}

// move runs a motion without an operator.
func (e *Editor) move(k string, page int) bool {
	to, kd, ok := e.motion(k, e.vi.count, page)
	if !ok {
		return false
	}
	want := e.want
	e.goTo(to)
	switch {
	case kd == linewise && k != "G" && k != "gg" && k != "+" && k != "-" && k != "enter" && k != "ctrl+d" && k != "ctrl+u" && k != "pgdown" && k != "pgup" && k != "ctrl+f" && k != "ctrl+b":
		e.want = want
	case k == "$" || k == "end":
		e.want = 1 << 30
	default:
		e.want = e.col
	}
	return true
}

func (e *Editor) findMove(kind string, ch rune) {
	to, ok := e.findIn(kind, ch, e.vi.count)
	if !ok {
		return
	}
	if e.vi.op != "" {
		incl := kind == "f" || kind == "t"
		a, b := e.cur(), to
		if incl {
			b++
		}
		e.operate(a, b, false)
		return
	}
	e.goTo(to)
	e.want = e.col
}

// operatorMotion runs the waiting operator over a motion.
func (e *Editor) operatorMotion(k string, n, page int) {
	v := &e.vi
	if k == "/" || k == "?" {
		e.reset()
		return
	}
	if t := e.flat(); v.op == "c" && (k == "w" || k == "W") && e.cur() < len(t) && charClass(t[e.cur()], false) != 0 {
		// cw changes to the end of the word under the cursor, as vim's,
		// and of the n-1 after it.
		big := k == "W"
		end := e.cur()
		c := charClass(t[end], big)
		for end+1 < len(t) && charClass(t[end+1], big) == c {
			end++
		}
		for i := 1; i < max(1, n); i++ {
			end = wordEnd(t, end, big)
		}
		e.operate(e.cur(), end+1, false)
		return
	}
	to, kd, ok := e.motion(k, n, page)
	if !ok {
		e.reset()
		return
	}
	a, b := e.cur(), to
	if kd == linewise {
		r1, r2 := e.at(a).row, e.at(b).row
		if r1 > r2 {
			r1, r2 = r2, r1
		}
		e.operate(e.lineStart(r1), e.lineEnd(r2), true)
		return
	}
	if (k == "w" || k == "W") && e.at(b).row > e.at(a).row {
		// dw on a line's last word stops at its end.
		t := e.flat()
		b = min(b, e.lineStart(e.at(a).row)+len(e.lines[e.at(a).row]))
		for b > a && (t[b-1] == ' ' || t[b-1] == '\t') && v.op != "y" {
			b--
		}
	}
	if a > b {
		a, b = b, a
		if kd == inclusive {
			b++
		}
	} else if kd == inclusive {
		b++
	}
	e.operate(a, b, kd == linewise)
}

func (e *Editor) operate(a, b int, line bool) {
	op := e.vi.op
	e.vi.op = ""
	e.apply(op, a, b, line)
	e.done()
}

// lineOp is dd, cc, yy, >>, gUU and the like: the operator over count
// lines.
func (e *Editor) lineOp(op string) {
	v := &e.vi
	n := max(1, v.opN) * max(1, v.count)
	v.op = ""
	e.lineOpN(op, n)
	e.done()
}

func (e *Editor) lineOpN(op string, n int) {
	r2 := min(len(e.lines)-1, e.row+max(1, n)-1)
	e.apply(op, e.lineStart(e.row), e.lineEnd(r2), true)
}

func (e *Editor) visualKey(k string, n, page int) bool {
	v := &e.vi
	switch k {
	case "o":
		o := e.cur()
		e.goTo(v.anchor)
		v.anchor = o
	case "v":
		if v.mode == Visual {
			v.mode = Normal
		} else {
			v.mode = Visual
		}
	case "V":
		if v.mode == VisualLine {
			v.mode = Normal
		} else {
			v.mode = VisualLine
		}
	case "x", "delete":
		e.visualOp("d")
	case "s":
		e.visualOp("c")
	case "~", "u", "U":
		e.visualOp(map[string]string{"~": "g~", "u": "gu", "U": "gU"}[k])
	case "p", "P":
		a, b, _ := e.Selection()
		reg, line := e.vi.reg, e.vi.line
		gone := e.splice(a, b, strings.TrimSuffix(string(reg), map[bool]string{true: "\n", false: ""}[line && v.mode != VisualLine]))
		e.yank(gone, v.mode == VisualLine)
		v.mode = Normal
	case "J":
		a, b, _ := e.Selection()
		r1, r2 := e.at(a).row, e.at(max(a, b-1)).row
		v.mode = Normal
		e.row = r1
		for i := 0; i < max(1, r2-r1); i++ {
			e.join(true)
		}
	default:
		return false
	}
	e.done()
	return true
}

func (e *Editor) visualOp(op string) {
	v := &e.vi
	a, b, _ := e.Selection()
	line := v.mode == VisualLine
	v.mode = Normal
	e.apply(op, a, b, line)
	if op == "y" {
		e.goTo(a)
	}
	e.done()
}

func (e *Editor) join(space bool) {
	if e.row >= len(e.lines)-1 {
		return
	}
	l := e.lines[e.row]
	next := e.lines[e.row+1]
	at := e.lineStart(e.row) + len(l)
	i := 0
	if space {
		for i < len(next) && next[i] == ' ' {
			i++
		}
	}
	sep := ""
	if space && len(l) > 0 && i < len(next) && l[len(l)-1] != ' ' && next[i] != ')' {
		sep = " "
	}
	e.splice(at, at+1+i, sep)
	e.goTo(at)
}

func (e *Editor) replaceChars(ch rune) {
	n := max(1, e.vi.count)
	l := e.lines[e.row]
	if e.col+n > len(l) {
		return
	}
	at := e.cur()
	e.splice(at, at+n, strings.Repeat(string(ch), n))
	e.goTo(at + n - 1)
}

func (e *Editor) searchKey(msg tea.KeyMsg) {
	v := &e.vi
	switch msg.String() {
	case "esc", "ctrl+c":
		v.searching = false
	case "enter":
		v.searching = false
		if len(v.query) > 0 {
			v.last, v.lastBack = string(v.query), v.back
		}
		if v.last == "" {
			return
		}
		if at, ok := search(e.flat(), v.last, e.cur(), v.back); ok {
			e.goTo(at)
			e.want = e.col
		} else {
			v.msg = "not found: " + v.last
		}
	case "backspace", "ctrl+h":
		if len(v.query) == 0 {
			v.searching = false
			return
		}
		v.query = v.query[:len(v.query)-1]
	case " ":
		v.query = append(v.query, ' ')
	default:
		if msg.Type == tea.KeyRunes {
			v.query = append(v.query, msg.Runes...)
		}
	}
}

// repeat runs the last change again.
func (e *Editor) repeat(page int) {
	v := &e.vi
	keys := v.dot
	v.keys = nil
	if len(keys) == 0 {
		return
	}
	v.replaying = true
	for _, k := range keys {
		e.Key(k, page)
	}
	v.replaying = false
	v.dot = keys
	v.keys, v.changed = nil, false
}

// insertKey handles a key in insert mode: esc goes back to normal mode,
// the rest types as the editor does without vi.
func (e *Editor) insertKey(msg tea.KeyMsg, page int) bool {
	v := &e.vi
	if v.inserting && !v.replaying {
		v.keys = append(v.keys, msg)
	}
	if msg.String() == "esc" {
		v.mode = Normal
		v.session = false
		if e.col > 0 {
			e.col--
		}
		e.want = e.col
		if v.inserting && !v.replaying {
			v.dot = v.keys
		}
		v.keys, v.inserting, v.changed = nil, false, false
		return true
	}
	return e.plainKey(msg, page)
}
