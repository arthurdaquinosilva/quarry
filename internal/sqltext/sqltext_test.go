package sqltext

import (
	"reflect"
	"strings"
	"testing"
)

func texts(ss []Stmt) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Text)
	}
	return out
}

func TestSplit(t *testing.T) {
	cases := []struct {
		name string
		d    Dialect
		src  string
		want []string
	}{
		{"simple", Postgres, "select 1; select 2", []string{"select 1", "select 2"}},
		{"trailing", Postgres, "select 1;\n\n", []string{"select 1"}},
		{"string", Postgres, "select ';'; select 'it''s;'", []string{"select ';'", "select 'it''s;'"}},
		{"quoted name", Postgres, `select ";" from t; x`, []string{`select ";" from t`, "x"}},
		{"line comment", Postgres, "select 1 -- ; not here\n; select 2", []string{"select 1", "select 2"}},
		{"block comment", Postgres, "select /* ; */ 1; /* only a comment */", []string{"select /* ; */ 1"}},
		{"nested comment", Postgres, "select /* a /* ; */ ; */ 1; select 2", []string{"select /* a /* ; */ ; */ 1", "select 2"}},
		{"dollar", Postgres, "create function f() returns int as $body$ select 1; $body$ language sql; select 2",
			[]string{"create function f() returns int as $body$ select 1; $body$ language sql", "select 2"}},
		{"dollar plain", Postgres, "do $$ begin perform 1; end $$; select 2", []string{"do $$ begin perform 1; end $$", "select 2"}},
		{"positional", Postgres, "select $1; select $2", []string{"select $1", "select $2"}},
		{"E string", Postgres, `select E'\';'; select 2`, []string{`select E'\';'`, "select 2"}},
		{"mysql backslash", MySQL, `select 'a\';'; select 2`, []string{`select 'a\';'`, "select 2"}},
		{"mysql hash", MySQL, "select 1 # ;\n; select 2", []string{"select 1", "select 2"}},
		{"mysql backtick", MySQL, "select `a;b` from t; select 2", []string{"select `a;b` from t", "select 2"}},
		{"mysql delimiter", MySQL, "DELIMITER $$\ncreate procedure p() begin select 1; select 2; end$$\nDELIMITER ;\nselect 3;",
			[]string{"create procedure p() begin select 1; select 2; end", "select 3"}},
		{"sqlite trigger", SQLite, "create trigger t after insert on a begin insert into b values(1); update c set x=1; end; select 1",
			[]string{"create trigger t after insert on a begin insert into b values(1); update c set x=1; end", "select 1"}},
		{"trigger with case", SQLite, "create trigger t after insert on a begin select case when 1 then 2 end; end; select 1",
			[]string{"create trigger t after insert on a begin select case when 1 then 2 end; end", "select 1"}},
		{"transaction begin", SQLite, "begin; insert into a values(1); commit;", []string{"begin", "insert into a values(1)", "commit"}},
		{"sqlite brackets", SQLite, "select [a;b] from t; select 2", []string{"select [a;b] from t", "select 2"}},
		{"unclosed", Postgres, "select 'abc; select 2", []string{"select 'abc; select 2"}},
		{"empty", Postgres, " ; ;; -- x", nil},
	}
	for _, c := range cases {
		if got := texts(Split(c.src, c.d)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Split(%q) = %q, want %q", c.name, c.src, got, c.want)
		}
	}
}

func TestAt(t *testing.T) {
	src := "select 1;\nselect 2;\n\n  select 3"
	for _, c := range []struct {
		pos  int
		want string
	}{
		{0, "select 1"},
		{5, "select 1"},
		{9, "select 1"}, // just after the semicolon, same line
		{10, "select 2"},
		{20, "select 2"}, // the blank line after select 2
		{21, "select 3"}, // the start of select 3's line
		{len(src), "select 3"},
	} {
		got, ok := At(src, c.pos, Postgres)
		if !ok || got.Text != c.want {
			t.Errorf("At(%d) = %q, want %q", c.pos, got.Text, c.want)
		}
	}
	if _, ok := At("  -- nothing", 0, Postgres); ok {
		t.Error("At found a statement in a comment")
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		d       Dialect
		sql     string
		returns bool
		writes  bool
		danger  bool
	}{
		{Postgres, "select * from t", true, false, false},
		{Postgres, "  -- hi\n(select 1) union (select 2)", false, true, false}, // unknown leading token: assume a write
		{Postgres, "with x as (select 1) select * from x", true, false, false},
		{Postgres, "with x as (delete from t returning *) select * from x", true, true, true}, // the DELETE is inside parentheses, and still runs
		{Postgres, "with x as materialized (update t set a = 1 where id in (select 1) returning *) select * from x", true, true, false},
		{Postgres, "with x as (select a as update from t) select * from x", true, false, false},
		{Postgres, "with x as (select 1) delete from t", false, true, true},
		{Postgres, "insert into t values (1)", false, true, false},
		{Postgres, "insert into t values (1) returning id", true, true, false},
		{Postgres, "update t set a = 1", false, true, true},
		{Postgres, "update t set a = 1 where id = 2", false, true, false},
		{Postgres, "update t set a = (select 1 where true)", false, true, true}, // the WHERE is in a subquery
		{Postgres, "delete from t", false, true, true},
		{Postgres, "DELETE FROM t WHERE id = 1", false, true, false},
		{Postgres, "drop table t", false, true, true},
		{Postgres, "truncate t", false, true, true},
		{Postgres, "alter table t drop column a", false, true, true},
		{Postgres, "alter table t add column a int", false, true, false},
		{Postgres, "select * into t2 from t", true, true, false},
		{MySQL, "select 1 into @x", true, false, false},
		{Postgres, "explain select 1", true, false, false},
		{Postgres, "explain analyze delete from t", true, true, true},
		{Postgres, "explain (analyze, buffers) update t set a=1 where b=2", true, true, false},
		{Postgres, "set search_path = x", false, false, false},
		{Postgres, "begin", false, false, false},
		{MySQL, "show tables", true, false, false},
		{SQLite, "pragma table_info(t)", true, false, false},
		{SQLite, "pragma foreign_keys = on", false, true, false},
		{Postgres, "call p()", true, true, false},
	}
	for _, c := range cases {
		i := Classify(c.sql, c.d)
		if i.Returns != c.returns || i.Writes != c.writes || (i.Danger != "") != c.danger {
			t.Errorf("Classify(%q) = %+v, want returns=%v writes=%v danger=%v", c.sql, i, c.returns, c.writes, c.danger)
		}
	}
}

