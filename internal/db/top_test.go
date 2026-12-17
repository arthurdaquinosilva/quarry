package db

import (
	"context"
	"strings"
	"testing"
)

func TestTopSQLite(t *testing.T) {
	d := demoDB(t, Options{})
	list, note, err := d.TopQueries(context.Background())
	if err != nil || list != nil || !strings.Contains(note, "SQLite keeps no statistics") {
		t.Errorf("%v %q %v", list, note, err)
	}
}

func topCase(t *testing.T, d *DB, setup string) {
	ctx := context.Background()
	if setup != "" {
		if _, err := d.pool.Exec(setup); err != nil {
			t.Skip("cannot set up:", err)
		}
	}
	// From zero, so a server that has run a hundred heavier statements
	// still lists this one. Best effort: without the library, none is listed.
	d.ResetTopQueries(ctx)
	for i := 0; i < 5; i++ {
		d.pool.Exec("select count(*) as quarry_top_marker from information_schema.tables")
	}
	list, note, err := d.TopQueries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if list == nil {
		t.Logf("none: %s", note)
		if note == "" {
			t.Error("no list and no note")
		}
		return
	}
	found := false
	for _, q := range list {
		if strings.Contains(q.Query, "quarry_top_marker") {
			found = true
			if q.Calls < 5 || q.Total <= 0 || q.Mean <= 0 {
				t.Errorf("%+v", q)
			}
		}
	}
	if !found {
		t.Errorf("the marker statement is not listed among %d", len(list))
	}
}

func TestLiveTopPostgres(t *testing.T) {
	d := liveDB(t, "QUARRY_PG")
	topCase(t, d, "create extension if not exists pg_stat_statements")
	if list, _, _ := d.TopQueries(context.Background()); len(list) == 0 {
		return // not loaded here: the note was checked above
	}
	// The extension's schema need not be on the search path.
	d.pool.SetMaxOpenConns(1)
	if _, err := d.pool.Exec("set search_path = pg_catalog"); err != nil {
		t.Fatal(err)
	}
	defer d.pool.Exec("reset search_path")
	if list, note, err := d.TopQueries(context.Background()); err != nil || len(list) == 0 {
		t.Errorf("off the search path: %d %q %v", len(list), note, err)
	}
}

func TestLiveTopMySQL(t *testing.T) {
	topCase(t, liveDB(t, "QUARRY_MYSQL"), "")
}
