package db

import (
	"context"
	"os"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
)

// TestLiveReadOnlyPlansWrites checks that a read-only MySQL session can
// plan a write, writes nothing, and is as read-only after it.
func TestLiveReadOnlyPlansWrites(t *testing.T) {
	url := os.Getenv("QUARRY_MYSQL")
	if url == "" {
		t.Skip("QUARRY_MYSQL not set")
	}
	tg, err := conn.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	open := func(ro bool) *DB {
		d, err := Open(ctx, tg, Options{Password: conn.Password(url), ReadOnly: ro})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		return d
	}
	w := open(false)
	for _, q := range []string{"drop table if exists ro_plan", "create table ro_plan (id int primary key)", "insert into ro_plan values (1)"} {
		if _, err := w.Pool().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	defer w.Pool().Exec("drop table ro_plan")
	s, err := open(true).Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{"delete from ro_plan where id = 1", "insert into ro_plan values (2)", "update ro_plan set id = 3 where id = 1"} {
		if _, err := s.CheckFacts(ctx, q, nil, nil); err != nil {
			t.Errorf("check %s: %v", q, err)
		}
		if _, err := s.Explain(ctx, q); err != nil {
			t.Errorf("explain %s: %v", q, err)
		}
		// Past quarry's own guard: the server itself must still refuse.
		if _, err := s.c.ExecContext(ctx, q); err == nil {
			t.Errorf("%s ran on a read-only session", q)
		}
	}
	var n, id int
	if err := w.Pool().QueryRow("select count(*), max(id) from ro_plan").Scan(&n, &id); err != nil || n != 1 || id != 1 {
		t.Errorf("%d rows, id %d, %v", n, id, err)
	}
}
