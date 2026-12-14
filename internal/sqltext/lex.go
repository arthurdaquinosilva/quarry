// Package sqltext reads SQL as text, without a database: it splits a script
// into statements, finds the one under the cursor, and says what a
// statement does (returns rows, writes, or destroys data) so quarry can ask
// before running it.
//
// It is a lexer, not a parser: it knows where strings, quoted names,
// comments and dollar-quoted bodies begin and end, in each dialect's
// spelling, which is all that splitting and classifying need. Input is
// hostile text and must never make it panic: see the fuzz tests.
package sqltext

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Dialect is the SQL spelling to read: quoting and comments differ.
type Dialect int

const (
	Postgres Dialect = iota
	MySQL
	SQLite
)

// Kind is what a token is.
type Kind int

const (
	Space   Kind = iota
	Comment      // -- line, /* block */, # line in MySQL
	Word         // a keyword or bare name
	Quoted       // "name", `name`, [name]: a quoted identifier
	String       // 'text', E'text', $tag$text$tag$, and "text" in MySQL
	Number
	Param // $1, ?, :name, @var
	Punct // one character: ; , ( ) . and operators
)

// Token is a piece of SQL text: Text is src[Pos:Pos+len(Text)].
type Token struct {
	Kind Kind
	Text string
	Pos  int
}

// Upper is the token's text in upper case, for comparing keywords.
func (t Token) Upper() string { return strings.ToUpper(t.Text) }

// Is reports whether t is the keyword kw (given in upper case).
func (t Token) Is(kw string) bool { return t.Kind == Word && strings.EqualFold(t.Text, kw) }

// Lex splits src into tokens covering it completely, in order. Unclosed
// strings, names and comments run to the end of src.
func Lex(src string, d Dialect) []Token {
	var out []Token
	for i := 0; i < len(src); {
		k, n := next(src[i:], d)
		if n <= 0 { // never stall on input next does not understand
			_, n = utf8.DecodeRuneInString(src[i:])
			k = Punct
		}
		out = append(out, Token{Kind: k, Text: src[i : i+n], Pos: i})
		i += n
	}
	return out
}

// next returns the kind and byte length of the token at the start of s.
func next(s string, d Dialect) (Kind, int) {
	c := s[0]
	switch {
	case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
		n := 1
		for n < len(s) && strings.IndexByte(" \t\n\r\f\v", s[n]) >= 0 {
			n++
		}
		return Space, n
	case strings.HasPrefix(s, "--") || (c == '#' && d == MySQL):
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			return Comment, i
		}
		return Comment, len(s)
	case strings.HasPrefix(s, "/*"):
		return Comment, blockComment(s, d == Postgres)
	case c == '\'':
		return String, quoted(s, '\'', d == MySQL)
	case (c == 'E' || c == 'e') && d == Postgres && len(s) > 1 && s[1] == '\'':
		return String, 1 + quoted(s[1:], '\'', true)
	case (c == 'X' || c == 'x' || c == 'B' || c == 'b' || c == 'N' || c == 'n') && len(s) > 1 && s[1] == '\'':
		return String, 1 + quoted(s[1:], '\'', d == MySQL)
	case c == '"':
		if d == MySQL {
			return String, quoted(s, '"', true)
		}
		return Quoted, quoted(s, '"', false)
	case c == '`' && d != Postgres:
		return Quoted, quoted(s, '`', false)
	case c == '[' && d == SQLite:
		if i := strings.IndexByte(s, ']'); i >= 0 {
			return Quoted, i + 1
		}
		return Quoted, len(s)
	case c == '$' && d == Postgres:
		if n := dollar(s); n > 0 {
			return String, n
		}
		n := 1
		for n < len(s) && s[n] >= '0' && s[n] <= '9' {
			n++
		}
		return Param, n
	case c == '?':
		n := 1
		for n < len(s) && s[n] >= '0' && s[n] <= '9' {
			n++
		}
		return Param, n
	case c == ':' && strings.HasPrefix(s, "::"):
		return Punct, 2 // a cast: the name after it is a type, not a :name
	case (c == ':' || c == '@') && len(s) > 1 && isWordStart(s[1:]):
		return Param, 1 + wordLen(s[1:])
	case c >= '0' && c <= '9' || (c == '.' && len(s) > 1 && s[1] >= '0' && s[1] <= '9'):
		return Number, number(s)
	case isWordStart(s):
		return Word, wordLen(s)
	}
	_, n := utf8.DecodeRuneInString(s)
	return Punct, n
}

// quoted is the length of the quoted text at the start of s, opened by q
// and closed by q; a doubled q stands for itself, and with backslash a
// backslash escapes the next byte.
func quoted(s string, q byte, backslash bool) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if backslash {
				i++
			}
		case q:
			if i+1 < len(s) && s[i+1] == q {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(s)
}

// blockComment is the length of the /* comment */ at the start of s.
// PostgreSQL nests them; the others end at the first */.
func blockComment(s string, nest bool) int {
	depth := 0
	for i := 0; i+1 < len(s); i++ {
		switch {
		case s[i] == '/' && s[i+1] == '*':
			if depth == 0 || nest {
				depth++
			}
			i++
		case s[i] == '*' && s[i+1] == '/':
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// dollar is the length of a $tag$…$tag$ string at the start of s, or 0
// when s does not start with a dollar quote.
func dollar(s string) int {
	end := strings.IndexByte(s[1:], '$')
	if end < 0 {
		return 0
	}
	tag := s[:end+2]
	for _, r := range tag[1 : len(tag)-1] {
		if !(r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return 0
		}
	}
	if len(tag) > 2 && tag[1] >= '0' && tag[1] <= '9' {
		return 0 // $1$ is not a tag
	}
	if i := strings.Index(s[len(tag):], tag); i >= 0 {
		return len(tag) + i + len(tag)
	}
	return len(s)
}

func number(s string) int {
	n := 0
	for n < len(s) && (s[n] >= '0' && s[n] <= '9' || s[n] == '.' || s[n] == '_') {
		n++
	}
	if n < len(s) && (s[n] == 'e' || s[n] == 'E') {
		m := n + 1
		if m < len(s) && (s[m] == '+' || s[m] == '-') {
			m++
		}
		if m < len(s) && s[m] >= '0' && s[m] <= '9' {
			n = m
			for n < len(s) && s[n] >= '0' && s[n] <= '9' {
				n++
			}
		}
	}
	return n
}

func isWordStart(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return r == '_' || unicode.IsLetter(r)
}

func wordLen(s string) int {
	n := 0
	for n < len(s) {
		r, w := utf8.DecodeRuneInString(s[n:])
		if !(r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			break
		}
		n += w
	}
	return n
}

// Ident returns the name a Word or Quoted token stands for: quotes removed
// and doubled quotes undone.
func Ident(t Token) string {
	s := t.Text
	if t.Kind != Quoted || len(s) < 2 {
		return s
	}
	switch q := s[0]; q {
	case '"', '`':
		body := s[1:]
		if strings.HasSuffix(body, string(q)) {
			body = body[:len(body)-1]
		}
		return strings.ReplaceAll(body, string(q)+string(q), string(q))
	case '[':
		return strings.TrimSuffix(s[1:], "]")
	}
	return s
}
