package db

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/demo"
)

// demoDB opens a fresh demo database.
func demoDB(t testing.TB, o Options) *DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "shop.db")
	if err := demo.Create(path); err != nil {
		t.Fatal(err)
	}
	tg, _ := conn.Parse("sqlite:" + path)
	d, err := Open(context.Background(), tg, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// wait waits for r to have n rows or end.
func wait(t testing.TB, r *Result, n int) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for r.Len() < n && !r.Done() {
		select {
		case <-r.Changed():
		case <-deadline:
			t.Fatalf("waited for %d rows, have %d", n, r.Len())
		}
	}
}

func TestDemoCatalog(t *testing.T) {
	d := demoDB(t, Options{})
	if !strings.HasPrefix(d.Version, "SQLite 3.") {
		t.Errorf("Version = %q", d.Version)
	}
	c, err := d.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checkShop(t, c, "main")
	ddl, err := d.DDL(context.Background(), c.Table("", "orders"))
	if err != nil || !strings.Contains(strings.ToLower(ddl), "create table orders") || !strings.Contains(strings.ToLower(ddl), "create index orders_customer") {
		t.Errorf("DDL = %q, %v", ddl, err)
	}
}

// checkShop checks a catalog holding the demo schema in schema.
func checkShop(t *testing.T, c *Catalog, schema string) {
	t.Helper()
	orders := c.Table(schema, "orders")
	if orders == nil {
		t.Fatalf("no orders table in %+v", c.Schemas)
	}
	if len(orders.Columns) != 5 || !orders.Columns[0].PK || orders.Columns[1].Name != "customer_id" || orders.Columns[1].Nullable {
		t.Errorf("orders columns = %+v", orders.Columns)
	}
	if len(orders.FKs) != 1 || orders.FKs[0].RefTable != "customers" || orders.FKs[0].RefColumns[0] != "id" || orders.FKs[0].OnDelete != "CASCADE" {
		t.Errorf("orders FKs = %+v", orders.FKs)
	}
	var names []string
	for _, ix := range orders.Indexes {
		names = append(names, ix.Name+"("+strings.Join(ix.Columns, ",")+")")
	}
	if got := strings.Join(names, " "); !strings.Contains(got, "orders_status_placed(status,placed_at)") || !orders.Indexes[0].Primary {
		t.Errorf("orders indexes = %s", got)
	}
	if cust := c.Table(schema, "customers"); cust == nil || len(cust.Refs) != 2 {
		t.Errorf("customers referenced by %+v", cust)
	}
	items := c.Table(schema, "order_items")
	if items == nil || !items.Columns[0].PK || !items.Columns[1].PK || items.Columns[2].PK {
		t.Errorf("order_items primary key: %+v", items)
	}
	if v := c.Table(schema, "customer_totals"); v == nil || !v.IsView() || len(v.Columns) != 5 {
		t.Errorf("customer_totals = %+v", v)
	}
}

