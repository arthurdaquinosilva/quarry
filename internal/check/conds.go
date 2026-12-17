package check

import (
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// cond is one comparison of a table's column, read from a plan's filter or
// from the statement, and what it means for an index.
type cond struct {
	col   string
	kind  condKind
	join  bool   // compared with another table's column
	expr  string // the expression the column is inside: lower(email)
	fn    string // the function of expr: lower
	many  bool   // compared with a list: IN, = ANY
	like  bool   // LIKE with a fixed start: an index range
	wrong string // the type a cast of the column made it, which no index on it serves
}

type condKind int

const (
	equal   condKind = iota // =, IN, IS NULL: leads an index
	between                 // <, >, BETWEEN, LIKE 'a%': comes last in one
	inside                  // the column is inside an expression
	suffix                  // LIKE '%a', ILIKE, regular expressions: no B-tree serves it
	unequal                 // <>, NOT IN, IS NOT NULL: most rows match
)

// conds reads the comparisons of t's columns, t going by alias, in an
// expression joined by ANDs. or says it holds an OR at the top instead.
func conds(expr string, d sqltext.Dialect, t *db.Table, alias string) (out []cond, or bool) {
	var toks []sqltext.Token
	for _, tk := range sqltext.Lex(expr, d) {
		if tk.Kind != sqltext.Space && tk.Kind != sqltext.Comment {
			toks = append(toks, tk)
		}
	}
	return tokenConds(toks, t, alias, 0)
}

// maxNest bounds how deep parentheses are followed.
const maxNest = 50

func tokenConds(toks []sqltext.Token, t *db.Table, alias string, depth int) (out []cond, or bool) {
	toks = unwrap(toks)
	if t == nil || len(toks) == 0 || depth > maxNest {
		return nil, false
	}
	parts, isOr := splitBool(toks)
	if isOr {
		return nil, true
	}
	if len(parts) > 1 {
		for _, p := range parts {
			c, o := tokenConds(p, t, alias, depth+1)
			out = append(out, c...)
			or = or || o
		}
		return out, or
	}
	if c, ok := comparison(toks, t, alias); ok {
		out = append(out, c)
	}
	return out, false
}

// unwrap takes off parentheses around all of toks.
func unwrap(toks []sqltext.Token) []sqltext.Token {
	for len(toks) >= 2 && toks[0].Text == "(" {
		depth, end := 0, -1
		for i, t := range toks {
			if t.Text == "(" {
				depth++
			} else if t.Text == ")" {
				if depth--; depth == 0 {
					end = i
					break
				}
			}
		}
		if end != len(toks)-1 {
			return toks
		}
		toks = toks[1:end]
	}
	return toks
}

// splitBool cuts toks at each AND outside parentheses, but BETWEEN's; or
// says an OR was met there instead.
func splitBool(toks []sqltext.Token) (parts [][]sqltext.Token, or bool) {
	depth, from, between := 0, 0, false
	for i, t := range toks {
		switch {
		case t.Text == "(":
			depth++
		case t.Text == ")":
			depth--
		case depth != 0:
		case t.Is("OR"):
			return nil, true
		case t.Is("BETWEEN"):
			between = true
		case t.Is("AND"):
			if between {
				between = false
				continue
			}
			parts = append(parts, toks[from:i])
			from = i + 1
		}
	}
	return append(parts, toks[from:]), false
}

// comparison reads one "left operator right".
func comparison(toks []sqltext.Token, t *db.Table, alias string) (cond, bool) {
	depth := 0
	for i, tk := range toks {
		switch {
		case tk.Text == "(" || tk.Text == "[":
			depth++
			continue
		case tk.Text == ")" || tk.Text == "]":
			depth--
			continue
		case depth != 0 || i == 0:
			continue
		}
		op, n := operator(toks[i:])
		if op == "" {
			continue
		}
		left, right := toks[:i], toks[i+n:]
		c, ok := side(left, t, alias)
		other := right
		if !ok {
			// 5 < x: turned around. Only a comparison reads the same.
			if c, ok = side(right, t, alias); !ok || !strings.Contains("= < > <= >= <> !=", op) {
				return cond{}, false
			}
			other = left
		}
		c.join = mentionsOther(other, alias)
		if c.kind == inside {
			return c, true
		}
		switch op {
		case "=", "IN", "IS", "<=>":
			c.kind = equal
			c.many = op == "IN" || len(other) > 0 && (other[0].Is("ANY") || other[0].Is("SOME"))
		case "<", ">", "<=", ">=", "BETWEEN":
			c.kind = between
		case "LIKE", "~~":
			c.kind = suffix
			if v := firstString(other); v != "" && !strings.ContainsAny(v[:1], "%_") {
				c.kind, c.like = between, true
				if !strings.ContainsAny(v, "%_") {
					c.kind, c.like = equal, false
				}
			}
		case "<>", "!=", "NOT", "IS NOT":
			c.kind = unequal
		default:
			c.kind = suffix
		}
		return c, true
	}
	return cond{}, false
}

// operator reads the comparison toks start with, and how many tokens it
// takes; "" when they start with none.
func operator(toks []sqltext.Token) (string, int) {
	var b strings.Builder
	n := 0
	for n < len(toks) && toks[n].Kind != sqltext.String && toks[n].Text != "" && strings.Trim(toks[n].Text, "<>=!~*") == "" {
		b.WriteString(toks[n].Text)
		n++
	}
	if n > 0 {
		return b.String(), n
	}
	switch t := toks[0]; {
	case t.Is("IS"):
		if len(toks) > 1 && toks[1].Is("NOT") {
			return "IS NOT", 2
		}
		return "IS", 1
	case t.Is("IN"), t.Is("BETWEEN"), t.Is("LIKE"), t.Is("ILIKE"), t.Is("NOT"), t.Is("REGEXP"), t.Is("RLIKE"), t.Is("GLOB"):
		return t.Upper(), 1
	}
	return "", 0
}

// side reads one side of a comparison as t's column, bare, cast or inside
// a function.
func side(toks []sqltext.Token, t *db.Table, alias string) (cond, bool) {
	toks = unwrap(toks)
	// A cast applies to what is left of it: (name)::text.
	depth := 0
	for i := len(toks) - 1; i > 0; i-- {
		switch toks[i].Text {
		case ")":
			depth++
		case "(":
			depth--
		}
		if toks[i].Text != "::" || depth != 0 {
			continue
		}
		to := strings.ToLower(join(toks[i+1:]))
		c, ok := side(toks[:i], t, alias)
		if !ok || c.kind == inside {
			return c, ok
		}
		// A varchar shown as ::text is how PostgreSQL compares it: an index
		// serves it. Any other cast changes the values.
		if col := t.Column(c.col); col != nil && to == "text" && !textual(col.Type) || to != "text" && to != "bpchar" {
			c.kind, c.wrong = inside, to
			c.expr = join(toks)
		}
		return c, true
	}
	if name, ok := column(toks, t, alias); ok {
		return cond{col: name}, true
	}
	if len(toks) >= 4 && toks[0].Kind == sqltext.Word && toks[1].Text == "(" && toks[len(toks)-1].Text == ")" {
		for i := 2; i < len(toks); i++ {
			for _, n := range []int{3, 1} {
				if i+n > len(toks) {
					continue
				}
				if name, ok := column(toks[i:i+n], t, alias); ok {
					return cond{col: name, kind: inside, fn: strings.ToLower(toks[0].Text), expr: join(toks)}, true
				}
			}
		}
	}
	return cond{}, false
}

func textual(typ string) bool {
	typ = strings.ToLower(typ)
	return strings.Contains(typ, "char") || strings.Contains(typ, "text") || typ == "name"
}

// column reads toks as a column of t: name, or alias.name.
func column(toks []sqltext.Token, t *db.Table, alias string) (string, bool) {
	name := func(tk sqltext.Token) (string, bool) {
		if tk.Kind != sqltext.Word && tk.Kind != sqltext.Quoted {
			return "", false
		}
		if c := t.Column(sqltext.Ident(tk)); c != nil {
			return c.Name, true
		}
		return "", false
	}
	switch {
	case len(toks) == 1:
		return name(toks[0])
	case len(toks) == 3 && toks[1].Text == ".":
		if q := sqltext.Ident(toks[0]); strings.EqualFold(q, alias) || alias == "" && strings.EqualFold(q, t.Name) {
			return name(toks[2])
		}
	case len(toks) == 5 && toks[1].Text == "." && toks[3].Text == ".": // MySQL: db.alias.column
		return column(toks[2:], t, alias)
	}
	return "", false
}

// mentionsOther says whether toks name a column of something other than
// alias.
func mentionsOther(toks []sqltext.Token, alias string) bool {
	for i := 0; i+2 < len(toks); i++ {
		if (toks[i].Kind == sqltext.Word || toks[i].Kind == sqltext.Quoted) && toks[i+1].Text == "." &&
			(toks[i+2].Kind == sqltext.Word || toks[i+2].Kind == sqltext.Quoted) && !strings.EqualFold(sqltext.Ident(toks[i]), alias) {
			return true
		}
	}
	return false
}

// firstString is the text of the first string in toks.
func firstString(toks []sqltext.Token) string {
	for _, t := range toks {
		if t.Kind == sqltext.String {
			return strings.Trim(t.Text, `'"`)
		}
	}
	return ""
}

// join writes toks back, with a space only where one is needed.
func join(toks []sqltext.Token) string {
	var b strings.Builder
	for i, t := range toks {
		if i > 0 {
			p := toks[i-1]
			wordy := func(k sqltext.Kind) bool {
				return k == sqltext.Word || k == sqltext.Quoted || k == sqltext.Number || k == sqltext.String
			}
			if wordy(p.Kind) && wordy(t.Kind) || p.Text == "," {
				b.WriteByte(' ')
			}
		}
		b.WriteString(t.Text)
	}
	return b.String()
}

// clause is what a statement's own words say, outside any parentheses.
type clauses struct {
	where  []sqltext.Token // WHERE's and ON's conditions, with AND between them
	order  string          // ORDER BY's keys
	set    []sqltext.Token // UPDATE's SET
	limit  float64         // LIMIT's count; -1 without one, 0 when it is not a number
	offset float64         // OFFSET's count; -1 without one
	group  bool            // GROUP BY or DISTINCT
	lock   bool            // FOR UPDATE or FOR SHARE
	total  bool            // aggregates every row into one
	scopes []scope         // every WHERE and ON, subqueries' too
	made   map[string]bool // the names of CTEs and subqueries in FROM
}

// scope is one SELECT's conditions, and the names its FROM brings in.
type scope struct {
	names map[string]bool
	where []sqltext.Token
}

// readScopes finds each SELECT's own conditions, at any depth.
func readScopes(toks []sqltext.Token) (out []scope) {
	type frame struct {
		scope
		cur string
	}
	stack := []*frame{{scope: scope{names: map[string]bool{}}}}
	end := func() {
		if top := stack[len(stack)-1]; len(top.where) > 0 {
			out = append(out, top.scope)
		}
		stack = stack[:len(stack)-1]
	}
	for i, t := range toks {
		top := stack[len(stack)-1]
		word := t.Kind == sqltext.Word || t.Kind == sqltext.Quoted
		switch {
		case t.Text == "(" && i+1 < len(toks) && (toks[i+1].Is("SELECT") || toks[i+1].Is("WITH")):
			stack = append(stack, &frame{scope: scope{names: map[string]bool{}}})
			continue
		case t.Text == "(":
			stack = append(stack, nil)
			stack[len(stack)-1] = top // the same scope, one parenthesis deeper
		case t.Text == ")":
			if len(stack) > 1 {
				if stack[len(stack)-2] == top {
					stack = stack[:len(stack)-1]
				} else {
					end()
					continue
				}
			}
		case t.Kind == sqltext.Word && clauseWords[t.Upper()]:
			top.cur = t.Upper()
			if (top.cur == "WHERE" || top.cur == "ON") && len(top.where) > 0 {
				top.where = append(top.where, sqltext.Token{Kind: sqltext.Word, Text: "AND"})
			}
			continue
		}
		switch top.cur {
		case "WHERE", "ON":
			top.where = append(top.where, t)
		case "FROM", "JOIN", "":
			if word {
				top.names[strings.ToLower(sqltext.Ident(t))] = true
			}
		}
	}
	for len(stack) > 0 {
		end()
	}
	return out
}

// madeNames are the names a statement gives to rows of its own: WITH
// name AS (…), and (SELECT …) name.
func madeNames(toks []sqltext.Token) map[string]bool {
	out := map[string]bool{}
	for i, t := range toks {
		if t.Kind != sqltext.Word && t.Kind != sqltext.Quoted || sqltext.IsKeyword(t) {
			continue
		}
		if i+2 < len(toks) && toks[i+1].Is("AS") && (toks[i+2].Text == "(" || toks[i+2].Is("MATERIALIZED") || toks[i+2].Is("NOT")) ||
			i > 0 && toks[i-1].Text == ")" || i > 1 && toks[i-1].Is("AS") && toks[i-2].Text == ")" {
			out[strings.ToLower(sqltext.Ident(t))] = true
		}
	}
	return out
}

var clauseWords = map[string]bool{
	"SELECT": true, "FROM": true, "WHERE": true, "GROUP": true, "HAVING": true, "ORDER": true, "LIMIT": true, "OFFSET": true,
	"FETCH": true, "FOR": true, "UNION": true, "INTERSECT": true, "EXCEPT": true, "WINDOW": true, "RETURNING": true,
	"JOIN": true, "LEFT": true, "RIGHT": true, "INNER": true, "CROSS": true, "FULL": true, "NATURAL": true, "ON": true,
	"SET": true, "USING": true,
}

var aggregates = map[string]bool{"count": true, "sum": true, "avg": true, "min": true, "max": true}

func readClauses(stmt string, d sqltext.Dialect) clauses {
	c := clauses{limit: -1, offset: -1}
	var toks []sqltext.Token
	for _, t := range sqltext.Lex(stmt, d) {
		if t.Kind != sqltext.Space && t.Kind != sqltext.Comment && t.Text != ";" {
			toks = append(toks, t)
		}
	}
	c.scopes, c.made = readScopes(toks), madeNames(toks)
	depth, cur := 0, ""
	var order, limit, offset []sqltext.Token
	aggregate := false
	for i, t := range toks {
		if t.Text == ")" {
			depth--
		}
		if depth == 0 && t.Kind == sqltext.Word && clauseWords[t.Upper()] {
			cur = t.Upper()
			switch cur {
			case "WHERE", "ON":
				if len(c.where) > 0 {
					c.where = append(c.where, sqltext.Token{Kind: sqltext.Word, Text: "AND"})
				}
			case "GROUP", "UNION":
				c.group = true
			case "FOR":
				if i+1 < len(toks) && (toks[i+1].Is("UPDATE") || toks[i+1].Is("SHARE") || toks[i+1].Is("NO") || toks[i+1].Is("KEY")) {
					c.lock = true
				}
			case "FETCH": // FETCH FIRST 20 ROWS ONLY
				for _, n := range toks[i+1:] {
					if n.Kind == sqltext.Number {
						limit = []sqltext.Token{n}
						break
					}
				}
				if limit == nil {
					limit = []sqltext.Token{{Kind: sqltext.Number, Text: "1"}}
				}
			}
			continue
		}
		if t.Text == "(" {
			if depth == 0 && cur == "SELECT" && i > 0 && aggregates[strings.ToLower(toks[i-1].Text)] {
				aggregate = true
			}
			depth++
		}
		switch cur {
		case "SELECT":
			if depth == 0 && t.Is("DISTINCT") {
				c.group = true
			}
			if depth == 0 && t.Is("OVER") {
				c.group = true // a window function keeps every row
			}
		case "WHERE", "ON":
			c.where = append(c.where, t)
		case "ORDER":
			if !t.Is("BY") || depth > 0 {
				order = append(order, t)
			}
		case "SET":
			c.set = append(c.set, t)
		case "LIMIT":
			limit = append(limit, t)
		case "OFFSET":
			offset = append(offset, t)
		}
	}
	c.total = aggregate && !c.group
	c.order = join(order)
	if len(limit) == 3 && limit[1].Text == "," { // MySQL and SQLite: LIMIT offset, count
		offset, limit = limit[:1], limit[2:]
	}
	if limit != nil && !limit[0].Is("ALL") && !limit[0].Is("NULL") {
		c.limit = number(limit[0])
	}
	if offset != nil {
		c.offset = number(offset[0])
	}
	return c
}

func number(t sqltext.Token) float64 {
	var v float64
	for _, r := range t.Text {
		if r < '0' || r > '9' || v > 1e15 {
			return 0
		}
		v = v*10 + float64(r-'0')
	}
	return v
}

// sortKeys reads an ORDER BY's keys as columns of t, each with its
// direction; nil when one is not a plain column of it.
func sortKeys(keys string, d sqltext.Dialect, t *db.Table, alias string) (cols []string, desc []bool) {
	if t == nil || keys == "" {
		return nil, nil
	}
	var toks []sqltext.Token
	for _, tk := range sqltext.Lex(keys, d) {
		if tk.Kind != sqltext.Space && tk.Kind != sqltext.Comment {
			toks = append(toks, tk)
		}
	}
	var cur []sqltext.Token
	for i := 0; i <= len(toks); i++ {
		if i < len(toks) && toks[i].Text != "," {
			cur = append(cur, toks[i])
			continue
		}
		down := false
		if n := len(cur); n >= 2 && cur[n-2].Is("NULLS") { // the default or not, an index can be read for it only as built
			return nil, nil
		}
		if n := len(cur); n > 0 && (cur[n-1].Is("ASC") || cur[n-1].Is("DESC")) {
			down = cur[n-1].Is("DESC")
			cur = cur[:n-1]
		}
		name, ok := column(unwrap(cur), t, alias)
		if !ok {
			return nil, nil
		}
		cols, desc = append(cols, name), append(desc, down)
		cur = nil
	}
	return cols, desc
}
