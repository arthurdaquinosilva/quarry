package measure

import (
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/complete"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// spot is a value in a statement that a column must equal, which another
// of the column's values can take the place of.
type spot struct {
	from, to int // the value's bytes in the statement
	table    *db.Table
	alias    string
	column   string
	given    string // the value, as written without its quotes
}

// spots finds each "column = value" that a condition is made of. One it
// cannot place (an expression, a column two tables have) is left out.
func spots(cat *db.Catalog, d sqltext.Dialect, stmt string) []spot {
	refs := complete.Refs(cat, d, stmt)
	var toks []sqltext.Token
	for _, t := range sqltext.Lex(stmt, d) {
		if t.Kind != sqltext.Space && t.Kind != sqltext.Comment {
			toks = append(toks, t)
		}
	}
	name := func(i int) bool {
		return i >= 0 && i < len(toks) && (toks[i].Kind == sqltext.Word || toks[i].Kind == sqltext.Quoted)
	}
	// starts says whether a condition begins at i, and ends whether one
	// may end before it.
	starts := func(i int) bool {
		if i == 0 {
			return false
		}
		p := toks[i-1]
		return p.Is("WHERE") || p.Is("AND") || p.Is("OR") || p.Is("ON") || p.Text == "("
	}
	ends := func(i int) bool {
		return i == len(toks) || toks[i].Kind == sqltext.Word || toks[i].Text == ")" || toks[i].Text == ";" || toks[i].Text == "::"
	}
	// find is the table whose column toks[i] names, qualified by toks[q].
	find := func(q, i int) (complete.Ref, *db.Column) {
		var ref complete.Ref
		var col *db.Column
		for _, r := range refs {
			if r.Table == nil || q >= 0 && !strings.EqualFold(sqltext.Ident(toks[q]), r.Alias) {
				continue
			}
			if c := r.Table.Column(sqltext.Ident(toks[i])); c != nil {
				if col != nil {
					return complete.Ref{}, nil // two tables have it
				}
				ref, col = r, c
			}
		}
		return ref, col
	}
	var out []spot
	seen := map[string]bool{}
	add := func(q, i, v int) {
		ref, col := find(q, i)
		if col == nil || !comparable(col.Type) || ref.Table.IsView() {
			return
		}
		key := strings.ToLower(ref.Alias + "." + col.Name)
		if seen[key] { // status = 'a' OR status = 'b': the first is varied
			return
		}
		seen[key] = true
		t := toks[v]
		out = append(out, spot{t.Pos, t.Pos + len(t.Text), ref.Table, ref.Alias, col.Name, plain(t.Text)})
	}
	value := func(i int) bool {
		return i >= 0 && i < len(toks) && (toks[i].Kind == sqltext.Number || toks[i].Kind == sqltext.String && strings.HasPrefix(toks[i].Text, "'"))
	}
	for i := range toks {
		if toks[i].Text != "=" {
			continue
		}
		switch {
		case value(i+1) && ends(i+2) && name(i-1): // o.status = 'paid'
			if i >= 3 && toks[i-2].Text == "." && name(i-3) {
				if starts(i - 3) {
					add(i-3, i-1, i+1)
				}
			} else if starts(i - 1) {
				add(-1, i-1, i+1)
			}
		case value(i-1) && starts(i-1) && name(i+1): // 'paid' = o.status
			if i+3 < len(toks) && toks[i+2].Text == "." && name(i+3) {
				if ends(i + 4) {
					add(i+1, i+3, i-1)
				}
			} else if ends(i + 2) {
				add(-1, i+1, i-1)
			}
		}
	}
	return out
}

// comparable leaves out types whose values, written as text, may not
// equal themselves, or are not for reading.
func comparable(typ string) bool {
	typ = strings.ToLower(typ)
	for _, no := range []string{"float", "double", "real", "json", "blob", "binary", "bytea", "bit", "xml"} {
		if strings.Contains(typ, no) {
			return false
		}
	}
	return true
}

func plain(lit string) string {
	if len(lit) >= 2 && lit[0] == '\'' {
		return strings.ReplaceAll(lit[1:len(lit)-1], "''", "'")
	}
	return lit
}

// unique says whether cols hold all of a unique key of t: each value then
// finds at most one row.
func unique(t *db.Table, cols []string) bool {
	has := func(name string) bool {
		for _, c := range cols {
			if strings.EqualFold(c, name) {
				return true
			}
		}
		return false
	}
	pk, all := 0, true
	for _, c := range t.Columns {
		if c.PK {
			pk++
			all = all && has(c.Name)
		}
	}
	if pk > 0 && all {
		return true
	}
	for _, ix := range t.Indexes {
		if !ix.Unique || ix.Partial || len(ix.Columns) == 0 {
			continue
		}
		all := true
		for _, c := range ix.Columns {
			all = all && has(c)
		}
		if all {
			return true
		}
	}
	return false
}

// put writes literals in place of spots, which are in order.
func put(stmt string, at []spot, literals []string) string {
	var b strings.Builder
	from := 0
	for i, s := range at {
		b.WriteString(stmt[from:s.from])
		b.WriteString(literals[i])
		from = s.to
	}
	return b.String() + stmt[from:]
}
