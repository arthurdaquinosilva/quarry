package measure

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

func open(t *testing.T, url string, ro bool) *db.DB {
	t.Helper()
	tg, err := conn.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(context.Background(), tg, db.Options{Password: conn.Password(url), ReadOnly: ro})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func exec(t *testing.T, d *db.DB, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := d.Pool().Exec(q); err != nil {
			t.Fatalf("%.80s: %v", q, err)
		}
	}
}

var quick = Options{Budget: 200 * time.Millisecond, Runs: 3}

// suite measures against the tables each database's test made: mz_t has
// 50,000 rows, kind 'common' but for 5 'ra”re\' ones, and n = i.
func suite(t *testing.T, w, d *db.DB, slow string) {
	ctx := context.Background()
	cat, err := d.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run := func(q string, o Options) (*Result, error) { return Run(ctx, s, cat, d.Dialect, q, o) }

	r, err := run("select * from mz_t where kind = 'other' order by n;", quick)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Cases) != 3 || r.Cases[0].Rows != 0 || r.Cases[1].Kind != "common" || r.Cases[1].Rows != 49995 || r.Cases[2].Kind != "rare" || r.Cases[2].Rows != 5 {
		t.Fatalf("cases %+v\n%v", r.Cases, r.Caveats)
	}
	if c := r.Cases[2]; c.Values[0] != `ra're\` || c.Share > 0.001 || c.Share <= 0 {
		t.Errorf("rare %+v", c)
	}
	if c := r.Cases[1]; c.Median() <= 0 || c.PerCore() <= 0 || len(c.Took) < 3 || d.Dialect != sqltext.SQLite && c.Read < 49995 {
		t.Errorf("common %+v", c)
	}
	if r, err = run("select * from mz_t where kind = 'common' and n = 7", quick); err != nil || len(r.Cases) != 2 && len(r.Cases) != 1 {
		t.Errorf("two columns: %v %+v", err, r)
	}
	if r, err = run("select * from mz_t where kind = 'common' limit 5", quick); err != nil || len(r.Cases) != 2 || r.Cases[0].Same != "common" || r.Cases[0].Name() != "as written, common" {
		t.Errorf("already common: %v %+v", err, r)
	}
	if r, err = run("select * from mz_t where id = 5", quick); err != nil || len(r.Cases) != 1 || !strings.Contains(strings.Join(r.Caveats, " "), "at most one row") || r.Verdict != check.Good {
		t.Errorf("unique: %v %+v", err, r)
	}
	if r, err = run("select count(*) from mz_t", quick); err != nil || len(r.Cases) != 1 {
		t.Errorf("no value: %v %+v", err, r)
	}
	// A run is stopped at the limit, and the session still works.
	if r, err = run(slow, Options{Limit: 150 * time.Millisecond, Runs: 3}); err != nil || !r.Cases[0].TimedOut || r.Verdict != check.Bad {
		t.Errorf("slow: %v %+v", err, r)
	}
	// Cancelling stops it all, and is not a time limit.
	go func() { time.Sleep(300 * time.Millisecond); s.Cancel(ctx) }()
	if r, err = run(slow, quick); err == nil {
		t.Errorf("cancelled: %+v", r)
	}
	if _, err = run("select * from mz_t where id = 5", quick); err != nil {
		t.Errorf("after: %v", err)
	}
	for _, q := range []string{"delete from mz_t", "insert into mz_t select * from mz_t", "create table x (a int)", "select 1; delete from mz_t",
		"with d as (delete from mz_t returning *) select * from d", "nonsense"} {
		if _, err := run(q, quick); err == nil {
			t.Errorf("ran %s", q)
		}
	}
	var n int
	if err := w.Pool().QueryRow("select count(*) from mz_t").Scan(&n); err != nil || n != 50000 {
		t.Errorf("%d rows, %v", n, err)
	}
}

func TestSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	os.WriteFile(path, nil, 0o600)
	d := open(t, "sqlite:"+path, false)
	exec(t, d, "create table mz_t (id integer primary key, kind text not null, n int not null, pad text)",
		`with recursive s(i) as (select 1 union all select i+1 from s where i < 50000) insert into mz_t select i, case when i % 10000 = 0 then 'ra''re\' else 'common' end, i, 'x' from s`)
	suite(t, d, d, "with recursive s(i) as (select 1 union all select i+1 from s where i < 2000000000) select count(*) from s")
}

