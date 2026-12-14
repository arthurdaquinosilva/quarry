package db

import (
	"context"
	"strings"
	"testing"
)

func profileCase(t *testing.T, d *DB, jsonType string) {
	t.Helper()
	ctx := context.Background()
	for _, s := range []string{
		"create table pf (id int primary key, tier varchar(10), score int, doc " + jsonType + ")",
		"insert into pf values (1, 'free', 10, '{}'), (2, 'free', 20, '{}'), (3, 'pro', 30, null), (4, null, null, null), (5, 'free', 50, '[]')",
	} {
		if _, err := d.pool.Exec(s); err != nil {
			t.Fatal(s, err)
		}
	}
	p, err := d.ProfileColumn(ctx, "select * from pf where id <= 5;", "tier")
	if err != nil {
		t.Fatal(err)
	}
	if p.Rows != 5 || p.Nulls != 1 || p.Distinct != 2 || p.Min != "free" || p.Max != "pro" {
		t.Errorf("tier: %+v", p)
	}
	if len(p.Common) != 3 || p.Common[0].Value != "free" || p.Common[0].N != 3 {
		t.Errorf("common: %+v", p.Common)
	}
	if p.Lengths == nil || p.Lengths[0] != 3 || p.Lengths[2] != 4 {
		t.Errorf("lengths: %v", p.Lengths)
	}
	p, err = d.ProfileColumn(ctx, "select * from pf", "score")
	if err != nil || p.Min != "10" || p.Max != "50" || p.Distinct != 4 {
		t.Errorf("score: %+v %v", p, err)
	}
	// json has no order on PostgreSQL: the rest is still there.
	if p, err = d.ProfileColumn(ctx, "select * from pf", "doc"); err != nil || p.Nulls != 2 {
		t.Errorf("doc: %+v %v", p, err)
	}
	if _, err := d.ProfileColumn(ctx, "delete from pf returning *", "id"); err == nil || !strings.Contains(err.Error(), "only a statement that reads") {
		t.Errorf("a write was profiled: %v", err)
	}
	var n int
	d.pool.QueryRow("select count(*) from pf").Scan(&n)
	if n != 5 {
		t.Errorf("%d rows left", n)
	}
}

func TestProfileSQLite(t *testing.T) {
	d := demoDB(t, Options{})
	profileCase(t, d, "text")
}

func TestLiveProfilePostgres(t *testing.T) {
	d := liveDB(t, "QUARRY_PG")
	d.pool.Exec("drop table if exists pf")
	t.Cleanup(func() { d.pool.Exec("drop table if exists pf") })
	profileCase(t, d, "json")
}

func TestLiveProfileMySQL(t *testing.T) {
	d := liveDB(t, "QUARRY_MYSQL")
	d.pool.Exec("drop table if exists pf")
	t.Cleanup(func() { d.pool.Exec("drop table if exists pf") })
	profileCase(t, d, "json")
}
