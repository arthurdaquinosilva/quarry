// Package checkrun judges the statements of SQL files, for quarry check:
// the same report as the Check view's, for a terminal or a CI job.
package checkrun

import (
	"fmt"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Item is a statement of a file, and what its comments say about it.
type Item struct {
	File  string
	Line  int    // of its first word, from 1
	Name  string // from a "-- name: ListOrders" comment, as sqlc writes; may be empty
	Stmt  string
	Allow string            // from "-- quarry: allow <reason>": why it may be risky
	Set   map[string]string // from "-- quarry: param name = value"
	Err   error             // a quarry comment that cannot be read
}

// Read splits src into statements. A comment belongs to the statement
// after it, or around it.
func Read(file, src string, d sqltext.Dialect) []Item {
	var out []Item
	toks := sqltext.Lex(src, d)
	from := 0
	for _, st := range sqltext.Split(src, d) {
		it := Item{File: file, Line: 1 + strings.Count(src[:st.Start], "\n"), Stmt: st.Text, Set: map[string]string{}}
		for _, t := range toks {
			if t.Kind == sqltext.Comment && t.Pos >= from && t.Pos < st.End {
				it.comment(t.Text)
			}
		}
		from = st.Stop
		out = append(out, it)
	}
	return out
}

func (it *Item) comment(text string) {
	if strings.HasPrefix(text, "/*") {
		text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
	} else {
		text = strings.TrimLeft(text, "-#")
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "name:"); ok && it.Name == "" {
			if f := strings.Fields(v); len(f) > 0 {
				it.Name = f[0]
			}
			continue
		}
		v, ok := strings.CutPrefix(line, "quarry:")
		if !ok {
			continue
		}
		word, rest, _ := strings.Cut(strings.TrimSpace(v), " ")
		rest = strings.TrimSpace(rest)
		switch word {
		case "allow":
			if rest == "" {
				it.Err = fmt.Errorf("-- quarry: allow needs a reason after it")
			}
			it.Allow = rest
		case "param":
			name, value, err := Param(rest)
			if err != nil {
				it.Err = fmt.Errorf("-- quarry: param: %w", err)
				continue
			}
			it.Set[name] = value
		default:
			it.Err = fmt.Errorf("-- quarry: %s is not known: it is allow <reason>, or param name = value", word)
		}
	}
}

// Param reads "name = value". The name may be written with its :, $ or ?.
func Param(s string) (name, value string, err error) {
	name, value, ok := strings.Cut(s, "=")
	name = strings.TrimLeft(strings.TrimSpace(name), ":$?")
	if !ok || name == "" || strings.ContainsAny(name, " \t") {
		return "", "", fmt.Errorf("%q is not name=value", s)
	}
	return name, strings.TrimSpace(value), nil
}

// bind puts the values in place of the statement's placeholders: its own
// comments' first, then params. It says which have none.
func (it *Item) bind(d sqltext.Dialect, params map[string]string) (string, error) {
	names := sqltext.Params(it.Stmt, d)
	values := map[string]string{}
	var missing []string
	for _, n := range names {
		key := strings.TrimLeft(n, ":$?")
		v, ok := it.Set[key]
		if !ok {
			v, ok = params[key]
		}
		if !ok {
			missing = append(missing, n)
			continue
		}
		values[n] = sqltext.Literal(v, d)
	}
	if len(missing) > 0 {
		key := strings.TrimLeft(missing[0], ":$?")
		return "", fmt.Errorf("no value for %s: give a typical one, with --param %s=… or a comment above the statement, -- quarry: param %s = …",
			strings.Join(missing, ", "), key, key)
	}
	return sqltext.Bind(it.Stmt, d, values), nil
}
