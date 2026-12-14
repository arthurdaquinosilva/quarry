package db

import (
	"context"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// previewCase previews an update and a cascading delete in d, and checks
// that nothing stayed written, with or without a transaction open.
func previewCase(t *testing.T, d *DB, setup ...string) {
	ctx := context.Background()
	s, err := d.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range setup {
		if _, err := s.Run(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	count := func(q string) string {
		r, err := s.Run(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		wait(t, r, 1)
		row, _ := r.Row(0)
		return row[0].Text
	}
	p, err := s.Preview(ctx, "update pv_parent set name = upper(name) where id <= 2;")
	if err != nil {
		t.Fatal(err)
	}
	if p.Affected != 2 || p.Table != "pv_parent" {
		t.Errorf("update: %d rows of %q", p.Affected, p.Table)
	}
	if d.Dialect != sqltext.MySQL {
		if len(p.After) != 2 || len(p.Before) != 2 {
			t.Fatalf("update sample: %d after, %d before", len(p.After), len(p.Before))
		}
		name := -1
		for i, c := range p.Columns {
			if c == "name" {
				name = i
			}
		}
		if p.After[0][name].Text != "ADA" || p.Before[0][name].Text != "ada" {
			t.Errorf("before %q, after %q", p.Before[0][name].Text, p.After[0][name].Text)
		}
	}
	p, err = s.Preview(ctx, "delete from pv_parent where id = 1")
	if err != nil {
		t.Fatal(err)
	}
	if p.Affected != 1 {
		t.Errorf("delete: %d rows", p.Affected)
	}
	switch d.Dialect {
	case sqltext.Postgres:
		got := map[string]Effect{}
		for _, e := range p.Effects {
			got[e.Table[strings.LastIndex(e.Table, ".")+1:]] = e
		}
		if got["pv_parent"].Deleted != 1 || got["pv_child"].Deleted != 2 || got["pv_audit"].Inserted != 1 {
			t.Errorf("effects: %+v", p.Effects)
		}
		if len(p.Locks) == 0 {
			t.Error("no locks seen")
		}
	case sqltext.SQLite:
		if p.Cascaded != 3 { // two children, one audit row
			t.Errorf("cascaded: %d", p.Cascaded)
		}
	}
	if n := count("select count(*) from pv_parent"); n != "3" {
		t.Errorf("parents after the previews: %s", n)
	}
	if n := count("select count(*) from pv_child"); n != "3" {
		t.Errorf("children after the previews: %s", n)
	}
	if n := count("select name from pv_parent where id = 1"); n != "ada" {
		t.Errorf("the update stayed")
	}
	if s.TxState() != TxNone {
		t.Errorf("left a transaction open: %v", s.TxState())
	}
	// In a transaction of the user's: the preview leaves it, and what it
	// holds, as it was.
	for _, q := range []string{"begin", "update pv_parent set name = 'x' where id = 3"} {
		if _, err := s.Run(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if s.TxState() != TxOpen {
		t.Fatalf("begin: %v", s.TxState())
	}
	if _, err := s.Preview(ctx, "delete from pv_parent"); err != nil {
		t.Fatal(err)
	}
	if s.TxState() != TxOpen || count("select name from pv_parent where id = 3") != "x" || count("select count(*) from pv_parent") != "3" {
		t.Errorf("the user's transaction changed: %v", s.TxState())
	}
	if err := s.Rollback(ctx); err != nil || s.TxState() != TxNone {
		t.Errorf("rollback: %v %v", err, s.TxState())
	}
	if count("select name from pv_parent where id = 3") != "cy" {
		t.Error("rollback kept the write")
	}
	if _, err := s.Preview(ctx, "select 1"); err == nil {
		t.Error("previewed a select")
	}
}

func TestPreviewSQLite(t *testing.T) {
	d := demoDB(t, Options{})
	previewCase(t, d,
		"create table pv_parent (id integer primary key, name text)",
		"create table pv_child (id integer primary key, parent_id integer references pv_parent (id) on delete cascade)",
		"create table pv_audit (id integer primary key, what text)",
		"create trigger pv_log after delete on pv_parent begin insert into pv_audit (what) values ('deleted'); end",
		"insert into pv_parent values (1, 'ada'), (2, 'bo'), (3, 'cy')",
		"insert into pv_child values (1, 1), (2, 1), (3, 2)")
}

func TestLivePreviewPostgres(t *testing.T) {
	d := liveDB(t, "QUARRY_PG")
	d.pool.Exec("drop schema if exists quarry_pv cascade")
	t.Cleanup(func() { d.pool.Exec("drop schema if exists quarry_pv cascade") })
	previewCase(t, d,
		"create schema quarry_pv", "set search_path = quarry_pv",
		"create table pv_parent (id int primary key, name text)",
		"create table pv_child (id int primary key, parent_id int references pv_parent (id) on delete cascade)",
		"create table pv_audit (id serial primary key, what text)",
		"create function pv_log() returns trigger language plpgsql as $$ begin insert into pv_audit (what) values ('deleted'); return old; end $$",
		"create trigger pv_log after delete on pv_parent for each row execute function pv_log()",
		"insert into pv_parent values (1, 'ada'), (2, 'bo'), (3, 'cy')",
		"insert into pv_child values (1, 1), (2, 1), (3, 2)")
}

func TestLivePreviewMySQL(t *testing.T) {
	d := liveDB(t, "QUARRY_MYSQL")
	for _, tb := range []string{"pv_child", "pv_parent", "pv_audit"} {
		d.pool.Exec("drop table if exists " + tb)
	}
	t.Cleanup(func() {
		for _, tb := range []string{"pv_child", "pv_parent", "pv_audit"} {
			d.pool.Exec("drop table if exists " + tb)
		}
	})
	previewCase(t, d,
		"create table pv_parent (id int primary key, name varchar(10))",
		"create table pv_child (id int primary key, parent_id int, foreign key (parent_id) references pv_parent (id) on delete cascade)",
		"create table pv_audit (id int auto_increment primary key, what text)",
		"insert into pv_parent values (1, 'ada'), (2, 'bo'), (3, 'cy')",
		"insert into pv_child values (1, 1), (2, 1), (3, 2)")
}
