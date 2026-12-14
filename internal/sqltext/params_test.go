package sqltext

import (
	"slices"
	"testing"
)

func TestParams(t *testing.T) {
	for _, c := range []struct {
		d    Dialect
		in   string
		want []string
	}{
		{Postgres, "select * from t where id = :id and a = $1 or b = :id and x::text = '?' and j ? 'k'", []string{":id", "$1"}},
		{MySQL, "select * from t where a = ? and b = ? and c = @v", []string{"?1", "?2"}},
		{SQLite, "select ?1, :n, ? -- :c\n", []string{"?1", ":n"}},
		{Postgres, "select 1", nil},
	} {
		if got := Params(c.in, c.d); !slices.Equal(got, c.want) {
			t.Errorf("%v %q: %q", c.d, c.in, got)
		}
	}
}

func TestBind(t *testing.T) {
	got := Bind("select * from t where a = :a and b = ? and c = ? and d = :a and s = ':a'", MySQL,
		map[string]string{":a": Literal("it's", MySQL), "?1": Literal("42", MySQL), "?2": Literal("null", MySQL)})
	if want := "select * from t where a = 'it''s' and b = 42 and c = NULL and d = 'it''s' and s = ':a'"; got != want {
		t.Errorf("got %s", got)
	}
	for in, want := range map[string]string{"1.5": "1.5", "-3": "(-3)", "'x'": "'x'", "x": "'x'", "": "''", "0x10": "'0x10'", "NaN": "'NaN'", "'a'b'": "'''a''b'''", "TRUE": "TRUE", " 7 ": "7"} {
		if got := Literal(in, Postgres); got != want {
			t.Errorf("Literal(%q) = %s, want %s", in, got, want)
		}
	}
	if got := Literal(`a\' or 1=1`, MySQL); got != `'a\\'' or 1=1'` {
		t.Errorf("MySQL backslash: %s", got)
	}
}

// A bound value is always one literal: what was typed cannot end the
// statement or add to it.
func FuzzLiteral(f *testing.F) {
	f.Add("x'; drop table t; --")
	f.Add("'a'")
	f.Fuzz(func(t *testing.T, s string) {
		for _, d := range []Dialect{Postgres, MySQL, SQLite} {
			var toks []Token
			for _, tk := range Lex(Literal(s, d), d) {
				if tk.Kind != Space {
					toks = append(toks, tk)
				}
			}
			if len(toks) == 4 && toks[0].Text == "(" && (toks[1].Text == "-" || toks[1].Text == "+") && toks[2].Kind == Number && toks[3].Text == ")" {
				continue
			}
			if len(toks) != 1 || toks[0].Kind != String && toks[0].Kind != Number && !toks[0].Is("NULL") && !toks[0].Is("TRUE") && !toks[0].Is("FALSE") {
				t.Fatalf("%v: %q became %q", d, s, Literal(s, d))
			}
		}
	})
}
