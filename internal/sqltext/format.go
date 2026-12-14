package sqltext

import "strings"

// Format lays a statement out: each clause on a line of its own, joins
// under FROM, AND and OR under WHERE, subqueries indented, keywords in
// upper case. It changes only space and the case of keywords: names,
// strings, numbers and comments stay as they are written.
func Format(stmt string, d Dialect) string {
	var toks []ftok
	adj := false // the last token touched this one, no space between
	for _, t := range Lex(stmt, d) {
		if t.Kind == Space {
			adj = false
			continue
		}
		toks = append(toks, ftok{Token: t, adj: adj, idx: len(toks)})
		adj = t.Kind != Comment || !strings.HasPrefix(t.Text, "--") && !strings.HasPrefix(t.Text, "#")
	}
	if len(toks) == 0 {
		return strings.TrimSpace(stmt)
	}
	f := formatter{toks: toks, frames: []frame{{sub: true}}, d: d}
	for f.i = 0; f.i < len(toks); f.i++ {
		f.token()
	}
	out := f.b.String()
	if f.fresh { // a line comment ended it: drop the line break written after it
		out = strings.TrimRight(out, " ")
		out = strings.TrimSuffix(out, "\n")
	}
	return out
}

type ftok struct {
	Token
	adj bool // nothing separated it from the token before
	idx int  // its place in the formatter's tokens
}

// frame is a level of parentheses: a subquery's has clauses and is laid
// out on lines of its own; a call's or a list's stays inline.
type frame struct {
	indent   int
	sub      bool   // a subquery (or the statement itself)
	clause   string // the clause the tokens are in: SELECT, WHERE…
	between  bool   // a BETWEEN waits for its AND
	commas   bool   // break the SELECT list after its commas
	listFrom int    // the column the SELECT list starts at
}

type formatter struct {
	toks   []ftok
	i      int
	b      strings.Builder
	col    int
	frames []frame
	fresh  bool // at the start of a line, its indent written
	d      Dialect
}

// clauses start a line in a subquery's frame.
var clauses = map[string]bool{
	"SELECT": true, "FROM": true, "WHERE": true, "GROUP": true, "ORDER": true, "HAVING": true,
	"LIMIT": true, "OFFSET": true, "UNION": true, "INTERSECT": true, "EXCEPT": true, "VALUES": true,
	"SET": true, "RETURNING": true, "WINDOW": true, "INSERT": true, "UPDATE": true, "DELETE": true,
	"WITH": true, "FETCH": true, "ON CONFLICT": true,
}

// joins start a line too, at the clause's indent.
var joins = map[string]bool{"JOIN": true, "LEFT": true, "RIGHT": true, "FULL": true, "INNER": true, "CROSS": true, "NATURAL": true}

// spaced are keywords written with a space before a parenthesis: the rest,
// LEFT( and REPLACE( among them, are calls.
var spaced = map[string]bool{
	"IN": true, "VALUES": true, "AS": true, "ON": true, "USING": true, "EXISTS": true, "NOT": true,
	"AND": true, "OR": true, "WHERE": true, "SELECT": true, "FROM": true, "JOIN": true, "INTO": true,
	"OVER": true, "FILTER": true, "ALL": true, "ANY": true, "WITH": true, "TABLE": true, "THEN": true,
	"ELSE": true, "WHEN": true, "SET": true, "RETURNING": true, "BY": true, "DISTINCT": true, "UNION": true,
	"LATERAL": true, "RECURSIVE": true, "MATERIALIZED": true, "IS": true, "LIKE": true, "ILIKE": true,
	"CASE": true, "HAVING": true, "REFERENCES": true, "KEY": true, "CHECK": true, "UNIQUE": true,
	"CONSTRAINT": true, "INDEX": true, "TO": true, "DO": true, "CONFLICT": true,
}

func (f *formatter) cur() *frame { return &f.frames[len(f.frames)-1] }

// next is the i-th significant token after the current one.
func (f *formatter) next(n int) *ftok {
	if j := f.i + n; j < len(f.toks) {
		return &f.toks[j]
	}
	return nil
}

func (f *formatter) prev() *ftok {
	if f.i > 0 {
		return &f.toks[f.i-1]
	}
	return nil
}

