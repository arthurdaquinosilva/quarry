package checkrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

func TestRead(t *testing.T) {
	src := "-- name: One :one\n-- quarry: param id = 5\nselect * from t where id = :id;\n\n" +
		"/* quarry: allow nightly */\nselect 1; -- quarry: allow\nselect '-- quarry: allow no';\nselect /* quarry: nope x */ 2"
	got := Read("a.sql", src, sqltext.Postgres)
	if len(got) != 4 {
		t.Fatalf("%d statements", len(got))
	}
	if a := got[0]; a.Name != "One" || a.Line != 3 || a.Set["id"] != "5" || a.Err != nil {
		t.Errorf("%+v", a)
	}
	if b := got[1]; b.Allow != "nightly" || b.Line != 6 || b.Name != "" {
		t.Errorf("%+v", b)
	}
	if c := got[2]; c.Err == nil || c.Allow != "" || !strings.Contains(c.Err.Error(), "needs a reason") {
		t.Errorf("%+v", c)
	}
	if e := got[3]; e.Err == nil || !strings.Contains(e.Err.Error(), "nope is not known") {
		t.Errorf("%+v", e)
	}
	if s, err := got[0].bind(sqltext.Postgres, map[string]string{"id": "9"}); err != nil || s != "select * from t where id = 5" {
		t.Errorf("%q %v", s, err)
	}
	it := Item{Stmt: "select ? + ?"}
	if s, err := it.bind(sqltext.MySQL, map[string]string{"1": "a"}); err == nil || !strings.Contains(err.Error(), "?2") {
		t.Errorf("%q %v", s, err)
	}
}

func TestExit(t *testing.T) {
	good, bad := &check.Report{}, &check.Report{Verdict: check.Bad}
	for i, c := range []struct {
		rs   []Result
		want int
	}{
		{nil, ExitError}, // nothing checked is not a pass
		{[]Result{{Skipped: "CREATE"}}, ExitError},
		{[]Result{{Report: good}}, ExitOK},
		{[]Result{{Report: good}, {Report: bad, Fails: true}}, ExitRisky},
		{[]Result{{Report: bad}}, ExitOK}, // allowed
		{[]Result{{Report: bad, Fails: true}, {Err: errors.New("x")}}, ExitError},
	} {
		if got := Tally(c.rs).Exit(); got != c.want {
			t.Errorf("%d: exit %d, want %d", i, got, c.want)
		}
	}
}

// TestGitHubCannotBeInjected checks that a file, or an error quoting one,
// cannot write a workflow command of its own.
func TestGitHubCannotBeInjected(t *testing.T) {
	var b bytes.Buffer
	GitHub(&b, []Result{{Item: Item{File: "a,line=9::x\n::error::y.sql", Line: 2}, Err: errors.New("bad\n::set-output name=x::y 100%")}})
	if s := b.String(); strings.Count(s, "\n") != 1 || !strings.HasPrefix(s, "::error file=a%2Cline=9%3A%3Ax") || !strings.Contains(s, "100%25") {
		t.Errorf("%q", s)
	}
}

func live(t *testing.T, env, src string, want map[string]check.Level) {
	url := os.Getenv(env)
	if url == "" {
		t.Skip(env + " not set")
	}
	open := func(ro bool) *db.DB {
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
	w := open(false)
	drop := func() {
		w.Pool().Exec("drop table if exists cr_orders")
		w.Pool().Exec("drop table if exists cr_customers")
	}
	drop()
	defer drop()
	for _, q := range []string{"create table cr_customers (id bigint primary key, email varchar(80) not null unique)",
		"create table cr_orders (id bigint primary key, customer_id bigint not null references cr_customers (id), status varchar(20) not null)",
		"create index cr_orders_customer on cr_orders (customer_id)", "insert into cr_customers values (1, 'a')"} {
		if _, err := w.Pool().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	d := open(true)
	rs, err := Run(context.Background(), d, Read("q.sql", src, d.Dialect), Options{FailOn: check.Warn})
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	Text(&text, rs)
	if len(rs) != len(want) {
		t.Errorf("%d results, want %d", len(rs), len(want))
	}
	for _, r := range rs {
		if r.Report == nil || r.Report.Verdict != want[r.Name] {
			t.Errorf("%s: %v, want %d\n%s", r.Name, r.Err, want[r.Name], text.String())
		}
	}
	var n int
	if w.Pool().QueryRow("select count(*) from cr_customers").Scan(&n); n != 1 {
		t.Errorf("a checked write ran: %d rows", n)
	}
}

const liveSrc = `
-- name: get
select * from cr_orders where id = 5;
-- name: status
select * from cr_orders where status = 'x';
-- name: join
select o.id from cr_customers c join cr_orders o on o.customer_id = c.id where c.email = 'x';
-- name: joinhit
select o.id from cr_customers c join cr_orders o on o.customer_id = c.id where c.email = 'a';
-- name: insert
insert into cr_customers values (2, 'b');
-- name: update
update cr_customers set email = 'z' where id = 1;
-- name: delete
delete from cr_customers where id = 1;
-- name: lock
select id from cr_orders where id = 5 for update;
`

var liveWant = map[string]check.Level{"get": check.Good, "status": check.Warn, "join": check.Good, "joinhit": check.Good, "insert": check.Good,
	"update": check.Good, "delete": check.Good, "lock": check.Good}

// The tables are empty, as a CI job's are after its migrations, and the
// connection read-only.
func TestLivePostgres(t *testing.T) { live(t, "QUARRY_PG", liveSrc, liveWant) }
func TestLiveMySQL(t *testing.T) {
	want := maps.Clone(liveWant)
	want["join"] = check.Warn // it stops planning at the missing customer, so orders is not judged
	live(t, "QUARRY_MYSQL", liveSrc, want)
}

func TestJSON(t *testing.T) {
	var b bytes.Buffer
	r := &check.Report{Verdict: check.Warn, Headline: "x", Reads: -1, Returns: 3, Findings: []check.Finding{{Level: check.Warn, Title: "t", Fix: "f"}}}
	if err := JSON(&b, []Result{{Item: Item{File: "a", Line: 1, Stmt: "select '<'"}, Report: r, Fails: true}}); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	st := got["statements"].([]any)[0].(map[string]any)
	if _, has := st["reads"]; has || st["returns"] != 3.0 || st["verdict"] != "risky" || got["risky"] != 1.0 || st["statement"] != "select '<'" {
		t.Errorf("%s", b.String())
	}
	b.Reset()
	JSON(&b, nil)
	if !strings.Contains(b.String(), `"statements": []`) {
		t.Errorf("%s", b.String())
	}
}

func FuzzRead(f *testing.F) {
	f.Add("-- quarry: param a = 1\nselect :a; /* quarry: allow x */ select ?")
	f.Add("--quarry:param =\n;select $1")
	f.Fuzz(func(t *testing.T, s string) {
		for _, d := range []sqltext.Dialect{sqltext.Postgres, sqltext.MySQL, sqltext.SQLite} {
			for _, it := range Read("f", s, d) {
				if it.Line < 1 || it.Line > strings.Count(s, "\n")+1 {
					t.Fatalf("line %d of %q", it.Line, s)
				}
				it.bind(d, nil)
				var b bytes.Buffer
				GitHub(&b, []Result{{Item: it, Err: fmt.Errorf("%s", s)}})
				if strings.Count(b.String(), "\n") != 1 {
					t.Fatalf("%q", b.String())
				}
			}
		}
	})
}
