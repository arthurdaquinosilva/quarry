package sqltext

import "strings"

// Info is what a statement does, as far as its words tell.
type Info struct {
	Verb    string // the leading keyword, upper case: SELECT, UPDATE, CREATE…
	Returns bool   // it returns rows: run it as a query, not an exec
	Writes  bool   // it changes data or schema: refused in read-only mode
	// Danger, when set, says why the statement needs a confirmation: it
	// drops or empties something, or changes every row of a table.
	Danger string
}

// verbs that only read.
var reads = map[string]bool{
	"SELECT": true, "VALUES": true, "TABLE": true, "SHOW": true, "EXPLAIN": true, "DESCRIBE": true,
	"DESC": true, "WITH": true, "PRAGMA": true,
}

// verbs that neither read rows nor write: session and transaction control.
var control = map[string]bool{
	"BEGIN": true, "START": true, "COMMIT": true, "ROLLBACK": true, "END": true, "SAVEPOINT": true,
	"RELEASE": true, "SET": true, "RESET": true, "USE": true, "DISCARD": true, "LISTEN": true,
	"UNLISTEN": true, "DEALLOCATE": true, "PREPARE": true,
}

// Classify reads a single statement.
func Classify(stmt string, d Dialect) Info {
	var words []Token // significant tokens at parenthesis depth 0
	depth := 0
	returning := false
	for _, t := range Lex(stmt, d) {
		switch t.Kind {
		case Space, Comment:
			continue
		case Punct:
			switch t.Text {
			case "(":
				depth++
			case ")":
				depth = max(0, depth-1)
			}
		}
		if t.Is("RETURNING") {
			returning = true
		}
		if depth == 0 {
			words = append(words, t)
		}
	}
	var info Info
	if len(words) == 0 {
		return info
	}
	info.Verb = words[0].Upper()
	if words[0].Kind != Word {
		info.Verb = ""
	}
	has := func(kw string) bool {
		for _, w := range words[1:] {
			if w.Is(kw) {
				return true
			}
		}
		return false
	}
	switch v := info.Verb; {
	case v == "WITH":
		// WITH … SELECT reads; WITH … DELETE/UPDATE/INSERT writes.
		info.Returns = true
		for _, kw := range []string{"INSERT", "UPDATE", "DELETE", "MERGE"} {
			if has(kw) {
				info.Writes = true
				info.Returns = returning
				info.Danger = danger(kw, words, d)
			}
		}
	case v == "SELECT":
		info.Returns = true
		// SELECT … INTO new_table creates a table in PostgreSQL;
		// SELECT … INTO @var only sets variables in MySQL.
		if d == Postgres && has("INTO") {
			info.Writes = true
		}
	case v == "PRAGMA":
		// PRAGMA name = value changes settings; PRAGMA name(…) and PRAGMA
		// name only read.
		info.Returns = true
		for _, w := range words {
			if w.Text == "=" {
				info.Returns, info.Writes = false, true
			}
		}
	case v == "EXPLAIN":
		info.Returns = true
		// EXPLAIN ANALYZE runs the statement it explains.
		inner := explained(stmt, d)
		opts := strings.ToUpper(stmt[:len(stmt)-len(inner)])
		if strings.Contains(opts, "ANALYZE") || strings.Contains(opts, "ANALYSE") {
			in := Classify(inner, d)
			info.Writes = in.Writes
			info.Danger = in.Danger
		}
	case reads[v]:
		info.Returns = true
	case control[v]:
	case v == "":
		info.Writes = true // unknown: assume the worst
	default:
		info.Writes = true
		info.Returns = returning || v == "CALL" || v == "EXEC" || v == "EXECUTE"
		info.Danger = danger(v, words, d)
	}
	return info
}

// danger says why a statement led by verb needs confirming, or "".
func danger(verb string, words []Token, d Dialect) string {
	has := func(kw string) bool {
		for _, w := range words {
			if w.Is(kw) {
				return true
			}
		}
		return false
	}
	switch verb {
	case "DROP":
		what := "an object"
		if len(words) > 1 && words[1].Kind == Word {
			what = "a " + strings.ToLower(words[1].Text)
		}
		return "drops " + what + " and everything in it"
	case "TRUNCATE":
		return "deletes every row of the table"
	case "DELETE":
		if !has("WHERE") {
			return "has no WHERE: it deletes every row"
		}
	case "UPDATE":
		if !has("WHERE") {
			return "has no WHERE: it changes every row"
		}
	case "ALTER":
		if has("DROP") {
			return "drops part of a table"
		}
	}
	return ""
}

// explained is the statement after EXPLAIN and its options.
func explained(stmt string, d Dialect) string {
	toks := Lex(stmt, d)
	i := 0
	skip := func() {
		for i < len(toks) && (toks[i].Kind == Space || toks[i].Kind == Comment) {
			i++
		}
	}
	skip()
	i++ // EXPLAIN
	skip()
	if i < len(toks) && toks[i].Text == "(" { // EXPLAIN (ANALYZE, BUFFERS)
		for i < len(toks) && toks[i].Text != ")" {
			i++
		}
		i++
	}
	for {
		skip()
		if i < len(toks) && toks[i].Kind == Word && strings.Contains(" ANALYZE ANALYSE VERBOSE QUERY PLAN FORMAT=JSON FORMAT=TREE FORMAT ", " "+toks[i].Upper()+" ") {
			i++
			continue
		}
		break
	}
	if i >= len(toks) {
		return ""
	}
	return stmt[toks[i].Pos:]
}
