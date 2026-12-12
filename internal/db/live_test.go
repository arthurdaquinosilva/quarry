package db

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/demo"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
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

func TestLivePostgres(t *testing.T) { testLive(t, liveDB(t, "QUARRY_PG"), "select pg_sleep(30)") }
func TestLiveMySQL(t *testing.T)    { testLive(t, liveDB(t, "QUARRY_MYSQL"), "select sleep(30)") }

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
}
