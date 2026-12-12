// Package complete suggests what to type next in a SQL statement, from
// the catalog: tables after FROM and JOIN, a table's columns after its
// alias and a dot, and after JOIN whole clauses that follow foreign keys,
// "customers c on c.id = o.customer_id", as DataGrip does.
package complete

import (
	"sort"
	"strconv"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Kind is what an item names.
type Kind int

const (
	Table Kind = iota
	Column
	Join // a whole join clause
	Keyword
)

// Item is one suggestion.
type Item struct {
	Label  string // shown in the list
	Insert string // replaces the word before the cursor
	Detail string // shown muted beside it: a type, a table
	Kind   Kind
}

// Ref is a table named in the statement, and the name it goes by there.
type Ref struct {
	Table *db.Table
	Alias string // the alias, or the table's own name
}

// Suggest returns what may come at offset pos of stmt, best first, for the
// word ending at pos (which may be empty).
func Suggest(c *db.Catalog, d sqltext.Dialect, stmt string, pos int) []Item {
	if c == nil {
		return nil
	}
	pos = max(0, min(pos, len(stmt)))
	toks := sqltext.Lex(stmt[:pos], d)
	word := ""
	if n := len(toks); n > 0 && toks[n-1].Kind == sqltext.Word {
		word = toks[n-1].Text
		toks = toks[:n-1]
	}
	refs := Refs(c, d, stmt)

	// alias.<word>: that table's columns.
	if n := len(toks); n >= 2 && toks[n-1].Text == "." && (toks[n-2].Kind == sqltext.Word || toks[n-2].Kind == sqltext.Quoted) {
		name := sqltext.Ident(toks[n-2])
		for _, r := range refs {
			if strings.EqualFold(r.Alias, name) {
				return filter(columns(r.Table, ""), word)
			}
		}
		// schema.<word>: its tables.
		for _, s := range c.Schemas {
			if strings.EqualFold(s.Name, name) {
				var items []Item
				for _, t := range s.Tables {
					items = append(items, Item{Label: t.Name, Insert: quote(d, t.Name), Detail: t.Kind, Kind: Table})
				}
				return filter(items, word)
			}
		}
		return nil
	}

	prev := lastWord(toks)
	switch prev {
	case "FROM", "UPDATE", "INTO", "TABLE", "DESCRIBE":
		return filter(tables(c, d), word)
	case "JOIN":
		return filter(append(joins(c, d, refs), tables(c, d)...), word)
	case "ON":
		return filter(append(conditions(d, refs), scopeColumns(refs)...), word)
	}
	var items []Item
	if len(refs) > 0 {
		items = append(items, scopeColumns(refs)...)
	}
	if word != "" {
		items = append(items, keywords()...)
		if len(refs) == 0 {
			items = append(items, tables(c, d)...)
		}
	}
	return filter(items, word)
}

// lastWord is the last keyword before the cursor, skipping names, dots
// and commas, so that "from a, b" still completes tables.
func lastWord(toks []sqltext.Token) string {
	for i := len(toks) - 1; i >= 0; i-- {
		t := toks[i]
		switch t.Kind {
		case sqltext.Space, sqltext.Comment:
			continue
		case sqltext.Word:
			if sqltext.IsKeyword(t) {
				u := t.Upper()
				if u == "AS" {
					return "AS"
				}
				return u
			}
			return "" // a name: the cursor follows one, so not a table slot
		}
		if t.Text == "," {
			// In a FROM list, after a comma comes another table.
			for j := i - 1; j >= 0; j-- {
				if toks[j].Kind == sqltext.Word && sqltext.IsKeyword(toks[j]) {
					if u := toks[j].Upper(); u == "FROM" {
						return u
					}
					return ""
				}
			}
		}
		return ""
	}
	return ""
}

// Refs finds the tables a statement names after FROM, JOIN, UPDATE and
// INTO, with their aliases.
func Refs(c *db.Catalog, d sqltext.Dialect, stmt string) []Ref {
	var sig []sqltext.Token
	for _, t := range sqltext.Lex(stmt, d) {
		if t.Kind != sqltext.Space && t.Kind != sqltext.Comment {
			sig = append(sig, t)
		}
	}
	var out []Ref
	for i := 0; i < len(sig); i++ {
		switch sig[i].Upper() {
		case "FROM", "JOIN", "UPDATE", "INTO":
		default:
			continue
		}
		for j := i + 1; j < len(sig); {
			if sig[j].Kind != sqltext.Word && sig[j].Kind != sqltext.Quoted || sqltext.IsKeyword(sig[j]) {
				break
			}
			schema, name := "", sqltext.Ident(sig[j])
			j++
			if j+1 < len(sig) && sig[j].Text == "." {
				schema, name = name, sqltext.Ident(sig[j+1])
				j += 2
			}
			t := c.Table(schema, name)
			alias := name
			if j < len(sig) && sig[j].Is("AS") {
				j++
			}
			if j < len(sig) && (sig[j].Kind == sqltext.Word && !sqltext.IsKeyword(sig[j]) || sig[j].Kind == sqltext.Quoted) {
				alias = sqltext.Ident(sig[j])
				j++
			}
			if t != nil {
				out = append(out, Ref{t, alias})
			}
			// FROM a, b: another table after a comma.
			if j < len(sig) && sig[j].Text == "," && sig[i].Upper() == "FROM" {
				j++
				continue
			}
			break
		}
	}
	return out
}

func tables(c *db.Catalog, d sqltext.Dialect) []Item {
	var items []Item
	for _, s := range c.Schemas {
		for _, t := range s.Tables {
			ins := quote(d, t.Name)
			label := t.Name
			if s.Name != c.Current {
				ins = quote(d, s.Name) + "." + ins
				label = s.Name + "." + t.Name
			}
			items = append(items, Item{Label: label, Insert: ins, Detail: t.Kind, Kind: Table})
		}
	}
	return items
}

func columns(t *db.Table, prefix string) []Item {
	var items []Item
	for _, col := range t.Columns {
		items = append(items, Item{Label: prefix + col.Name, Insert: prefix + col.Name, Detail: col.Type, Kind: Column})
	}
	return items
}

// scopeColumns are the columns of the tables in the statement, qualified
// by alias when there is more than one table.
func scopeColumns(refs []Ref) []Item {
	var items []Item
	for _, r := range refs {
		prefix := ""
		if len(refs) > 1 {
			prefix = r.Alias + "."
		}
		items = append(items, columns(r.Table, prefix)...)
	}
	return items
}

// joins are join clauses to the tables related to those already in the
// statement by a foreign key, either way.
func joins(c *db.Catalog, d sqltext.Dialect, refs []Ref) []Item {
	var items []Item
	taken := map[string]bool{}
	for _, r := range refs {
		taken[strings.ToLower(r.Alias)] = true
	}
	add := func(other *db.Table, cond func(alias string) string, via string) {
		alias := Alias(other.Name, taken)
		name := quote(d, other.Name)
		if other.Schema != c.Current {
			name = quote(d, other.Schema) + "." + name
		}
		items = append(items, Item{Label: other.Name + " " + alias + " on " + cond(alias), Insert: name + " " + alias + " on " + cond(alias),
			Detail: via, Kind: Join})
	}
	for _, r := range refs {
		for _, fk := range r.Table.FKs { // r points at another table
			if other := c.Table(fk.RefSchema, fk.RefTable); other != nil {
				fk := fk
				add(other, func(a string) string { return pairs(a, fk.RefColumns, r.Alias, fk.Columns) }, "→ "+fk.RefTable)
			}
		}
		for _, fk := range r.Table.Refs { // another table points at r
			if other := c.Table(fk.Schema, fk.Table); other != nil {
				fk := fk
				add(other, func(a string) string { return pairs(a, fk.Columns, r.Alias, fk.RefColumns) }, "← "+fk.Table)
			}
		}
	}
	return items
}

// conditions are ON conditions joining the last table named to those
// before it, along foreign keys.
func conditions(d sqltext.Dialect, refs []Ref) []Item {
	if len(refs) < 2 {
		return nil
	}
	last := refs[len(refs)-1]
	var items []Item
	for _, r := range refs[:len(refs)-1] {
		for _, fk := range last.Table.FKs {
			if strings.EqualFold(fk.RefTable, r.Table.Name) && strings.EqualFold(fk.RefSchema, r.Table.Schema) {
				s := pairs(last.Alias, fk.Columns, r.Alias, fk.RefColumns)
				items = append(items, Item{Label: s, Insert: s, Detail: "foreign key", Kind: Join})
			}
		}
		for _, fk := range r.Table.FKs {
			if strings.EqualFold(fk.RefTable, last.Table.Name) && strings.EqualFold(fk.RefSchema, last.Table.Schema) {
				s := pairs(last.Alias, fk.RefColumns, r.Alias, fk.Columns)
				items = append(items, Item{Label: s, Insert: s, Detail: "foreign key", Kind: Join})
			}
		}
	}
	return items
}

func pairs(a string, acols []string, b string, bcols []string) string {
	var parts []string
	for i := range acols {
		if i < len(bcols) {
			parts = append(parts, a+"."+acols[i]+" = "+b+"."+bcols[i])
		}
	}
	return strings.Join(parts, " and ")
}

// Alias makes a short alias for a table: its words' initials, order_items
// → oi, with a number when taken. It marks the alias taken.
func Alias(name string, taken map[string]bool) string {
	var b strings.Builder
	for _, w := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '_' || r == ' ' || r == '.' }) {
		for _, r := range w {
			if r >= 'a' && r <= 'z' {
				b.WriteRune(r)
				break
			}
		}
	}
	a := b.String()
	if a == "" {
		a = "t"
	}
	if sqltext.Keywords[strings.ToUpper(a)] {
		a += "_"
	}
	base := a
	for n := 2; taken[a]; n++ {
		a = base + strconv.Itoa(n)
	}
	taken[a] = true
	return a
}

func keywords() []Item {
	var items []Item
	for k := range sqltext.Keywords {
		items = append(items, Item{Label: strings.ToLower(k), Insert: strings.ToLower(k), Kind: Keyword})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
	return items
}

func quote(d sqltext.Dialect, name string) string { return db.QuoteIfNeeded(d, name) }

// filter keeps the items matching word: those starting with it first,
// then those containing it, each in their order.
func filter(items []Item, word string) []Item {
	if word == "" {
		return items
	}
	w := strings.ToLower(word)
	var pre, in []Item
	for _, it := range items {
		l := strings.ToLower(it.Label)
		// A qualified column matches on its own name too.
		bare := l[strings.LastIndexByte(l, '.')+1:]
		switch {
		case l == w && it.Kind == Keyword:
			continue // nothing to complete
		case strings.HasPrefix(l, w) || strings.HasPrefix(bare, w):
			pre = append(pre, it)
		case strings.Contains(l, w):
			in = append(in, it)
		}
	}
	return append(pre, in...)
}
