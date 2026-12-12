package edit

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
)

// TestLiveEdit applies changes through a session against real servers,
// with the old values read as the UI reads them, then shows a change made
// by another connection meanwhile stops the apply. QUARRY_PG and
// QUARRY_MYSQL name the servers (make live-up).
func TestLiveEdit(t *testing.T) {
	for _, c := range []struct{ env, dialect, create, insert string }{
		{"QUARRY_PG", "postgres",
			`create table "edit me" (id int8, part text, price numeric(12,2), ok bool, at timestamptz, note text, primary key (id, part))`,
			`insert into "edit me" values (1, 'a', 10.50, false, '2026-12-12 09:30:00.123456-03', 'x'), (2, 'b', 1, true, null, null)`},
		{"QUARRY_MYSQL", "mysql",
			"create table `edit me` (id bigint, part varchar(10), price decimal(12,2), ok bool, at datetime(6), note text, primary key (id, part))",
			"insert into `edit me` values (1, 'a', 10.50, false, '2026-12-12 09:30:00.123456', 'x'), (2, 'b', 1, true, null, null)"},
	} {
		url := os.Getenv(c.env)
		if url == "" {
			t.Logf("%s not set: skipped", c.env)
			continue
		}
		ctx := context.Background()
		tg, _ := conn.Parse(url)
		d, err := db.Open(ctx, tg, db.Options{Password: conn.Password(url)})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		tbl := Table{Name: "edit me", Key: []string{"id", "part"}, KeyType: []string{"INT8", "TEXT"}, Dialect: c.dialect}
		tbl.SQL = `"edit me"`
		if c.dialect == "mysql" {
			tbl.SQL, tbl.KeyType = "`edit me`", []string{"BIGINT", "VARCHAR"}
		}
		pool := d.Pool()
		pool.ExecContext(ctx, "drop table if exists "+tbl.SQL)
		for _, s := range []string{c.create, c.insert} {
			if _, err := pool.ExecContext(ctx, s); err != nil {
				t.Fatalf("%s: %v", c.dialect, err)
			}
		}
		defer pool.ExecContext(ctx, "drop table "+tbl.SQL)
		// The old values, read by key as the grid's display text, as the UI does.
		read := func(id, part string) []any {
			p1, p2 := tbl.Param(1), tbl.Param(2)
			row, err := d.Row(ctx, "select id, part, price, ok, at, note from "+tbl.SQL+" where id = "+p1+" and part = "+p2, id, part)
			if err != nil {
				t.Fatalf("%s: %v", c.dialect, err)
			}
			return row
		}
		r1, r2 := read("1", "a"), read("2", "b")
		s := func(v string) *string { return &v }
		changes := []Change{
			{Key: r1[:2], Cols: []string{"price", "ok", "at", "note"}, Types: []string{"NUMERIC", "BOOL", "TIMESTAMPTZ", "TEXT"},
				New: []*string{s("11.25"), s("yes"), nil, s("it's")}, Old: []any{r1[2], r1[3], r1[4], r1[5]}},
			{Key: r2[:2], Delete: true},
		}
		sess, err := d.Session(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close()
		if err := sess.Tx(ctx, func(tx *sql.Tx) error { return Apply(ctx, tx, tbl, changes) }); err != nil {
			t.Fatalf("%s: %v", c.dialect, err)
		}
		var price, note string
		var ok bool
		var n int
		pool.QueryRowContext(ctx, "select cast(price as char(20)), ok, note from "+tbl.SQL+" where id = 1").Scan(&price, &ok, &note)
		pool.QueryRowContext(ctx, "select count(*) from "+tbl.SQL).Scan(&n)
		if strings.TrimSpace(price) != "11.25" || !ok || note != "it's" || n != 1 {
			t.Errorf("%s: price %q ok %v note %q rows %d", c.dialect, price, ok, note, n)
		}
		// Setting a value to what it is: MySQL counts no row changed, which
		// is not an error.
		r1 = read("1", "a")
		same := []Change{{Key: r1[:2], Cols: []string{"note"}, Types: []string{"TEXT"}, New: []*string{s("it's")}, Old: []any{r1[5]}}}
		if err := sess.Tx(ctx, func(tx *sql.Tx) error { return Apply(ctx, tx, tbl, same) }); err != nil {
			t.Errorf("%s: an unchanged value: %v", c.dialect, err)
		}
		// Another connection changes the row after it was read: nothing applies.
		stale := []Change{{Key: r1[:2], Cols: []string{"price", "note"}, Types: []string{"NUMERIC", "TEXT"},
			New: []*string{s("99"), s("mine")}, Old: []any{r1[2], r1[5]}}}
		pool.ExecContext(ctx, "update "+tbl.SQL+" set note = 'theirs' where id = 1")
		err = sess.Tx(ctx, func(tx *sql.Tx) error { return Apply(ctx, tx, tbl, stale) })
		if err == nil || !strings.Contains(err.Error(), "note changed since you edited it") {
			t.Errorf("%s: %v", c.dialect, err)
		}
		pool.QueryRowContext(ctx, "select cast(price as char(20)), note from "+tbl.SQL+" where id = 1").Scan(&price, &note)
		if strings.TrimSpace(price) != "11.25" || note != "theirs" {
			t.Errorf("%s: after a refused apply: price %q note %q", c.dialect, price, note)
		}
	}
}