func TestStreamAndCancel(t *testing.T) {
	d := demoDB(t, Options{})
	ctx := context.Background()
	s, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.Run(ctx, "select o.id, c.name, o.total_cents from orders o join customers c on c.id = o.customer_id order by o.id")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Columns) != 3 || r.Columns[1].Name != "name" {
		t.Fatalf("columns = %+v", r.Columns)
	}
	wait(t, r, FirstBatch)
	time.Sleep(50 * time.Millisecond)
	if r.Len() != FirstBatch || r.Done() {
		t.Fatalf("fetched %d rows before being asked (done %v)", r.Len(), r.Done())
	}
	r.Want(-1)
	wait(t, r, 1<<30)
	if r.Len() != 24000 || r.Err() != nil {
		t.Fatalf("all rows: %d, %v", r.Len(), r.Err())
	}
	row, _ := r.Row(1336)
	if row[0].Text != "1337" {
		t.Errorf("row 1336 = %v", row)
	}
	// The session lives on: a temporary table survives between statements.
	if _, err := s.Run(ctx, "create temp table scratch as select 1 as x"); err != nil {
		t.Fatal(err)
	}
	r, err = s.Run(ctx, "select x from scratch")
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r, 1)
	if row, _ := r.Row(0); row[0].Text != "1" {
		t.Errorf("scratch = %v", row)
	}
	// Changes report the rows they touched.
	r, err = s.Run(ctx, "update products set stock = stock + 1 where category_id = 2")
	if n, ok := r.Affected(); err != nil || !ok || n == 0 {
		t.Errorf("update: %d %v %v", n, ok, err)
	}
	// Closing a half-read result leaves the session usable.
	r, _ = s.Run(ctx, "select * from order_items a cross join order_items b")
	wait(t, r, 10)
	r.Close()
	r, err = s.Run(ctx, "select count(*) from customers")
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r, 1)
	if row, _ := r.Row(0); row[0].Text != "2400" {
		t.Errorf("count = %v", row)
	}
}

// Stop ends fetching, keeps the rows that came, and leaves the session
// usable.
func TestStopKeepsRows(t *testing.T) {
	d := demoDB(t, Options{})
	ctx := context.Background()
	s, _ := d.Session(ctx)
	defer s.Close()
	r, err := s.Run(ctx, "select * from order_items a cross join order_items b")
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r, FirstBatch)
	r.Stop()
	if !r.Done() || !r.Stopped() || r.Len() != FirstBatch || r.Err() != nil {
		t.Fatalf("after Stop: done %v stopped %v len %d err %v", r.Done(), r.Stopped(), r.Len(), r.Err())
	}
	if row, err := r.Row(FirstBatch - 1); err != nil || len(row) != 8 {
		t.Errorf("last row kept: %v %v", row, err)
	}
	r.Want(-1) // asking for more after a stop does nothing
	if r.Len() != FirstBatch {
		t.Error("rows arrived after Stop")
	}
	if _, err := s.Run(ctx, "select 1"); err != nil {
		t.Error("session dead after Stop:", err)
	}
}

func TestHostileValuesAreSafe(t *testing.T) {
	d := demoDB(t, Options{})
	s, _ := d.Session(context.Background())
	defer s.Close()
	r, err := s.Run(context.Background(), "select name from customers where id = 1337")
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r, 1)
	row, _ := r.Row(0)
	if strings.ContainsAny(row[0].Text, "\x1b\x07") || !strings.Contains(row[0].Text, "␛") {
		t.Errorf("name drawn as %q", row[0].Text)
	}
}

func TestReadOnly(t *testing.T) {
	d := demoDB(t, Options{ReadOnly: true})
	s, _ := d.Session(context.Background())
	defer s.Close()
	if _, err := s.Run(context.Background(), "delete from reviews where id = 1"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("delete in read-only: %v", err)
	}
	// The server refuses too, whatever quarry's own guess.
	if _, err := s.Run(context.Background(), "pragma user_version = 3"); err == nil {
		t.Error("the read-only database accepted a write")
	}
}

func TestMissingSQLiteFile(t *testing.T) {
	tg, _ := conn.Parse("sqlite:" + filepath.Join(t.TempDir(), "typo.db"))
	if _, err := Open(context.Background(), tg, Options{}); err == nil || !strings.Contains(err.Error(), "no SQLite database") {
		t.Errorf("Open of a missing file: %v", err)
	}
	if _, err := os.Stat(tg.Database); err == nil {
		t.Error("Open created the missing file")
	}
}

func TestScrub(t *testing.T) {
	d := &DB{secret: "hunter2"}
	if err := d.scrub(os.ErrNotExist); err != os.ErrNotExist {
		t.Error("scrub changed an error without the secret")
	}
	if got := d.scrub(&os.PathError{Op: "dial", Path: "u:hunter2@h", Err: os.ErrClosed}).Error(); strings.Contains(got, "hunter2") {
		t.Errorf("scrub kept the password: %s", got)
	}
}

