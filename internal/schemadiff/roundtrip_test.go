package schemadiff_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/schemadiff"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// roundTrip diffs want and have, runs the migration on have, and checks
// that nothing differs after, and that have's rows survived.
func roundTrip(t *testing.T, want, have *db.DB, wantSchema, haveSchema string, check func(*db.DB)) []schemadiff.Change {
	t.Helper()
	return roundTripWith(t, want, have, wantSchema, haveSchema, false, check)
}

// roundTripWith is roundTrip; with renames, it makes every rename the
// diff suggests.
func roundTripWith(t *testing.T, want, have *db.DB, wantSchema, haveSchema string, renames bool, check func(*db.DB)) []schemadiff.Change {
	t.Helper()
	ctx := context.Background()
	ws, err := want.Snapshot(ctx, wantSchema)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := have.Snapshot(ctx, haveSchema)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := schemadiff.Diff(ws, hs)
	if err != nil {
		t.Fatal(err)
	}
	if renames {
		opts := schemadiff.Options{Renames: map[string]bool{}}
		for _, c := range changes {
			for _, k := range c.Renames {
				opts.Renames[k] = true
			}
		}
		if changes, err = schemadiff.DiffWith(ws, hs, opts); err != nil {
			t.Fatal(err)
		}
	}
	script := schemadiff.Migration(ws, hs, changes, time.Now())
	t.Logf("\n%s", script)
	conn, err := have.Pool().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range sqltext.Split(script, have.Dialect) {
		if _, err := conn.ExecContext(ctx, st.Text); err != nil {
			conn.Close()
			t.Fatalf("running the migration: %s\n%v", st.Text, err)
		}
	}
	conn.Close()
	hs, err = have.Snapshot(ctx, haveSchema)
	if err != nil {
		t.Fatal(err)
	}
	again, err := schemadiff.Diff(ws, hs)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range again {
		t.Errorf("still differs after the migration: %s: %s %v", c.Object, c.Text, c.SQL)
	}
	if check != nil {
		check(have)
	}
	return changes
}

func openSQLite(t *testing.T, path string, stmts ...string) *db.DB {
	os.WriteFile(path, nil, 0o600)
	tg, _ := conn.Parse("sqlite:" + path)
	d, err := db.Open(context.Background(), tg, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	for _, s := range stmts {
		if _, err := d.Pool().Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	return d
}

func texts(cs []schemadiff.Change) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Object+": "+c.Text)
	}
	return strings.Join(out, "\n")
}

func TestSQLiteRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := openSQLite(t, filepath.Join(dir, "want.db"),
		`create table customers (id integer primary key, name text not null, email text not null unique, tier text default 'basic')`,
		`create table orders (id integer primary key, customer_id integer not null references customers(id), total integer check (total >= 0))`,
		`create index orders_customer on orders (customer_id)`,
		`create table audit (id integer primary key, at text)`,
		`create view big as select * from orders where total > 100`,
		`create view small as select * from orders where total < 10`,
		`create trigger orders_audit after insert on orders begin insert into audit (at) values (datetime('now')); end`)
	have := openSQLite(t, filepath.Join(dir, "have.db"),
		`create table customers (id integer primary key, name text, email text, legacy text)`,
		`create table orders (id integer primary key, customer_id integer, total integer)`,
		`create index orders_total on orders (total)`,
		`create table old_stuff (x)`,
		`create view big as select * from orders where total > 50`,
		`create view small as select * from orders where total < 10`,
		`insert into customers values (1, 'Ada', 'ada@example.com', 'x'), (2, 'Grace', 'grace@example.com', null)`,
		`insert into orders values (10, 1, 500), (11, 2, 20)`)
	changes := roundTrip(t, want, have, "", "", func(d *db.DB) {
		var n int
		var tier string
		d.Pool().QueryRow(`select count(*) from orders where customer_id in (1, 2)`).Scan(&n)
		d.Pool().QueryRow(`select tier from customers where id = 1`).Scan(&tier)
		if n != 2 {
			t.Errorf("orders after the rebuild: %d", n)
		}
		if tier != "basic" {
			t.Errorf("the new column's default: %q", tier)
		}
	})
	got := texts(changes)
	for _, want := range []string{"audit: table added", "old_stuff: table dropped", "customers: table changed (name changed, email changed, tier added, legacy dropped)",
		"orders: table changed", "big: view changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

func TestReschema(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`CREATE INDEX i ON dev.orders USING btree (a)`, `CREATE INDEX i ON prod.orders USING btree (a)`},
		{`REFERENCES "dev".t(id)`, `REFERENCES prod.t(id)`},
		{`select 'dev.x', dev_two.t from dev.t -- dev.t`, `select 'dev.x', dev_two.t from prod.t -- dev.t`},
		{`nextval('dev.t_id_seq'::regclass)`, `nextval('prod.t_id_seq'::regclass)`},
		{`nextval('other.t_id_seq'::regclass)`, `nextval('other.t_id_seq'::regclass)`},
	} {
		if got := schemadiff.Reschema(c.in, "dev", "prod", "postgres"); got != c.want {
			t.Errorf("%s\n got %s", c.in, got)
		}
	}
}

