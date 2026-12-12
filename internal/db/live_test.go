package db

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/demo"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/quarry/internal/tunnel"
	"github.com/arthurdaquinosilva/quarry/internal/tunnel/sshtest"
)

// Tests against real servers run when QUARRY_PG and QUARRY_MYSQL name
// them (make live starts both in Docker):
//
//	QUARRY_PG=postgres://postgres:quarry-test@localhost:55432/postgres
//	QUARRY_MYSQL=mysql://root:quarry-test@localhost:53306/shop
func liveDB(t *testing.T, env string) *DB {
	url := os.Getenv(env)
	if url == "" {
		t.Skipf("set %s to test against a real server", env)
	}
	tg, err := conn.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var d *DB
	for i := 0; ; i++ { // a container just started may not answer yet
		d, err = Open(ctx, tg, Options{Password: conn.Password(url)})
		if err == nil || i == 30 {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(err2s(err), conn.Password(url)) {
		t.Fatal("password in error")
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func err2s(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// loadShop creates the demo schema in a fresh schema (PostgreSQL) or the
// connection's database (MySQL).
func loadShop(t *testing.T, d *DB) string {
	ctx := context.Background()
	schema := "public"
	ddl := demo.SchemaFor(d.Dialect)
	if d.Dialect == sqltext.Postgres {
		schema = "quarry_test"
		for _, q := range []string{"drop schema if exists quarry_test cascade", "create schema quarry_test", "set search_path = quarry_test"} {
			if _, err := d.pool.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		ddl = "set search_path = quarry_test;\n" + ddl
	} else {
		schema = d.Target.Database
		for _, tb := range []string{"customer_totals"} {
			d.pool.ExecContext(ctx, "drop view if exists "+tb)
		}
		for _, tb := range []string{"reviews", "order_items", "orders", "customers", "products", "categories"} {
			if _, err := d.pool.ExecContext(ctx, "drop table if exists "+tb); err != nil {
				t.Fatal(err)
			}
		}
	}
	// One session, so set search_path holds for the statements after it.
	s, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, st := range sqltext.Split(ddl, d.Dialect) {
		if _, err := s.Run(ctx, st.Text); err != nil {
			t.Fatalf("%s: %v", st.Text, err)
		}
	}
	return schema
}

// Explain on a server: a read runs as EXPLAIN ANALYZE; a write is only
// planned, and changes nothing.
func TestLiveExplain(t *testing.T) {
	for _, env := range []string{"QUARRY_PG", "QUARRY_MYSQL"} {
		d := liveDB(t, env)
		schema := loadShop(t, d)
		ctx := context.Background()
		s, err := d.Session(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if d.Dialect == sqltext.Postgres {
			s.Run(ctx, "set search_path = "+schema)
		}
		for _, q := range []string{"insert into categories (id, name) values (1, 'a'), (2, 'b')"} {
			if _, err := s.Run(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		p, err := s.Explain(ctx, "select p.name from products p join categories c on c.id = p.category_id where c.name = 'a'")
		if err != nil {
			t.Fatalf("%s: %v", env, err)
		}
		if !p.Analyzed || len(p.Nodes) < 2 {
			t.Errorf("%s: %s, %d steps", env, p.Source, len(p.Nodes))
		}
		p, err = s.Explain(ctx, "delete from categories where id = 1")
		if err != nil {
			t.Fatalf("%s: %v", env, err)
		}
		if p.Analyzed {
			t.Errorf("%s: a delete was analyzed, so it ran", env)
		}
		var n int
		s.c.QueryRowContext(ctx, "select count(*) from categories").Scan(&n)
		if n != 2 {
			t.Errorf("%s: explaining the delete deleted: %d rows left", env, n)
		}
		s.Close()
		d.Close()
	}
}

// Activity on a server: a session holding a row lock, another waiting for
// it; the waiter's blocker is reported, and cancelling the waiter frees it.
func TestLiveActivity(t *testing.T) {
	for _, env := range []string{"QUARRY_PG", "QUARRY_MYSQL"} {
		d := liveDB(t, env)
		schema := loadShop(t, d)
		ctx := context.Background()
		open := func() *Session {
			s, err := d.Session(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if d.Dialect == sqltext.Postgres {
				s.Run(ctx, "set search_path = "+schema)
			}
			return s
		}
		holder, waiter := open(), open()
		holder.Run(ctx, "insert into categories (id, name) values (1, 'a')")
		for _, q := range []string{"begin", "update categories set name = 'held' where id = 1"} {
			if _, err := holder.Run(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		blocked := make(chan error, 1)
		go func() {
			_, err := waiter.Run(ctx, "update categories set name = 'waiting' where id = 1")
			blocked <- err
		}()
		var w Backend
		for i := 0; i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
			list, note, err := d.Sessions(ctx, false)
			if err != nil {
				t.Fatalf("%s: %v", env, err)
			}
			for _, b := range list {
				if b.ID == waiter.ID() {
					w = b
				}
				if b.ID == holder.ID() && i > 5 && b.State != "idle in transaction" {
					t.Errorf("%s: the holder is %q (%s)", env, b.State, note)
				}
			}
			if len(w.Blocked) > 0 {
				break
			}
		}
		if len(w.Blocked) != 1 || w.Blocked[0] != holder.ID() || w.State != "active" {
			t.Fatalf("%s: the waiter %+v", env, w)
		}
		if err := d.Signal(ctx, waiter.ID(), false); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-blocked:
			if err == nil {
				t.Errorf("%s: the cancelled update succeeded", env)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: cancelling did not free the waiter", env)
		}
		holder.Run(ctx, "rollback")
		sizes, err := d.Sizes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range sizes {
			if r.Name == "orders" && r.Table > 0 && r.Indexes > 0 {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no size for orders in %+v", env, sizes)
		}
		holder.Close()
		waiter.Close()
		d.Close()
	}
}

func TestLivePostgres(t *testing.T) { testLive(t, liveDB(t, "QUARRY_PG"), "select pg_sleep(30)") }

// Both servers through an SSH bastion (in-process), by a name only the
// bastion resolves, so the tunnel must not look it up here.
func TestLiveThroughSSH(t *testing.T) {
	for _, env := range []string{"QUARRY_PG", "QUARRY_MYSQL"} {
		url := os.Getenv(env)
		if url == "" {
			t.Skipf("set %s to test against a real server", env)
		}
		srv := sshtest.Start(t)
		srv.Hosts = map[string]string{"db.behind-bastion.invalid": "127.0.0.1"}
		home := srv.Home(t, true)
		sp, _ := tunnel.ParseSpec("tester@127.0.0.1:"+srv.Port(), home)
		tn, err := tunnel.Open(context.Background(), sp, tunnel.Options{Home: home, AgentSock: "-"})
		if err != nil {
			t.Fatal(err)
		}
		defer tn.Close()
		tg, _ := conn.Parse(strings.Replace(url, "localhost", "db.behind-bastion.invalid", 1))
		d, err := Open(context.Background(), tg, Options{Password: conn.Password(url), Dial: tn.DialContext})
		if err != nil {
			t.Fatalf("%s through ssh: %v", env, err)
		}
		if _, err := d.Catalog(context.Background()); err != nil {
			t.Error(err)
		}
		d.Close()
		if len(srv.Dialed) == 0 {
			t.Errorf("%s: nothing went through the bastion", env)
		}
	}
}
func TestLiveMySQL(t *testing.T) { testLive(t, liveDB(t, "QUARRY_MYSQL"), "select sleep(30)") }

func testLive(t *testing.T, d *DB, sleep string) {
	schema := loadShop(t, d)
	ctx := context.Background()
	c, err := d.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkShop(t, c, schema)
	if ddl, err := d.DDL(ctx, c.Table(schema, "orders")); err != nil || !strings.Contains(strings.ToLower(ddl), "orders_customer") {
		t.Errorf("DDL = %q, %v", ddl, err)
	}
	if ddl, err := d.DDL(ctx, c.Table(schema, "customer_totals")); err != nil || !strings.Contains(strings.ToLower(ddl), "view") {
		t.Errorf("view DDL = %q, %v", ddl, err)
	}

	s, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.ID() == 0 {
		t.Error("no session id")
	}
	// Cancel stops a running statement, and the session survives it.
	done := make(chan error, 1)
	go func() {
		r, err := s.Run(ctx, sleep)
		if err == nil {
			wait(t, r, 1)
			err = r.Err()
			if err == nil && r.Len() == 1 {
				if row, _ := r.Row(0); row[0].Text == "1" { // MySQL's SLEEP returns 1 when interrupted
					err = context.Canceled
				}
			}
		}
		done <- err
	}()
	time.Sleep(500 * time.Millisecond)
	start := time.Now()
	if err := s.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("the cancelled statement succeeded")
		}
		if time.Since(start) > 5*time.Second {
			t.Error("cancel took", time.Since(start))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel did not stop the statement")
	}
	r, err := s.Run(ctx, "select 41 + 1 as answer")
	if err != nil {
		t.Fatal("session dead after cancel:", err)
	}
	wait(t, r, 1)
	if row, _ := r.Row(0); row[0].Text != "42" || !r.Columns[0].Numeric {
		t.Errorf("answer = %v (%+v)", row, r.Columns)
	}
	// A big result streams: closing it early cancels it rather than
	// reading every row to drain the connection.
	big := "select a.n from (select 1 as n) a"
	if d.Dialect == sqltext.Postgres {
		big = "select n, repeat('x', 100) from generate_series(1, 50000000) n"
	} else {
		big = "with recursive s(n) as (select 1 union all select n + 1 from s where n < 50000000) select n, repeat('x', 100) from s"
		s.Run(ctx, "set session cte_max_recursion_depth = 100000000")
	}
	r, err = s.Run(ctx, big)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r, 100)
	start = time.Now()
	r.Close()
	if time.Since(start) > 5*time.Second {
		t.Error("closing a big result took", time.Since(start))
	}
	if _, err := s.Run(ctx, "select 1"); err != nil {
		t.Error("session dead after closing a big result:", err)
	}

	// A session the server ends reports a lost connection, and a new one
	// works.
	kill := fmt.Sprintf("select pg_terminate_backend(%d)", s.ID())
	if d.Dialect == sqltext.MySQL {
		kill = fmt.Sprintf("kill %d", s.ID())
	}
	if _, err := d.pool.ExecContext(ctx, kill); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	_, err = s.Run(ctx, "select 1")
	if err == nil || !IsConnLost(err) {
		t.Errorf("after the server ended the session: %v (lost %v)", err, IsConnLost(err))
	}
	s2, err := d.Session(ctx)
	if err != nil {
		t.Fatal("no new session:", err)
	}
	s2.Close()
	if IsConnLost(fmt.Errorf("syntax error at or near \"selec\"")) {
		t.Error("a syntax error counted as a lost connection")
	}
}
