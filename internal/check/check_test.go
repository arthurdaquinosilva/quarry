package check

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/demo"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

func open(t testing.TB, url string) (*db.DB, *db.Session) {
	t.Helper()
	tg, err := conn.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(context.Background(), tg, db.Options{Password: conn.Password(url)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	s, err := d.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return d, s
}

func dump(r *Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s reads=%v returns=%v\n", r.Verdict, r.Headline, r.Reads, r.Returns)
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "  [%d] %s: %s (%s)\n      %s\n      FIX %s\n", f.Level, f.Topic, f.Title, f.Growth, strings.Join(f.Text, "\n      "), f.Fix)
	}
	return b.String() + "  ~ " + strings.Join(r.Caveats, "\n  ~ ")
}

type kase struct {
	stmt    string
	verdict Level
	want    []string // in the report
	not     []string // not in it
}

func judgeAll(t *testing.T, d *db.DB, s *db.Session, cases []kase) {
	t.Helper()
	cat, err := d.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		r, err := Run(context.Background(), s, cat, d.Dialect, c.stmt)
		if err != nil {
			t.Errorf("%s: %v", c.stmt, err)
			continue
		}
		text := dump(r)
		if r.Verdict != c.verdict {
			t.Errorf("%s: verdict %d, want %d\n%s", c.stmt, r.Verdict, c.verdict, text)
		}
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: lacks %q\n%s", c.stmt, w, text)
			}
		}
		for _, w := range c.not {
			if strings.Contains(text, w) {
				t.Errorf("%s: has %q\n%s", c.stmt, w, text)
			}
		}
	}
}

func TestSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.db")
	if err := demo.Create(path); err != nil {
		t.Fatal(err)
	}
	d, s := open(t, "sqlite:"+path)
	judgeAll(t, d, s, []kase{
		{"select * from orders where id = 42", Good, []string{"Finds one row of orders by its primary key", Flat}, nil},
		{"select * from orders where id in (1, 2, 3)", Good, []string{"Finds rows of orders"}, []string{"one row"}},
		{"select * from orders where id > 5", Good, []string{"The plan does not say how many"}, []string{"one row"}},
		{"select * from customers where name = 'Ada'", Warn, []string{"Reads all 2,400 rows", "FIX CREATE INDEX customers_name ON customers (name);"}, nil},
		{"select * from customers c where c.country = 'BR' order by c.created_at desc limit 20", Warn,
			[]string{"FIX CREATE INDEX customers_country_created_at ON customers (country, created_at);"}, nil},
		{"select * from customers limit 10", Good, []string{"until the LIMIT is met"}, nil},
		{"select * from customers", Warn, []string{"No LIMIT"}, nil},
		{"select count(*) from orders", Warn, []string{"To answer a total"}, []string{"No LIMIT"}},
		{"select c.name, (select count(*) from reviews r where r.customer_id = c.id) from customers c where c.id = 1", Warn,
			[]string{product, "FIX CREATE INDEX reviews_customer_id ON reviews (customer_id);"}, nil},
		{"select * from customers where id in (select customer_id from reviews where rating = 1)", Warn, []string{"ON reviews (rating)"}, []string{product}},
		{"select * from customer_totals where id = 3", Good, nil, []string{"customer_totals"}},
		{"select * from customers where name like '%a%'", Warn, []string{"can match anywhere"}, []string{"CREATE INDEX"}},
		{"delete from customers where id = 1", Warn, []string{"Each row deleted reads all of reviews", "Deletes the rows of orders"}, nil},
		{"update customers set name = 'x'", Warn, []string{"Has no WHERE: updates every row of customers"}, nil},
		{"insert into reviews (product_id, customer_id, rating, created_at) values (1, 1, 5, 'x')", Good, []string{"updates an index"}, nil},
		{"select 1", Good, []string{"Reads no tables"}, nil},
		{"select * from customers order by id limit 20 offset 5000", Warn, []string{"throws away 5,000 rows"}, nil},
	})
	if _, err := Run(context.Background(), s, &db.Catalog{}, d.Dialect, "create table x (a int)"); err == nil || !strings.Contains(err.Error(), "cannot be checked") {
		t.Errorf("create table: %v", err)
	}
}

