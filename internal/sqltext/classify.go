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
		// WITH x AS (DELETE … RETURNING *) SELECT … writes too, though its
		// outer statement reads.
		for _, part := range cteWrites(stmt, d) {
			info.Writes = true
			if dg := danger(part[0].Upper(), part, d); dg != "" && info.Danger == "" {
				info.Danger = dg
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

// cteWrites finds the writes inside a WITH's parentheses, AS (DELETE …):
// each one's own tokens, those in deeper parentheses left out.
func cteWrites(stmt string, d Dialect) [][]Token {
	var toks []Token
	for _, t := range Lex(stmt, d) {
		if t.Kind != Space && t.Kind != Comment {
			toks = append(toks, t)
		}
	}
	var out [][]Token
	for i := 1; i+1 < len(toks); i++ {
		if toks[i].Text != "(" || !toks[i-1].Is("AS") && !toks[i-1].Is("MATERIALIZED") {
			continue
		}
		if t := toks[i+1]; !t.Is("INSERT") && !t.Is("UPDATE") && !t.Is("DELETE") && !t.Is("MERGE") {
			continue
		}
		var part []Token
		depth := 0
		for _, t := range toks[i+1:] {
			if t.Text == ")" {
				if depth == 0 {
					break
				}
				depth--
				continue
			}
			if t.Text == "(" {
				depth++
				continue
			}
			if depth == 0 {
				part = append(part, t)
			}
		}
		out = append(out, part)
	}
	return out
}

// WriteVerb is the word of what stmt does to rows, past a WITH: INSERT,
// UPDATE, DELETE, MERGE or REPLACE; "" when its outer statement reads.
func WriteVerb(stmt string, d Dialect) string {
	for i, t := range significant(stmt, d) {
		switch u := t.Upper(); u {
		case "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE":
			if t.Kind == Word {
				return u
			}
		default:
			if i == 0 && u != "WITH" {
				return ""
			}
		}
		if t.Is("SELECT") {
			return ""
		}
	}
	return ""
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

// significant is stmt's tokens at parenthesis depth 0, spaces and
// comments left out.
func significant(stmt string, d Dialect) []Token {
	var out []Token
	depth := 0
	for _, t := range Lex(stmt, d) {
		switch {
		case t.Kind == Space || t.Kind == Comment:
			continue
		case t.Text == "(":
			depth++
		case t.Text == ")":
			depth--
		case depth == 0:
			out = append(out, t)
		}
	}
	return out
}

// HasWord says whether stmt holds the keyword w outside parentheses.
func HasWord(stmt, w string, d Dialect) bool {
	for _, t := range significant(stmt, d) {
		if t.Is(w) {
			return true
		}
	}
	return false
}

// Target is the table a write names, as written ("shop"."orders",
// orders): after UPDATE, DELETE FROM, INSERT INTO, REPLACE INTO or MERGE
// INTO, past a WITH. Empty when there is none.
func Target(stmt string, d Dialect) string {
	toks := significant(stmt, d)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		var skip []string
		switch {
		case t.Is("UPDATE"):
			skip = []string{"ONLY"}
		case t.Is("DELETE"):
			skip = []string{"FROM", "ONLY"}
		case t.Is("INSERT"), t.Is("REPLACE"), t.Is("MERGE"):
			skip = []string{"IGNORE", "INTO", "OR", "ROLLBACK", "ABORT", "FAIL", "REPLACE"}
		default:
			continue
		}
		j := i + 1
		for j < len(toks) && toks[j].Kind == Word && contains(skip, toks[j]) {
			j++
		}
		var b strings.Builder
		for j < len(toks) && (toks[j].Kind == Word || toks[j].Kind == Quoted) {
			b.WriteString(toks[j].Text)
			if j+2 < len(toks) && toks[j+1].Text == "." {
				b.WriteString(".")
				j += 2
				continue
			}
			break
		}
		return b.String()
	}
	return ""
}

func contains(words []string, t Token) bool {
	for _, w := range words {
		if t.Is(w) {
			return true
		}
	}
	return false
}