func TestLivePostgres(t *testing.T) {
	url := os.Getenv("QUARRY_PG")
	if url == "" {
		t.Skip("QUARRY_PG not set")
	}
	w := open(t, url, false)
	drop := []string{"drop table if exists mz_t", "drop function if exists mz_f()", "drop sequence if exists mz_s"}
	exec(t, w, drop...)
	defer exec(t, w, drop...)
	exec(t, w, "create table mz_t (id bigint primary key, kind text not null, n int not null, pad text)",
		`insert into mz_t select i, case when i % 10000 = 0 then 'ra''re\' else 'common' end, i, 'x' from generate_series(1, 50000) i`,
		"create sequence mz_s", "create function mz_f() returns int language sql as 'select 1'", "analyze mz_t")
	slow := "select count(*) from generate_series(1, 2000000000) i"
	suite(t, w, w, slow)
	suite(t, w, open(t, url, true), slow)

	ctx := context.Background()
	cat, _ := w.Catalog(ctx)
	s, err := w.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{"select nextval('mz_s')", "select mz_f()", "select pg_sleep(0)", "select * from mz_t where id = 1 for update",
		"select pg_catalog . pg_terminate_backend(0)", `select "pg_sleep"(0)`} {
		if _, err := Run(ctx, s, cat, w.Dialect, q, quick); err == nil {
			t.Errorf("ran %s", q)
		}
	}
	if _, err := Run(ctx, s, cat, w.Dialect, "select random(), now()", quick); err != nil {
		t.Error(err)
	}
	// In the user's transaction: their work and settings stay.
	for _, q := range []string{"begin", "update mz_t set pad = 'mine' where id = 1"} {
		if res, err := s.Run(ctx, q); err != nil {
			t.Fatal(err)
		} else {
			res.Close()
		}
	}
	if r, err := Run(ctx, s, cat, w.Dialect, "select * from mz_t where pad = 'mine'", quick); err != nil || r.Cases[0].Rows != 1 {
		t.Errorf("in a transaction: %v %+v", err, r)
	}
	if s.TxState() != db.TxOpen {
		t.Errorf("the transaction is %v", s.TxState())
	}
	if res, err := s.Run(ctx, "update mz_t set pad = 'again' where id = 1"); err != nil {
		t.Errorf("read-only stayed on: %v", err)
	} else {
		res.Close()
	}
	s.Rollback(ctx)
}

func TestLiveMySQL(t *testing.T) {
	url := os.Getenv("QUARRY_MYSQL")
	if url == "" {
		t.Skip("QUARRY_MYSQL not set")
	}
	w := open(t, url, false)
	drop := "drop table if exists mz_t"
	exec(t, w, drop)
	defer exec(t, w, drop)
	dg := "(select 0 d union all select 1 union all select 2 union all select 3 union all select 4 union all select 5 union all select 6 union all select 7 union all select 8 union all select 9)"
	exec(t, w, "create table mz_t (id bigint primary key, kind varchar(20) not null, n int not null, pad text)",
		`insert into mz_t select i, if(i % 10000 = 0, 'ra''re\\', 'common'), i, 'x' from (select 1 + a.d + 10*b.d + 100*c.d + 1000*e.d + 10000*f.d as i from `+
			dg+" a, "+dg+" b, "+dg+" c, "+dg+" e, "+dg+" f) n where i <= 50000")
	slow := "select count(*) from mz_t a join mz_t b on a.pad = b.pad join mz_t c on b.pad = c.pad"
	suite(t, w, w, slow)
	suite(t, w, open(t, url, true), slow)
	ctx := context.Background()
	s, err := w.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cat, _ := w.Catalog(ctx)
	for _, q := range []string{"select sleep(0)", "select * from mz_t for share", "select * from mz_t lock in share mode", "select id into @x from mz_t limit 1", "select get_lock('a', 0)"} {
		if _, err := Run(ctx, s, cat, w.Dialect, q, quick); err == nil {
			t.Errorf("ran %s", q)
		}
	}
	// The limit is taken off again.
	if _, err := Run(ctx, s, cat, w.Dialect, "select 1", quick); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Run(ctx, "select @@session.max_execution_time"); err != nil {
		t.Error(err)
	} else {
		for !res.Done() {
			<-res.Changed()
		}
		if row, err := res.Row(0); err != nil || row[0].Text != "0" {
			t.Errorf("limit left at %v %v", row, err)
		}
	}
}