func (f *formatter) write(s string) {
	f.b.WriteString(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		f.col = len([]rune(s[i+1:]))
	} else {
		f.col += len([]rune(s))
	}
	f.fresh = false
}

// newline starts a line at indent, unless the output is empty or already
// at a fresh line.
func (f *formatter) newline(indent int) {
	if f.b.Len() == 0 {
		return
	}
	if f.fresh {
		return
	}
	s := strings.TrimRight(f.b.String(), " ")
	f.b.Reset()
	f.b.WriteString(s)
	f.b.WriteString("\n" + strings.Repeat(" ", indent))
	f.col = indent
	f.fresh = true
}

// keyword is t as a keyword in upper case, or "" when it is not one: a
// name, or a call such as left(…).
func (f *formatter) keyword(t *ftok) string {
	if t.Kind != Word || !Keywords[t.Upper()] {
		return ""
	}
	// After AS a word is a name: count(*) AS first.
	if j := t.idx; j > 0 && f.toks[j-1].Is("AS") && !t.Is("MATERIALIZED") && !t.Is("NOT") {
		return ""
	}
	if n := f.nextOf(t); n != nil && n.Text == "(" && n.adj && !spaced[t.Upper()] {
		return "" // a call: left(x), replace(…)
	}
	return t.Upper()
}

func (f *formatter) nextOf(t *ftok) *ftok {
	if j := t.idx + 1; j < len(f.toks) {
		return &f.toks[j]
	}
	return nil
}

// clauseAt names the clause starting at the current token, if one does.
func (f *formatter) clauseAt() string {
	t := &f.toks[f.i]
	kw := f.keyword(t)
	switch kw {
	case "":
		return ""
	case "GROUP", "ORDER":
		if n := f.next(1); n != nil && n.Is("BY") {
			return kw
		}
		return ""
	case "ON":
		if n := f.next(1); n != nil && (n.Is("CONFLICT")) {
			return "ON CONFLICT"
		}
		return ""
	case "INSERT", "UPDATE", "DELETE":
		// Only as a statement's verb: not ON DELETE CASCADE, FOR UPDATE.
		if p := f.prev(); p != nil && (p.Is("ON") || p.Is("FOR") || p.Is("BEFORE") || p.Is("AFTER") || p.Is("OF") || p.Is("DO") || p.Text == ",") {
			return ""
		}
	case "SET":
		if f.cur().clause != "UPDATE" {
			return ""
		}
	case "VALUES":
		if c := f.cur().clause; c != "INSERT" && c != "" && c != "WITH" {
			return ""
		}
	case "WITH":
		if p := f.prev(); p != nil {
			return "" // WITH ORDINALITY, WITH TIME ZONE
		}
	case "FETCH":
		if c := f.cur().clause; c == "" {
			return ""
		}
	case "FROM":
		if p := f.prev(); p != nil && p.Is("DELETE") {
			return ""
		}
	case "UNION", "INTERSECT", "EXCEPT", "SELECT":
	default:
		if !clauses[kw] {
			return ""
		}
	}
	return kw
}

func (f *formatter) joinAt() bool {
	t := &f.toks[f.i]
	if !joins[f.keyword(t)] {
		return false
	}
	if p := f.prev(); p != nil && p.Kind == Word && (joins[p.Upper()] || p.Is("OUTER")) {
		return false // the JOIN of LEFT JOIN
	}
	if t.Is("JOIN") {
		return true
	}
	for n := 1; n < 4; n++ {
		nt := f.next(n)
		if nt == nil || nt.Kind != Word {
			return false
		}
		if nt.Is("JOIN") {
			return true
		}
		if !nt.Is("OUTER") && !joins[nt.Upper()] {
			return false
		}
	}
	return false
}

