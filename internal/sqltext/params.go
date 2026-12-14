package sqltext

import (
	"fmt"
	"strconv"
	"strings"
)

// Params lists the placeholders in stmt that need a value, in order and
// once each: :name, $1 on PostgreSQL, and ? elsewhere, each ? its own
// (named ?1, ?2…). MySQL's @variables are the server's, not quarry's;
// PostgreSQL's ? is a jsonb operator.
func Params(stmt string, d Dialect) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range paramTokens(stmt, d) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// paramTokens names each placeholder token in stmt, in order: "" for a
// Param token that is not one.
func paramTokens(stmt string, d Dialect) []string {
	var out []string
	n := 0
	for _, t := range Lex(stmt, d) {
		if t.Kind != Param {
			continue
		}
		out = append(out, paramName(t.Text, d, &n))
	}
	var names []string
	for _, s := range out {
		if s != "" {
			names = append(names, s)
		}
	}
	return names
}

func paramName(text string, d Dialect, n *int) string {
	switch {
	case strings.HasPrefix(text, "@"):
		return ""
	case text == "?":
		if d == Postgres {
			return ""
		}
		*n++
		return fmt.Sprintf("?%d", *n)
	case strings.HasPrefix(text, "?"): // ?1, SQLite's numbered form
		if d == Postgres {
			return ""
		}
		return text
	case text == "$":
		return ""
	}
	return text
}

// Bind puts values in place of stmt's placeholders, each a literal from
// Literal; placeholders without a value stay as they are.
func Bind(stmt string, d Dialect, values map[string]string) string {
	var b strings.Builder
	n := 0
	for _, t := range Lex(stmt, d) {
		if t.Kind == Param {
			if v, ok := values[paramName(t.Text, d, &n)]; ok {
				b.WriteString(v)
				continue
			}
		}
		b.WriteString(t.Text)
	}
	return b.String()
}

// Literal turns what was typed for a parameter into SQL: a number stays a
// number, null is NULL, true and false are booleans, a string already in
// single quotes is kept when it is exactly one, and anything else becomes
// a quoted string. MySQL reads a backslash in a string as an escape, so
// there it is doubled.
func Literal(typed string, d Dialect) string {
	s := strings.TrimSpace(typed)
	switch {
	case strings.EqualFold(s, "null"):
		return "NULL"
	case strings.EqualFold(s, "true"), strings.EqualFold(s, "false"):
		return strings.ToUpper(s)
	case s != "" && isNumber(s):
		if s[0] == '-' || s[0] == '+' {
			return "(" + s + ")" // 1 - -3 must not become 1 --3, a comment
		}
		return s
	case len(s) >= 2 && s[0] == '\'':
		if t := Lex(s, d); len(t) == 1 && t[0].Kind == String && t[0].Text == s {
			return s
		}
	}
	if d == MySQL {
		typed = strings.ReplaceAll(typed, `\`, `\\`)
	}
	return "'" + strings.ReplaceAll(typed, "'", "''") + "'"
}

func isNumber(s string) bool {
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		return true
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return !strings.ContainsAny(s, "xXpPnNiI_") // not 0x1p3, NaN, Inf, 1_000
	}
	return false
}
