package complete

import (
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Slot is a string being typed as a column's value: status = 'ne|.
type Slot struct {
	Table  *db.Table
	Column string
	Typed  string // what is typed inside the quotes so far
}

// ValueSlot finds the column whose value the cursor at pos is typing: a
// string left open after =, <>, != or IN ( …, the column a name in the
// statement's tables, bare or after an alias.
func ValueSlot(c *db.Catalog, d sqltext.Dialect, stmt string, pos int) (Slot, bool) {
	if c == nil {
		return Slot{}, false
	}
	pos = max(0, min(pos, len(stmt)))
	var toks []sqltext.Token
	for _, t := range sqltext.Lex(stmt[:pos], d) {
		if t.Kind != sqltext.Space && t.Kind != sqltext.Comment {
			toks = append(toks, t)
		}
	}
	n := len(toks)
	if n < 3 {
		return Slot{}, false
	}
	open := toks[n-1]
	if open.Kind != sqltext.String || !strings.HasPrefix(open.Text, "'") || closed(open.Text) {
		return Slot{}, false
	}
	typed := open.Text[1:]
	i := n - 2
	// IN ('a', 'b', '|: back over the list to the IN.
	for i >= 1 && toks[i].Text == "," && toks[i-1].Kind == sqltext.String {
		i -= 2
	}
	if i < 0 {
		return Slot{}, false
	}
	if toks[i].Text == "(" && i >= 1 && toks[i-1].Is("IN") {
		i -= 2
	} else {
		op := toks[i].Text
		if i >= 1 && toks[i-1].Kind == sqltext.Punct && (toks[i-1].Text == "<" || toks[i-1].Text == "!") && op == "=" || op == ">" && i >= 1 && toks[i-1].Text == "<" {
			i-- // <>, !=
		} else if op != "=" {
			return Slot{}, false
		}
		i--
	}
	if i < 0 || toks[i].Kind != sqltext.Word && toks[i].Kind != sqltext.Quoted {
		return Slot{}, false
	}
	col, alias := sqltext.Ident(toks[i]), ""
	if i >= 2 && toks[i-1].Text == "." {
		alias = sqltext.Ident(toks[i-2])
	}
	for _, r := range Refs(c, d, stmt) {
		if alias != "" && !strings.EqualFold(r.Alias, alias) && !strings.EqualFold(r.Table.Name, alias) {
			continue
		}
		for _, cl := range r.Table.Columns {
			if strings.EqualFold(cl.Name, col) {
				return Slot{Table: r.Table, Column: cl.Name, Typed: strings.ReplaceAll(typed, "''", "'")}, true
			}
		}
	}
	return Slot{}, false
}

// closed reports whether a '…' string token ends with its own quote.
func closed(s string) bool {
	if len(s) < 2 {
		return false
	}
	body := strings.ReplaceAll(s[1:], "''", "")
	return strings.HasSuffix(body, "'")
}

// ValueItems are values to finish the string with, each closing it.
func ValueItems(values []string, typed string) []Item {
	var out []Item
	for _, v := range values {
		if typed != "" && !strings.HasPrefix(strings.ToLower(v), strings.ToLower(typed)) {
			continue
		}
		out = append(out, Item{Label: v, Insert: strings.ReplaceAll(v, "'", "''") + "'", Detail: "value", Kind: Keyword})
	}
	return out
}
