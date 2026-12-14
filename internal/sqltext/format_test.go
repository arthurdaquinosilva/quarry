package sqltext

import (
	"strings"
	"testing"
)

func TestFormat(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"select c.name, count(*) as n from orders o join customers c on c.id = o.customer_id where o.status = 'paid' and o.total >= 10 group by c.name order by 2 desc limit 10;",
			"SELECT c.name, count(*) AS n\nFROM orders o\nJOIN customers c ON c.id = o.customer_id\nWHERE o.status = 'paid'\n  AND o.total >= 10\nGROUP BY c.name\nORDER BY 2 DESC\nLIMIT 10;"},
		{"SELECT *   FROM t WHERE id IN (select id from u where x between 1 and 2)",
			"SELECT *\nFROM t\nWHERE id IN (\n    SELECT id\n    FROM u\n    WHERE x BETWEEN 1 AND 2\n)"},
		{"update orders set status='paid', note = null where id = -1 returning id",
			"UPDATE orders\nSET status = 'paid', note = NULL\nWHERE id = -1\nRETURNING id"},
		{"insert into t(a,b) values (1, 'x'), (2, 'y') on conflict (a) do update set b = excluded.b",
			"INSERT INTO t (a, b)\nVALUES (1, 'x'), (2, 'y')\nON CONFLICT (a) DO UPDATE SET b = excluded.b"},
		{"select left(name, 3), replace(x, 'a', 'b'), x::text, a->>'k' from t left outer join u using (id)",
			"SELECT left(name, 3), replace(x, 'a', 'b'), x::text, a ->> 'k'\nFROM t\nLEFT OUTER JOIN u USING (id)"},
		{"with recent as (select * from orders where placed_at > now() - interval '7 days') select count(*) from recent",
			"WITH recent AS (\n    SELECT *\n    FROM orders\n    WHERE placed_at > now() - INTERVAL '7 days'\n)\nSELECT count(*)\nFROM recent"},
		{"select 1 -- one\n, 2 from t", "SELECT 1 -- one\n, 2\nFROM t"},
		{"select a from t union all select a from u", "SELECT a\nFROM t\nUNION ALL\nSELECT a\nFROM u"},
		{"delete from t where a = 1 or b = 2", "DELETE FROM t\nWHERE a = 1\n  OR b = 2"},
		{"select customer_id, sum(total) as revenue, count(*) as orders, max(placed_at) as last_order, min(placed_at) as first from orders",
			"SELECT\n    customer_id,\n    sum(total) AS revenue,\n    count(*) AS orders,\n    max(placed_at) AS last_order,\n    min(placed_at) AS first\nFROM orders"},
	} {
		got := Format(c.in, Postgres)
		if got != c.want {
			t.Errorf("%s\n got:\n%s\nwant:\n%s", c.in, got, c.want)
		}
		if again := Format(got, Postgres); again != got {
			t.Errorf("not stable:\n%s\nthen:\n%s", got, again)
		}
	}
}

// sameTokens says whether a and b hold the same tokens, keywords' case and
// a comment's trailing space aside: formatting must change nothing else.
func sameTokens(a, b string, d Dialect) bool {
	texts := func(s string) string {
		var out []string
		for _, t := range Lex(s, d) {
			switch t.Kind {
			case Space:
			case Comment:
				out = append(out, strings.TrimRight(t.Text, " \t\r\n"))
			default:
				out = append(out, strings.ToUpper(t.Text))
			}
		}
		return strings.Join(out, "\x00")
	}
	return texts(a) == texts(b)
}

func FuzzFormat(f *testing.F) {
	f.Add("select a, b from t where x = 1 and y in (select 1) order by 1")
	f.Add("insert into t values ($1, :name, ?) -- c\n")
	f.Add("select 'it''s', \"Q\"\"x\", $$a$$ from (select 1) s /* c */ join u on true")
	f.Fuzz(func(t *testing.T, s string) {
		for _, d := range []Dialect{Postgres, MySQL, SQLite} {
			out := Format(s, d)
			if !sameTokens(s, out, d) {
				t.Fatalf("%v changed the tokens:\n%q\n%q", d, s, out)
			}
		}
	})
}