// In rollback-journal mode an unfinished read in one session blocks a
// write in another; the error says why and what to do.
func TestSQLiteBusyExplained(t *testing.T) {
	d := demoDB(t, Options{})
	ctx := context.Background()
	reader, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	r, err := reader.Run(ctx, "select * from order_items")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	writer, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Run(ctx, "pragma busy_timeout = 50"); err != nil {
		t.Fatal(err)
	}
	_, err = writer.Run(ctx, "update products set stock = stock where id = 1")
	if err == nil {
		t.Skip("the write went through: the file is in WAL mode")
	}
	if h := ErrorHint(err); !strings.Contains(h, "another tab") || !strings.Contains(h, "WAL") {
		t.Errorf("%v: hint %q", err, h)
	}
}

func TestExplainSQLite(t *testing.T) {
	d := demoDB(t, Options{})
	ctx := context.Background()
	s, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.Explain(ctx, "select c.name, count(*) from orders o join customers c on c.id = o.customer_id group by c.name order by 2 desc")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Nodes) < 3 || !strings.HasPrefix(p.Source, "SQLite") {
		t.Errorf("%s: %d steps", p.Source, len(p.Nodes))
	}
	if _, err := s.Explain(ctx, "explain select 1"); err == nil || !strings.Contains(err.Error(), "EXPLAIN already") {
		t.Errorf("explaining an EXPLAIN: %v", err)
	}
}

func TestSQLiteSizes(t *testing.T) {
	d := demoDB(t, Options{})
	sizes, err := d.Sizes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sizes) < 6 || sizes[0].Name != "order_items" && sizes[0].Name != "orders" {
		t.Fatalf("%+v", sizes)
	}
	for _, r := range sizes {
		if r.Name == "orders" && (r.Table == 0 || r.Indexes == 0) {
			t.Errorf("orders: %+v", r)
		}
	}
	if _, _, err := d.Sessions(context.Background(), false); err == nil {
		t.Error("SQLite listed sessions")
	}
}

func FuzzMyTable(f *testing.F) {
	f.Add("CREATE TABLE `t` (\n  `id` bigint NOT NULL,\n  `a``b` int,\n  PRIMARY KEY (`id`),\n  UNIQUE KEY `u` (`a``b`),\n  KEY `k` (`id`),\n  CONSTRAINT `f` FOREIGN KEY (`id`) REFERENCES `o` (`id`)\n) ENGINE=InnoDB AUTO_INCREMENT=3")
	f.Fuzz(func(t *testing.T, create string) {
		tb := myTable("t", create)
		for _, c := range tb.Columns {
			if strings.Contains(tb.Create, "AUTO_INCREMENT=") && myAutoIncrement.MatchString(tb.Create) {
				t.Fatal("AUTO_INCREMENT kept")
			}
			_ = c
		}
	})
}

// TestSQLiteSizesLater: the catalog leaves SQLite's sizes unknown, since
// dbstat reads the whole file, and TableSizes fills them in.
func TestSQLiteSizesLater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	os.WriteFile(path, nil, 0o600)
	tg, _ := conn.Parse("sqlite:" + path)
	d, err := Open(context.Background(), tg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.Pool().Exec("create table t (id integer primary key, v text)")
	d.Pool().Exec("insert into t (v) select hex(randomblob(100)) from (with recursive n(i) as (select 1 union all select i + 1 from n where i < 500) select i from n)")
	cat, err := d.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if b := cat.Table("main", "t").Bytes; b != -1 {
		t.Errorf("the catalog read sizes: %d", b)
	}
	sizes, err := d.TableSizes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cat.SetSizes(sizes)
	if b := cat.Table("main", "t").Bytes; b < 100*500 {
		t.Errorf("size after TableSizes: %d", b)
	}
}
