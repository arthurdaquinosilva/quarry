package sqltext

import "strings"

// Stmt is one statement of a script: Text is src[Start:End], trimmed of
// surrounding space and its terminating semicolon.
type Stmt struct {
	Start, End int
	Text       string
	// Stop is where the next statement may begin: just past the
	// terminator, or End for the last statement.
	Stop int
}

// Split cuts src into statements at semicolons that are not inside a
// string, name, comment or body. Bodies of CREATE TRIGGER, PROCEDURE and
// FUNCTION written as BEGIN … END keep their inner semicolons, and in MySQL
// a DELIMITER line changes the terminator as the mysql client does.
// Statements holding nothing but comments are left out.
func Split(src string, d Dialect) []Stmt {
	var out []Stmt
	toks := Lex(src, d)
	delim := ";"
	start := 0  // byte offset where the current statement began
	first := "" // the statement's first keyword
	depth := 0  // BEGIN … END nesting inside a CREATE
	parens := 0
	emit := func(end, stop int) {
		if s, ok := trim(src, toks, start, end); ok {
			s.Stop = stop
			out = append(out, s)
		}
		start, first, depth, parens = stop, "", 0, 0
	}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if d == MySQL && t.Is("DELIMITER") && atLineStart(src, t.Pos) {
			// DELIMITER $$ — the rest of the line names the terminator.
			emit(t.Pos, t.Pos)
			eol := strings.IndexByte(src[t.Pos:], '\n')
			if eol < 0 {
				eol = len(src) - t.Pos
			}
			if nd := strings.TrimSpace(src[t.Pos+len(t.Text) : t.Pos+eol]); nd != "" {
				delim = nd
			}
			for i+1 < len(toks) && toks[i+1].Pos < t.Pos+eol {
				i++
			}
			start = t.Pos + eol
			continue
		}
		switch t.Kind {
		case Space, Comment:
			continue
		case Word:
			u := t.Upper()
			if first == "" {
				first = u
			}
			if first == "CREATE" {
				switch u {
				case "BEGIN", "CASE":
					depth++
				case "END":
					if n := nextWord(toks, i); depth > 0 && n != "IF" && n != "LOOP" && n != "WHILE" && n != "REPEAT" {
						depth--
					}
				}
			}
		case Punct:
			switch t.Text {
			case "(":
				parens++
			case ")":
				parens--
			}
		}
		if first == "" {
			first = "?"
		}
		if delim != ";" {
			// A custom delimiter may be several tokens long, like $$ or //.
			// It may also end a word: end$$.
			end := min(len(src), t.Pos+len(t.Text)+len(delim)-1)
			if k := strings.Index(src[t.Pos:end], delim); k >= 0 && t.Kind != String && t.Kind != Quoted {
				stop := t.Pos + k + len(delim)
				for i+1 < len(toks) && toks[i+1].Pos < stop {
					i++
				}
				emit(t.Pos+k, stop)
			}
			continue
		}
		if t.Kind == Punct && t.Text == ";" && depth <= 0 {
			emit(t.Pos, t.Pos+1)
		}
	}
	emit(len(src), len(src))
	return out
}

// trim returns the statement in src[from:to] without the space and
// comments around it, or false when nothing else is there.
func trim(src string, toks []Token, from, to int) (Stmt, bool) {
	lo, hi := -1, -1
	for _, t := range toks {
		if t.Pos < from || t.Pos >= to {
			continue
		}
		if t.Kind == Space {
			continue
		}
		if t.Kind != Comment && lo < 0 {
			lo = t.Pos
		}
		if t.Kind != Comment {
			hi = min(t.Pos+len(t.Text), to)
		}
	}
	if lo < 0 {
		return Stmt{}, false
	}
	// Keep comments that lead into the statement on the lines just above
	// it out of Text: the database does not need them, and the statement
	// starts where its first word does.
	return Stmt{Start: lo, End: hi, Text: src[lo:hi]}, true
}

func atLineStart(src string, pos int) bool {
	for i := pos - 1; i >= 0; i-- {
		switch src[i] {
		case ' ', '\t':
			continue
		case '\n':
			return true
		default:
			return false
		}
	}
	return true
}

// nextWord is the upper-cased next Word after toks[i], skipping space and
// comments, or "".
func nextWord(toks []Token, i int) string {
	for j := i + 1; j < len(toks); j++ {
		switch toks[j].Kind {
		case Space, Comment:
			continue
		case Word:
			return toks[j].Upper()
		}
		return ""
	}
	return ""
}

// At returns the statement the cursor at byte offset pos is in or just
// after, as DataGrip picks the statement to run: inside one, that one; in
// the space after one, the one before; before the first, the first.
func At(src string, pos int, d Dialect) (Stmt, bool) {
	stmts := Split(src, d)
	if len(stmts) == 0 {
		return Stmt{}, false
	}
	bi := 0
	for i, s := range stmts {
		if s.Start > pos {
			break
		}
		bi = i
	}
	// Past the terminator, in the space before a statement that begins
	// on the cursor's own line: that one, as the eye reads it.
	if n := bi + 1; n < len(stmts) && pos >= stmts[bi].Stop && pos <= stmts[n].Start &&
		!strings.Contains(src[pos:stmts[n].Start], "\n") {
		bi = n
	}
	return stmts[bi], true
}
