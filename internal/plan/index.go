package plan

import (
	"fmt"
	"sort"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// IndexColumns picks the columns a filter compares, to index them: those
// compared for equality first, as an index's leading columns must be,
// then one compared by range, which can only come last. It gives up (nil)
// on an OR, which one index does not serve, and on a filter it cannot
// read.
func IndexColumns(filter string) []string {
	toks := significant(sqltext.Lex(filter, sqltext.Postgres))
	var eq, rng []string
	seen := map[string]bool{}
	for i, t := range toks {
		if t.Is("OR") {
			return nil
		}
		if t.Kind != sqltext.Word && t.Kind != sqltext.Quoted || i+1 >= len(toks) {
			continue
		}
		if i > 0 && toks[i-1].Text == "::" || sqltext.IsKeyword(t) {
			continue
		}
		if i+2 < len(toks) && toks[i+1].Text == "." { // alias.column: the column follows
			continue
		}
		op := toks[i+1].Text
		if i+2 < len(toks) && len(op) == 1 && (strings.Contains("<>!", op) && (toks[i+2].Text == "=" || toks[i+2].Text == ">") || op == "~" && toks[i+2].Text == "~") {
			op += toks[i+2].Text // >=, <=, <>
		}
		name := sqltext.Ident(t)
		if name == "" || seen[name] {
			continue
		}
		switch {
		case op == "=" || toks[i+1].Is("IS") || toks[i+1].Is("IN"):
			eq = append(eq, name)
		case op == "<" || op == ">" || op == "<=" || op == ">=" || toks[i+1].Is("BETWEEN") || op == "~~":
			rng = append(rng, name)
		default:
			continue
		}
		seen[name] = true
	}
	cols := eq
	if len(rng) > 0 {
		cols = append(cols, rng[0])
	}
	if len(cols) > 3 {
		cols = cols[:3]
	}
	return cols
}

func significant(toks []sqltext.Token) []sqltext.Token {
	out := toks[:0:0]
	for _, t := range toks {
		if t.Kind != sqltext.Space && t.Kind != sqltext.Comment {
			out = append(out, t)
		}
	}
	return out
}

// CreateIndex is the statement for an index on table's cols.
func CreateIndex(table string, cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = quoteIdent(c)
	}
	return "CREATE INDEX ON " + table + " (" + strings.Join(q, ", ") + ");"
}

func quoteIdent(s string) string {
	plain := s != ""
	for i, r := range s {
		if !(r >= 'a' && r <= 'z' || r == '_' || i > 0 && r >= '0' && r <= '9') {
			plain = false
		}
	}
	if plain && !sqltext.Keywords[strings.ToUpper(s)] {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// Compare says how after differs from before, the same statement planned
// again: the time, and each table read another way. "" when before did
// not run.
func Compare(before, after *Plan) string {
	if !before.Analyzed || !after.Analyzed || before.Execution <= 0 || after.Execution <= 0 {
		return ""
	}
	b, a := before.Execution, after.Execution
	var msg string
	switch r := b / a; {
	case r >= 1.2:
		msg = fmt.Sprintf("Last time %s, now %s: %s faster.", Ms(b), Ms(a), times(r))
	case r <= 1/1.2:
		msg = fmt.Sprintf("Last time %s, now %s: %s slower.", Ms(b), Ms(a), times(1/r))
	default:
		msg = fmt.Sprintf("Last time %s, now %s: about the same.", Ms(b), Ms(a))
	}
	scans := func(p *Plan) map[string]string {
		m := map[string]string{}
		for _, n := range p.Nodes {
			if n.Relation != "" && m[n.Relation] == "" {
				m[n.Relation] = n.Op
			}
		}
		return m
	}
	was, now := scans(before), scans(after)
	var rels []string
	for r := range now {
		if was[r] != "" && was[r] != now[r] {
			rels = append(rels, r)
		}
	}
	sort.Strings(rels)
	for _, r := range rels {
		msg += fmt.Sprintf(" %s: %s → %s.", r, was[r], now[r])
	}
	return msg
}

func times(r float64) string {
	if r >= 10 {
		return fmt.Sprintf("%.0f×", r)
	}
	return fmt.Sprintf("%.1f×", r)
}
