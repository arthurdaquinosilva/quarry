package edit

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func str(s string) *string { return &s }

var orders = Table{SQL: `"orders"`, Name: "orders", Key: []string{"id"}, KeyType: []string{"INTEGER"}, Dialect: "sqlite"}

func TestStatements(t *testing.T) {
	c := Change{Key: []any{int64(42)}, Cols: []string{"status", "total", "note", "paid"}, Types: []string{"TEXT", "INTEGER", "TEXT", "BOOLEAN"},
		New: []*string{str("it's shipped"), str("500"), nil, str("yes")}}
	pg := orders
	pg.Dialect = "postgres"
	w := pg.Write(c)
	if w.SQL != `UPDATE "orders" SET "status" = $1, "total" = $2, "note" = $3, "paid" = $4 WHERE "id" = $5` {
		t.Error(w.SQL)
	}
	if w.Show != `UPDATE "orders" SET "status" = 'it''s shipped', "total" = 500, "note" = NULL, "paid" = TRUE WHERE "id" = 42` {
		t.Error(w.Show)
	}
	if len(w.Args) != 5 || w.Args[3] != true || w.Args[2] != nil {
		t.Errorf("%#v", w.Args)
	}
	if l := pg.Lock(c); l.SQL != `SELECT "id", "status", "total", "note", "paid" FROM "orders" WHERE "id" = $1 FOR UPDATE` {
		t.Error(l.SQL)
	}
	my := Table{SQL: "`shop`.`order items`", Name: "order items", Key: []string{"order_id", "line"}, KeyType: []string{"BIGINT", "INT"}, Dialect: "mysql"}
	d := my.Write(Change{Key: []any{[]byte("7"), []byte("2")}, Delete: true})
	if d.SQL != "DELETE FROM `shop`.`order items` WHERE `order_id` = ? AND `line` = ?" || d.Show != "DELETE FROM `shop`.`order items` WHERE `order_id` = 7 AND `line` = 2" {
		t.Errorf("%s\n%s", d.SQL, d.Show)
	}
}

func setup(t *testing.T) *sql.DB {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, s := range []string{
		`create table orders (id integer primary key, status text, total integer, note text)`,
		`insert into orders values (1, 'new', 100, null), (2, 'new', 200, 'x'), (3, 'paid', 300, '')`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func apply(t *testing.T, db *sql.DB, changes ...Change) error {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, tx, orders, changes); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func dump(db *sql.DB) string {
	rows, _ := db.Query("select id, status, total, coalesce(note, 'NULL') from orders order by id")
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id, total int
		var status, note string
		rows.Scan(&id, &status, &total, &note)
		b.WriteString(strings.Join([]string{itoa(id), status, itoa(total), note}, "|") + "\n")
	}
	return b.String()
}

func itoa(i int) string { return fmt.Sprintf("%03d", i) }

func TestApply(t *testing.T) {
	db := setup(t)
	err := apply(t, db,
		Change{Key: []any{int64(1)}, Cols: []string{"status", "note"}, Types: []string{"TEXT", "TEXT"}, New: []*string{str("paid"), str("rush")}, Old: []any{"new", nil}},
		Change{Key: []any{int64(2)}, Delete: true},
		Change{Key: []any{int64(3)}, Cols: []string{"note", "total"}, Types: []string{"TEXT", "INTEGER"}, New: []*string{nil, str("301")}, Old: []any{"", int64(300)}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := dump(db); got != "001|paid|100|rush\n003|paid|301|NULL\n" {
		t.Errorf("\n%s", got)
	}
}

// TestLostUpdate: a value changed since it was edited stops the whole
// transaction, and says what it is now.
func TestLostUpdate(t *testing.T) {
	db := setup(t)
	before := dump(db)
	err := apply(t, db,
		Change{Key: []any{int64(1)}, Cols: []string{"status"}, Types: []string{"TEXT"}, New: []*string{str("paid")}, Old: []any{"new"}},
		Change{Key: []any{int64(2)}, Cols: []string{"total"}, Types: []string{"INTEGER"}, New: []*string{str("1")}, Old: []any{int64(250)}},
	)
	if err == nil || !strings.Contains(err.Error(), "orders id=2: total changed since you edited it") || !strings.Contains(err.Error(), `it is now "200"`) {
		t.Fatalf("%v", err)
	}
	if dump(db) != before {
		t.Errorf("a failed apply changed rows:\n%s", dump(db))
	}
	err = apply(t, db, Change{Key: []any{int64(9)}, Delete: true})
	if err == nil || !strings.Contains(err.Error(), "orders id=9 is gone") {
		t.Errorf("%v", err)
	}
}

func TestShow(t *testing.T) {
	for _, c := range []struct {
		v, typ, want string
	}{
		{"42", "INT8", "42"}, {"4x", "INT8", "'4x'"}, {"1.50", "NUMERIC(10,2)", "1.50"}, {"off", "BOOL", "FALSE"},
		{"a'b", "TEXT", "'a''b'"}, {"2026-01-01", "DATE", "'2026-01-01'"},
	} {
		if got := Show(str(c.v), c.typ, "postgres"); got != c.want {
			t.Errorf("%s %s: %s", c.v, c.typ, got)
		}
	}
}