// selectLong says whether the SELECT list from the current token runs
// past a comfortable width, to break it after its commas.
func (f *formatter) selectLong() bool {
	n, depth := 0, 0
	for j := f.i + 1; j < len(f.toks); j++ {
		t := f.toks[j]
		switch t.Text {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth < 0 || depth == 0 && t.Kind == Word && (t.Is("FROM") || t.Is("INTO") || t.Is("WHERE") || t.Is("UNION")) {
			break
		}
		n += len(t.Text) + 1
		if n > 72 {
			return true
		}
	}
	return false
}

// space says whether to write a space before t. Tokens written apart stay
// apart when together they would read as something else: . 5 is not .5.
func (f *formatter) space(t *ftok) bool {
	sp := f.spaceWanted(t)
	if !sp && !t.adj && !f.fresh {
		if p := f.prev(); p != nil {
			if l := Lex(p.Text+t.Text, f.d); len(l) != 2 || l[0].Text != p.Text {
				return true
			}
		}
	}
	return sp
}

func (f *formatter) spaceWanted(t *ftok) bool {
	p := f.prev()
	if p == nil || f.fresh {
		return false
	}
	switch {
	case t.Text == "," || t.Text == ";" || t.Text == ")" || t.Text == "." || t.Text == "::" || t.Text == "[" || t.Text == "]":
		return false
	case p.Text == "(" || p.Text == "." || p.Text == "::" || p.Text == "[":
		return false
	case t.Text == "(":
		if p.Kind == Word || p.Kind == Quoted {
			if Keywords[p.Upper()] && spaced[p.Upper()] {
				return true
			}
			// INSERT INTO t (a, b), REFERENCES t (id): a table's columns.
			if j := f.i - 2; j >= 0 && (f.toks[j].Is("INTO") || f.toks[j].Is("TABLE") || f.toks[j].Is("REFERENCES") || f.toks[j].Is("EXISTS") || f.toks[j].Is("AS")) {
				return true
			}
			return !t.adj && f.keyword(p) != ""
		}
		return !t.adj || p.Kind == Punct && p.Text != ")"
	case t.Kind == Punct && p.Kind == Punct && t.adj:
		return false // >=, <>, ||, ->>
	case (t.Kind == Number || t.Kind == Word || t.Kind == Param || t.Kind == Quoted || t.Kind == String) && p.Kind == Punct && t.adj && (p.Text == "-" || p.Text == "+" || p.Text == "~"):
		// -1 after an operator or a keyword stays together
		if j := f.i - 2; j < 0 || f.toks[j].Kind == Punct || f.toks[j].Kind == Word && Keywords[f.toks[j].Upper()] {
			return false
		}
	}
	return true
}

func (f *formatter) token() {
	t := &f.toks[f.i]
	fr := f.cur()
	if fr.sub {
		if c := f.clauseAt(); c != "" {
			f.newline(fr.indent)
			fr.clause, fr.commas = c, false
			if c == "SELECT" {
				fr.commas = f.selectLong()
			}
		} else if f.joinAt() {
			f.newline(fr.indent)
			fr.clause = "FROM"
		} else if (t.Is("AND") || t.Is("OR")) && (fr.clause == "WHERE" || fr.clause == "HAVING" || fr.clause == "FROM") && !fr.between {
			f.newline(fr.indent + 2)
		}
	}
	if t.Is("BETWEEN") {
		fr.between = true
	} else if t.Is("AND") {
		fr.between = false
	}
	if f.space(t) {
		f.write(" ")
	}
	text := t.Text
	if kw := f.keyword(t); kw != "" {
		text = kw
	}
	switch {
	case t.Text == "(":
		f.write("(")
		n := f.next(1)
		if n != nil && (n.Is("SELECT") || n.Is("WITH")) {
			f.frames = append(f.frames, frame{indent: fr.indent + 4, sub: true})
			f.newline(fr.indent + 4)
		} else {
			f.frames = append(f.frames, frame{indent: fr.indent})
		}
		return
	case t.Text == ")":
		if len(f.frames) > 1 {
			if f.cur().sub {
				f.frames = f.frames[:len(f.frames)-1]
				f.newline(f.cur().indent)
			} else {
				f.frames = f.frames[:len(f.frames)-1]
			}
		}
		f.write(")")
		return
	case t.Kind == Comment:
		f.write(text)
		if strings.HasPrefix(text, "--") || strings.HasPrefix(text, "#") {
			f.newline(f.cur().indent)
		}
		return
	}
	f.write(text)
	if t.Text == "," && fr.sub && fr.clause == "SELECT" && fr.commas {
		f.newline(fr.indent + 4)
	}
	if fr.sub && f.keyword(t) == "SELECT" && fr.commas {
		f.newline(fr.indent + 4)
	}
}