func TestIdent(t *testing.T) {
	for src, want := range map[string]string{`"a""b"`: `a"b`, "`x`": "x", "[y z]": "y z", "plain": "plain"} {
		d := Postgres
		if src[0] == '`' {
			d = MySQL
		} else if src[0] == '[' {
			d = SQLite
		}
		if got := Ident(Lex(src, d)[0]); got != want {
			t.Errorf("Ident(%s) = %q, want %q", src, got, want)
		}
	}
}

// The tokens cover the input exactly, in order, for any input.
func FuzzLex(f *testing.F) {
	for _, s := range []string{"select 'a''b' from \"t\" -- c\n/* d /* e */ */ $x$y$x$ $1 ?2 :n @v 1.5e-3 `q` [r]", "E'\\'", "$", "/*", "'", "\xff\xfe"} {
		f.Add(s, 0)
	}
	f.Fuzz(func(t *testing.T, src string, d int) {
		dl := Dialect(((d % 3) + 3) % 3)
		var b strings.Builder
		pos := 0
		for _, tk := range Lex(src, dl) {
			if tk.Pos != pos || tk.Text == "" {
				t.Fatalf("token at %d, want %d: %q", tk.Pos, pos, tk.Text)
			}
			b.WriteString(tk.Text)
			pos += len(tk.Text)
		}
		if b.String() != src {
			t.Fatal("tokens do not rebuild the input")
		}
	})
}

// Statements are in order, inside the input, and At never panics.
func FuzzSplit(f *testing.F) {
	for _, s := range []string{"select 1; select 2", "DELIMITER //\nselect 1//\nDELIMITER ;\n", "create trigger x begin end; end;", "DELIMITER"} {
		f.Add(s, 1, 3)
	}
	f.Fuzz(func(t *testing.T, src string, d, pos int) {
		dl := Dialect(((d % 3) + 3) % 3)
		last := 0
		for _, s := range Split(src, dl) {
			if s.Start < last || s.End < s.Start || s.End > len(src) || s.Stop < s.End || s.Stop > len(src) || src[s.Start:s.End] != s.Text {
				t.Fatalf("bad statement %+v (last %d) in %q", s, last, src)
			}
			last = s.Stop
			Classify(s.Text, dl)
		}
		if len(src) > 0 {
			At(src, ((pos%len(src))+len(src))%len(src), dl)
		}
	})
}
func TestCastIsNotAParameter(t *testing.T) {
	var got []string
	for _, tk := range Lex(`select 'new'::shop.status, :name`, Postgres) {
		if tk.Kind != Space {
			got = append(got, tk.Text)
		}
	}
	if strings.Join(got, " ") != `select 'new' :: shop . status , :name` {
		t.Errorf("tokens: %q", got)
	}
}

func TestTarget(t *testing.T) {
	for in, want := range map[string]string{
		"update orders set a = 1":                                             "orders",
		"UPDATE ONLY shop.orders SET a = 1":                                   "shop.orders",
		`delete from "My Table" where x`:                                      `"My Table"`,
		"insert into order_items (a) values (1)":                              "order_items",
		"insert or replace into t values (1)":                                 "t",
		"with x as (select 1) update t set a = (select 1)":                    "t",
		"with x as (delete from a returning *) insert into b select * from x": "b",
		"select 1": "",
	} {
		if got := Target(in, Postgres); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	if !HasWord("delete from t returning id", "RETURNING", Postgres) || HasWord("delete from t where id in (select returning from x)", "RETURNING", Postgres) {
		t.Error("HasWord")
	}
}