func TestSpots(t *testing.T) {
	col := func(n, typ string) db.Column { return db.Column{Name: n, Type: typ} }
	o := &db.Table{Name: "orders", Kind: "table", Columns: []db.Column{{Name: "id", Type: "int", PK: true}, col("status", "text"), col("total", "double")}}
	c := &db.Table{Name: "customers", Kind: "table", Columns: []db.Column{{Name: "id", Type: "int", PK: true}, col("country", "text")}}
	cat := &db.Catalog{Current: "main", Schemas: []*db.Schema{{Name: "main", Tables: []*db.Table{c, o}}}}
	for q, want := range map[string]string{
		"select * from orders where status = 'a''b'":                                    "orders.status=a'b",
		"select * from orders o where o.status = 'a' and o.id = 5":                      "o.status=a o.id=5",
		"select * from orders where 'a' = status":                                       "orders.status=a",
		"select * from orders where status = 'a' or status = 'b'":                       "orders.status=a",
		"select * from orders o join customers c on c.id = 3 where country = 'BR'":      "c.id=3 c.country=BR",
		"select * from orders o, customers c where id = 3":                              "", // whose?
		"select status = 'a' from orders":                                               "",
		"select * from orders where lower(status) = 'a'":                                "",
		"select * from orders where id + id = 5":                                        "",
		"select * from orders where id = 5 + 1":                                         "",
		"select * from orders where total = 5":                                          "",
		"select case when status = 'a' then 1 end from orders":                          "",
		"select * from orders where id in (select id from customers where country='x')": "customers.country=x",
	} {
		var got []string
		for _, s := range spots(cat, sqltext.Postgres, q) {
			got = append(got, s.alias+"."+s.column+"="+s.given)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
	q := "select * from orders where status = 'a' and id = 5 limit 1"
	if got := put(q, spots(cat, sqltext.Postgres, q), []string{"'zz'", "'7'"}); got != "select * from orders where status = 'zz' and id = '7' limit 1" {
		t.Error(got)
	}
}

func TestJudge(t *testing.T) {
	ms := func(v ...int) (out []time.Duration) {
		for _, x := range v {
			out = append(out, time.Duration(x)*time.Millisecond)
		}
		return
	}
	for name, c := range map[string]struct {
		cases []Case
		want  check.Level
		head  string
	}{
		"quick":  {[]Case{{Kind: "as written", Took: ms(2, 2, 2)}}, check.Good, "Takes 2.0 ms."},
		"slow":   {[]Case{{Kind: "as written", Took: ms(200, 200, 200)}}, check.Warn, "Takes 200 ms."},
		"bad":    {[]Case{{Kind: "as written", Took: ms(2000, 2000)}}, check.Bad, "Takes 2 s."},
		"spread": {[]Case{{Kind: "common", Took: ms(1, 1, 1)}, {Kind: "rare", Took: ms(50, 50, 50)}}, check.Warn, "Takes 1.0 ms with a common value, and 50 ms with a rare value."},
		"limit":  {[]Case{{Kind: "common", Took: ms(1)}, {Kind: "rare", TimedOut: true}}, check.Bad, "Stopped after 10 s with a rare value."},
	} {
		r := &Result{Cases: c.cases, Limit: 10 * time.Second}
		r.judge(sqltext.Postgres)
		if r.Verdict != c.want || r.Headline != c.head {
			t.Errorf("%s: %v %q", name, r.Verdict, r.Headline)
		}
	}
	par := &plan.Plan{Nodes: []*plan.Node{{Loops: 1}, {Parallel: true, Loops: 3}}}
	if c := (Case{Took: ms(10, 10, 10), Plan: par}); Number(c.PerCore()) != "33" || Number(c.Cores(100)) != "3.0" {
		t.Errorf("in parallel: %v %v", c.PerCore(), c.Cores(100))
	}
	if c := (Case{Took: ms(10, 10, 10)}); Number(c.PerCore()) != "100" || Number(c.Cores(100)) != "1.0" {
		t.Errorf("%v %v", c.PerCore(), c.Cores(100))
	}
}

// TestLiveBigTables samples a table as if it were too big to count.
func TestLiveBigTables(t *testing.T) {
	for _, env := range []string{"QUARRY_PG", "QUARRY_MYSQL"} {
		url := os.Getenv(env)
		if url == "" {
			continue
		}
		w := open(t, url, false)
		exec(t, w, "drop table if exists mz_big", "create table mz_big (id bigint primary key, kind varchar(20) not null)")
		defer exec(t, w, "drop table mz_big")
		exec(t, w, "insert into mz_big values (1, 'a')")
		for range 18 { // 262,144 rows
			exec(t, w, "insert into mz_big select id + (select max(id) from (select id from mz_big) x), case when id % 100 = 0 then 'b' else 'a' end from mz_big")
		}
		ctx := context.Background()
		cat, err := w.Catalog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s, err := w.Session(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		tb := *cat.Table("", "mz_big")
		tb.Rows = 60_000_000
		if w.Dialect == sqltext.Postgres {
			tb.Rows = 262_144 * 200 // a page in a hundred or so
		}
		e, err := s.Extremes(ctx, &tb, []string{"kind"}, 10*time.Second)
		if err != nil || !e.Sampled || e.Common == nil || e.Common.Texts[0] != "a" || e.Rare.Texts[0] != "b" || e.Of > 100_000 || e.Of == 0 {
			t.Errorf("%s: %v %+v", env, err, e)
		}
		tb.Rows = 262_144
		if e, err = s.Extremes(ctx, &tb, []string{"kind"}, 10*time.Second); err != nil || !e.Sampled && e.Of != 262_144 || e.Rare.Texts[0] != "b" { // a busy server may take too long to count it whole
			t.Errorf("%s whole: %v %+v", env, err, e)
		}
	}
}