func exec(t *testing.T, d *db.DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := d.Pool().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func TestLivePostgres(t *testing.T) {
	url := os.Getenv("QUARRY_PG")
	if url == "" {
		t.Skip("QUARRY_PG not set")
	}
	root, _ := open(t, url)
	exec(t, root, "drop schema if exists chk cascade", "create schema chk",
		"create table chk.customers (id bigint primary key, email text not null unique, name varchar(80) not null, country text not null)",
		"create table chk.orders (id bigint primary key, customer_id bigint not null references chk.customers (id) on delete cascade, status text not null, placed_at timestamptz not null, note text)",
		"create table chk.reviews (id bigint primary key, customer_id bigint not null references chk.customers (id), body text)",
		"create table chk.tags (id int primary key, name text)",
		"create table chk.fresh (id int primary key, name text)",
		"insert into chk.customers select i, 'u' || i || '@x.y', 'Name ' || i, (array['BR','US','DE','FR'])[1 + i % 4] from generate_series(1, 20000) i",
		"insert into chk.orders select i, 1 + i % 20000, (array['new','paid','done'])[1 + i % 3], timestamptz '2024-01-01' + i * interval '1 minute' from generate_series(1, 100000) i",
		"insert into chk.reviews select i, 1 + i % 20000, 'ok' from generate_series(1, 30000) i",
		"insert into chk.tags select i, 't' || i from generate_series(1, 20) i",
		"insert into chk.fresh values (1, 'x')",
		"create index orders_customer on chk.orders (customer_id)",
		"create index orders_new on chk.orders (placed_at) where status = 'new'",
		"create function chk.f() returns trigger language plpgsql as $$ begin return new; end $$",
		"create trigger on_order before update on chk.orders for each row execute function chk.f()",
		"analyze chk.customers", "analyze chk.orders", "analyze chk.reviews", "analyze chk.tags")
	defer exec(t, root, "drop schema chk cascade")
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	d, s := open(t, url+sep+"search_path=chk")
	judgeAll(t, d, s, []kase{
		{"select * from orders where id = 42", Good, []string{"Finds one row of orders by orders_pkey"}, nil},
		{"select * from customers where name = 'Ada'", Warn, []string{"Reads all 20,000 rows", "FIX CREATE INDEX ON customers (name);"}, nil},
		{"select * from customers where lower(email) = 'a'", Warn, []string{"FIX CREATE INDEX ON customers (lower(email));"}, nil},
		{"select * from customers where id::text = '5'", Warn, []string{"id is cast to text"}, []string{"CREATE INDEX"}},
		{"select * from customers where name = 'x' or country = 'BR'", Warn, []string{"has an OR"}, []string{"CREATE INDEX"}},
		// Small tables: the index that exists takes over, the one missing is missed.
		{"select * from tags where id = 3", Good, []string{"tags_pkey"}, []string{"FIX CREATE"}},
		{"select * from tags where name = 'x'", Warn, []string{"Quick at 20 rows", "FIX CREATE INDEX ON tags (name);", "The tables here are small"}, nil},
		{"select * from fresh where id = 1", Good, []string{"no statistics for fresh"}, nil},
		{"select * from orders where status = 'paid' order by placed_at desc limit 20", Warn,
			[]string{"FIX CREATE INDEX ON orders (status, placed_at);"}, nil}, // orders_new is partial: no use here
		{"select c.name, o.id from customers c join orders o on o.customer_id = c.id where c.email = 'u5@x.y'", Good, []string{"orders_customer"}, nil},
		{"select * from customers where email = 'x' and id in (select customer_id from orders where id = 4)", Good, nil, nil},
		{"select c.id, (select count(*) from reviews r where r.customer_id = c.id) from customers c limit 10", Warn,
			[]string{"about 10 times", "FIX CREATE INDEX ON reviews (customer_id);"}, nil},
		{"select * from customers c cross join orders o", Bad, []string{"Pairs every row with every row"}, nil},
		{"select * from orders order by id limit 20 offset 50000", Warn, []string{"throws away 50,000 rows"}, nil},
		{"delete from customers where id = 5", Warn, []string{"Each row deleted reads all of reviews", "FIX CREATE INDEX ON reviews (customer_id);", "Deletes the rows of orders"}, nil},
		{"delete from orders", Warn, []string{"Has no WHERE: deletes every row of orders"}, nil},
		{"update orders set note = 'x' where id = 5", Good, []string{"Fires on_order", "ROW EXCLUSIVE"}, nil},
		{"with d as (delete from orders where id = 1 returning *) select * from d", Good, []string{"Writes inside its WITH"}, nil},
		{"insert into tags values (99, 'x')", Good, []string{"Inserts about 1 row of tags"}, nil},
		{"select id from orders where id = 5 for update", Good, []string{"Locks the rows it returns"}, nil},
	})
	var n int
	if d.Pool().QueryRow("select (select count(*) from customers) + (select count(*) from orders) + (select count(*) from tags)").Scan(&n); n != 120020 {
		t.Errorf("a check wrote: %d rows", n)
	}

	// In the user's transaction: what it did stays, the setting does not
	// leak, and a failed check does not spoil it.
	ctx := context.Background()
	cat, _ := d.Catalog(ctx)
	for _, q := range []string{"begin", "insert into tags values (100, 'mine')"} {
		if _, err := s.Run(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Run(ctx, s, cat, sqltext.Postgres, "select nope from tags"); err == nil {
		t.Error("checked a missing column")
	}
	if _, err := Run(ctx, s, cat, sqltext.Postgres, "select * from tags"); err != nil {
		t.Error(err)
	}
	if s.TxState() != db.TxOpen {
		t.Fatalf("transaction: %v", s.TxState())
	}
	p, err := s.Explain(ctx, "select * from tags where name = 'mine'")
	if err != nil || !strings.Contains(p.Root.Op, "Seq Scan") || p.Root.Rows != 1 || p.Root.Cost > 1e6 {
		t.Errorf("after the check: %v %+v", err, p)
	}
	if err := s.Rollback(ctx); err != nil {
		t.Error(err)
	}
}

func TestLiveMySQL(t *testing.T) {
	url := os.Getenv("QUARRY_MYSQL")
	if url == "" {
		t.Skip("QUARRY_MYSQL not set")
	}
	root, _ := open(t, url)
	exec(t, root, "drop database if exists chktest", "create database chktest")
	defer exec(t, root, "drop database chktest")
	d, s := open(t, url[:strings.LastIndex(url, "/")]+"/chktest")
	digits := "(select 0 d union all select 1 union all select 2 union all select 3 union all select 4 union all select 5 union all select 6 union all select 7 union all select 8 union all select 9)"
	nums := func(n int) string {
		return fmt.Sprintf("(select 1 + a.d + 10*b.d + 100*c.d + 1000*e.d + 10000*f.d as i from %[1]s a, %[1]s b, %[1]s c, %[1]s e, %[1]s f) n where i <= %[2]d", digits, n)
	}
	exec(t, d,
		"create table customers (id bigint primary key, email varchar(120) not null unique, name varchar(80) not null, country char(2) not null)",
		"create table orders (id bigint primary key, customer_id bigint not null, status varchar(20) not null, placed_at datetime not null, note text, constraint orders_customer foreign key (customer_id) references customers (id) on delete cascade)",
		"create table reviews (id bigint primary key, customer_id bigint not null, body text)",
		"insert into customers select i, concat('u', i, '@x.y'), concat('Name ', i), elt(1 + i % 4, 'BR', 'US', 'DE', 'FR') from "+nums(20000),
		"insert into orders select i, 1 + i % 20000, elt(1 + i % 3, 'new', 'paid', 'done'), '2024-01-01' + interval i minute, null from "+nums(60000),
		"insert into reviews select i, 1 + i % 20000, 'ok' from "+nums(30000),
		"create trigger on_order before update on orders for each row set new.note = 'x'")
	for _, tb := range []string{"customers", "orders", "reviews"} {
		if rows, err := d.Pool().Query("analyze table " + tb); err == nil {
			rows.Close()
		}
	}
	judgeAll(t, d, s, []kase{
		{"select * from orders o where o.id = 42", Good, []string{"Finds one row of orders by PRIMARY"}, nil},
		{"select * from customers where name = 'Ada'", Warn, []string{"FIX CREATE INDEX customers_name ON customers (name);", "assumes a fixed share"}, nil},
		{"select * from customers where lower(email) = 'a'", Warn, []string{"ON customers ((lower(email)));"}, []string{"100%"}},
		{"select * from orders where status = 'paid' order by placed_at desc limit 20", Warn,
			[]string{"FIX CREATE INDEX orders_status_placed_at ON orders (status, placed_at);"}, nil},
		{"select count(*) from orders", Warn, []string{"To answer a total"}, []string{"Reads no tables"}},
		{"select * from orders order by id limit 50000, 20", Warn, []string{"throws away 50,000 rows"}, nil},
		{"select c.id, (select count(*) from reviews r where r.customer_id = c.id) from customers c limit 5", Warn, // 150,000 rows read: far from Bad, as InnoDB's sampled row counts can be double
			[]string{"FIX CREATE INDEX reviews_customer_id ON reviews (customer_id);"}, nil},
		{"update orders set status = 'paid' where id = 5", Good, []string{"Fires on_order", "InnoDB locks"}, []string{"Locks every row"}},
		{"update orders set note = 'x' where status = 'done'", Warn, []string{"Locks every row of orders", "FIX CREATE INDEX orders_status ON orders (status);"}, nil},
		{"delete from customers where id = 5", Good, []string{"Deletes the rows of orders that reference it too"}, nil},
		{"delete o from orders o where o.id = 5", Good, []string{"of orders"}, nil},
		{"insert into reviews values (99999, 1, 'a')", Good, []string{"Inserts rows of reviews"}, nil},
	})
	// ctrl+x on an UPDATE names its table, which the tree format does not.
	if p, err := s.Explain(context.Background(), "update orders set note = 'x' where status = 'done'"); err != nil || p.Root.Relation != "orders" {
		t.Errorf("explain update: %v %+v", err, p)
	}
	var n int
	if d.Pool().QueryRow("select (select count(*) from customers) + (select count(*) from orders) + (select count(*) from reviews)").Scan(&n); n != 110000 {
		t.Errorf("a check wrote: %d rows", n)
	}
}

func TestConds(t *testing.T) {
	tb := &db.Table{Name: "orders", Columns: []db.Column{{Name: "id", Type: "bigint"}, {Name: "email", Type: "character varying(80)"}, {Name: "at", Type: "timestamptz"}, {Name: "country", Type: "char(2)"}}}
	for in, want := range map[string]string{
		"(o.id = 5)":                                    "id:0",
		"(c.id = o.id)":                                 "id:0 join",
		"(5 < o.id)":                                    "id:1",
		"((o.email)::text = 'x'::text)":                 "email:0",
		"((o.id)::text = '5'::text)":                    "id:2",
		"(lower((o.email)::text) = 'x'::text)":          "email:2",
		"((o.id = 1) AND (o.at >= now()))":              "id:0 at:1",
		"o.at between '1' and '2' and id in (1, 2)":     "at:1 id:0",
		"((o.email)::text ~~ 'a%'::text)":               "email:1",
		"((o.email)::text ~~ '%a'::text)":               "email:3",
		"((o.email)::text !~~ 'a%'::text)":              "email:3",
		"(o.country <> 'BR'::bpchar)":                   "country:4",
		"(o.id IS NOT NULL)":                            "id:4",
		"(x.id = 5)":                                    "",
		"((o.id = 1) OR (o.at = now()))":                "or",
		"(o.id = ANY ('{1,2}'::bigint[]))":              "id:0",
		"date_trunc('day'::text, o.at) = '2024-01-01'":  "at:2",
		"(((o.id = 1)) AND ((x.id = 1) OR (x.id = 2)))": "id:0 or",
	} {
		cs, or := conds(in, sqltext.Postgres, tb, "o")
		var got []string
		for _, c := range cs {
			g := fmt.Sprintf("%s:%d", c.col, c.kind)
			if c.join {
				g += " join"
			}
			got = append(got, g)
		}
		if or {
			got = append(got, "or")
		}
		if g := strings.Join(got, " "); g != want {
			t.Errorf("%s: %q, want %q", in, g, want)
		}
	}
}

func FuzzReadStatement(f *testing.F) {
	tb := &db.Table{Name: "t", Columns: []db.Column{{Name: "a", Type: "int"}, {Name: "b", Type: "text"}}}
	cat := &db.Catalog{Schemas: []*db.Schema{{Name: "", Tables: []*db.Table{tb}}}}
	for _, s := range []string{"select * from t x where x.a = 1 and lower(b) like 'a%' order by a desc, b limit 5, 10",
		"with c as (select a from t where b = 'x') select (select 1 from t where a = c.a) from c", "((((", "))a = 1", "delete from t where a::text in (1", "update t set a = 1, b = 2 where a between 1 and 2 or b = 'x'"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, d := range []sqltext.Dialect{sqltext.Postgres, sqltext.MySQL, sqltext.SQLite} {
			c := readClauses(s, d)
			conds(s, d, tb, "x")
			tokenConds(c.where, tb, "x", 0)
			sortKeys(s, d, tb, "x")
			Judge(cat, d, s, &db.CheckFacts{})
		}
	})
}