func TestDialectsMustMatch(t *testing.T) {
	if _, err := schemadiff.Diff(&schemadiff.Snapshot{Dialect: "postgres"}, &schemadiff.Snapshot{Dialect: "mysql"}); err == nil {
		t.Error("a Postgres schema was compared with a MySQL one")
	}
}

func TestSQLiteRenames(t *testing.T) {
	dir := t.TempDir()
	want := openSQLite(t, filepath.Join(dir, "want.db"),
		`create table customers (id integer primary key, email text not null, full_name text not null, tier text)`,
		`create table customer_notes (id integer primary key, body text)`)
	have := openSQLite(t, filepath.Join(dir, "have.db"),
		`create table customers (id integer primary key, email text not null, name text, legacy integer)`,
		`create table client_notes (id integer primary key, body text)`,
		`insert into customers values (1, 'ada@example.com', 'Ada', 7)`,
		`insert into client_notes values (1, 'call back')`)
	changes := roundTripWith(t, want, have, "", "", true, func(d *db.DB) {
		var name, note string
		d.Pool().QueryRow(`select full_name from customers where id = 1`).Scan(&name)
		d.Pool().QueryRow(`select body from customer_notes where id = 1`).Scan(&note)
		if name != "Ada" || note != "call back" {
			t.Errorf("data after the migration: %q, %q", name, note)
		}
	})
	got := texts(changes)
	for _, want := range []string{"customer_notes: table client_notes renamed to customer_notes", "name renamed to full_name", "tier added", "legacy dropped"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

// TestRenamesAreOnlySuggested checks that a rename is offered, not made,
// until Options.Renames holds it, and that an ambiguous pair is left be.
func TestRenamesAreOnlySuggested(t *testing.T) {
	col := func(n, typ string) schemadiff.Column { return schemadiff.Column{Name: n, Type: typ, Nullable: true} }
	snap := func(schema string, cols ...schemadiff.Column) *schemadiff.Snapshot {
		return &schemadiff.Snapshot{Dialect: "postgres", Schema: schema, Tables: []*schemadiff.Table{{Name: "t", Columns: cols}}}
	}
	want := snap("w", col("id", "bigint"), col("email", "text"), col("full_name", "text"))
	have := snap("h", col("id", "bigint"), col("email", "text"), col("name", "text"), col("legacy", "text"))
	changes, _ := schemadiff.Diff(want, have)
	var key string
	for _, c := range changes {
		if strings.Contains(c.Text, "renamed") {
			t.Errorf("renamed without being asked: %s", c.Text)
		}
		if c.Text == "column name dropped" && len(c.Renames) == 1 {
			key = c.Renames[0]
		}
		if c.Text == "column legacy dropped" && len(c.Renames) > 0 {
			t.Error("legacy offered as a rename too")
		}
	}
	if key == "" {
		t.Fatalf("no rename offered:\n%s", texts(changes))
	}
	changes, _ = schemadiff.DiffWith(want, have, schemadiff.Options{Renames: map[string]bool{key: true}})
	if got := texts(changes); !strings.Contains(got, "t: column name renamed to full_name") || strings.Contains(got, "full_name added") {
		t.Errorf("after choosing the rename:\n%s", got)
	}
	// Two alike, nothing to tell them apart: no guess.
	want = snap("w", col("a1", "text"), col("b1", "text"))
	have = snap("h", col("x2", "text"), col("y2", "text"))
	changes, _ = schemadiff.Diff(want, have)
	for _, c := range changes {
		if len(c.Renames) > 0 {
			t.Errorf("guessed between equals: %s", c.Text)
		}
	}
}
