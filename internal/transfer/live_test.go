package transfer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
)

// TestLiveRoundTrip exports a table of awkward types from a real server
// to every format, imports each file into an empty copy and checks the
// copy is the same: QUARRY_PG and QUARRY_MYSQL name the servers
// (make live-up starts them).
func TestLiveRoundTrip(t *testing.T) {
	cases := []struct {
		env, dialect string
		setup        []string
		create       string
		diff         string
	}{
		{"QUARRY_PG", "postgres", []string{
			`drop table if exists xfer_src, xfer_dst`,
			`create table xfer_src (id int8 primary key, name text, price numeric(20,6), big numeric, ok bool, at timestamptz, naive timestamp,
				day date, blob bytea, doc jsonb, tag uuid, ratio float8, n int4)`,
			`insert into xfer_src values
				(1, 'quote '' " , | \ and' || chr(10) || 'newline ünï ✓', 12345678901234.123456, 123456789012345678901234567890.5, true,
				 '2026-12-12 09:30:00.123456-03', '2026-12-12 09:30:00.5', '2026-02-28', '\x00ff10', '{"a": [1, {"b": null}]}',
				 'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11', 1e-300, -2147483648),
				(2, '', 0, -0.000001, false, null, null, null, '\x', '[]', null, 'NaN', 0),
				(3, null, null, null, null, null, null, null, null, null, null, null, null)`},
			`create table xfer_dst (like xfer_src)`,
			`select count(*) from ((select * from xfer_src except select * from xfer_dst) union all (select * from xfer_dst except select * from xfer_src)) d`},
		{"QUARRY_MYSQL", "mysql", []string{
			`drop table if exists xfer_src, xfer_dst`,
			`create table xfer_src (id bigint primary key, name text, price decimal(20,6), ok bool, at datetime(6), day date,
				blob_ varbinary(16), doc json, ratio double, n int)`,
			`insert into xfer_src values
				(1, concat('quote '' " , | \\ and', char(10), 'newline ünï ✓'), 12345678901234.123456, true,
				 '2026-12-12 09:30:00.123456', '2026-02-28', x'00ff10', '{"a": [1, {"b": null}]}', 1e-300, -2147483648),
				(2, '', 0, false, null, null, x'', '[]', 0, 0),
				(3, null, null, null, null, null, null, null, null, null)`},
			`create table xfer_dst like xfer_src`,
			`select count(*) from ((select * from xfer_src except select * from xfer_dst) union all (select * from xfer_dst except select * from xfer_src)) d`},
	}
	for _, c := range cases {
		url := os.Getenv(c.env)
		if url == "" {
			t.Logf("%s not set: skipped", c.env)
			continue
		}
		ctx := context.Background()
		tg, err := conn.Parse(url)
		if err != nil {
			t.Fatal(err)
		}
		d, err := db.Open(ctx, tg, db.Options{Password: conn.Password(url)})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		pool := d.Pool()
		for _, s := range c.setup {
			if _, err := pool.ExecContext(ctx, s); err != nil {
				t.Fatalf("%s: %s: %v", c.dialect, s, err)
			}
		}
		rows, _ := pool.QueryContext(ctx, "select * from xfer_src where 1 = 0")
		names, _ := rows.Columns()
		cts, _ := rows.ColumnTypes()
		rows.Close()
		types := map[string]string{}
		for _, ct := range cts {
			types[ct.Name()] = ct.DatabaseTypeName()
		}
		// CSV cannot tell '' from NULL, nor Markdown anything: those are
		// for people. The rest must bring every value back exactly.
		for _, f := range []Format{JSONL, JSONArr, Parquet, SQL} {
			path := filepath.Join(t.TempDir(), "x."+string(f))
			out, _ := os.Create(path)
			w, _ := New(f, out, Options{Table: "xfer_dst", Dialect: c.dialect})
			if _, err := Export(ctx, pool, "select * from xfer_src order by id", w, nil); err != nil {
				t.Fatalf("%s %s: export: %v", c.dialect, f, err)
			}
			out.Close()
			pool.ExecContext(ctx, "drop table xfer_dst")
			if _, err := pool.ExecContext(ctx, c.create); err != nil {
				t.Fatal(err)
			}
			if f == SQL {
				data, _ := os.ReadFile(path)
				if _, err := pool.ExecContext(ctx, string(data)); err != nil {
					t.Fatalf("%s %s: running the export: %v\n%s", c.dialect, f, err, data)
				}
			} else {
				r, err := Open(path)
				if err != nil {
					t.Fatal(err)
				}
				cols, un := Match(r.Columns(), names)
				if len(un) > 0 {
					t.Fatalf("%s %s: unmatched %v", c.dialect, f, un)
				}
				var ty []string
				for _, c := range cols {
					ty = append(ty, types[c])
				}
				if _, err := Import(ctx, pool, Target{Table: "xfer_dst", Columns: cols, Types: ty, Dialect: c.dialect}, r, nil); err != nil {
					t.Fatalf("%s %s: import: %v", c.dialect, f, err)
				}
				r.Close()
			}
			var diff int
			if err := pool.QueryRowContext(ctx, c.diff).Scan(&diff); err != nil {
				t.Fatal(err)
			}
			if diff != 0 {
				t.Errorf("%s %s: %d rows differ after the round trip\nsource:\n%s\ncopy:\n%s", c.dialect, f, diff,
					show(t, pool, "select * from xfer_src order by id"), show(t, pool, "select * from xfer_dst order by id"))
			}
		}
		pool.ExecContext(ctx, "drop table if exists xfer_src, xfer_dst")
	}
}

func show(t *testing.T, pool *sql.DB, q string) string {
	rows, err := pool.Query(q)
	if err != nil {
		return err.Error()
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var b strings.Builder
	for rows.Next() {
		v, p := make([]any, len(cols)), make([]any, len(cols))
		for i := range v {
			p[i] = &v[i]
		}
		rows.Scan(p...)
		for i, x := range v {
			if bs, ok := x.([]byte); ok {
				x = fmt.Sprintf("%q", bs)
			}
			fmt.Fprintf(&b, "%s=%v ", cols[i], x)
		}
		b.WriteString("\n")
	}
	return b.String()
}
