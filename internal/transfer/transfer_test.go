package transfer

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

var cols = Columns(
	[]string{"id", "name", "price", "paid", "at", "day", "blob", "doc", "id"},
	[]string{"INT8", "TEXT", "NUMERIC", "BOOL", "TIMESTAMPTZ", "DATE", "BYTEA", "JSONB", "INT4"})

var zone = time.FixedZone("", -3*3600)

var rows = [][]any{
	{int64(1), "plain", "10.50", true, time.Date(2026, 12, 12, 9, 30, 0, 0, zone), time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), []byte{0, 255}, `{"a": [1, 2]}`, int64(7)},
	{int64(2), "quote ' \" , | \\ and\nnewline", "0.000000000000000000001", false, nil, nil, nil, nil, nil},
}

func write(t *testing.T, f Format) string {
	var b bytes.Buffer
	w, err := New(f, &b, Options{Table: "shop.items", Dialect: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	w.Begin(cols)
	for _, r := range rows {
		if err := w.Row(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.End(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestWriters(t *testing.T) {
	for f, want := range map[Format]string{
		CSV: `id,name,price,paid,at,day,blob,doc,id_2
1,plain,10.50,true,2026-12-12 09:30:00-03:00,2026-12-12,\x00ff,"{""a"": [1, 2]}",7
2,"quote ' "" , | \ and
newline",0.000000000000000000001,false,,,,,
`,
		JSONL: `{"id": 1, "name": "plain", "price": 10.50, "paid": true, "at": "2026-12-12T09:30:00-03:00", "day": "2026-12-12", "blob": "\\x00ff", "doc": {"a":[1,2]}, "id_2": 7}
{"id": 2, "name": "quote ' \" , | \\ and\nnewline", "price": 0.000000000000000000001, "paid": false, "at": null, "day": null, "blob": null, "doc": null, "id_2": null}
`,
		SQL: `INSERT INTO "shop"."items" ("id", "name", "price", "paid", "at", "day", "blob", "doc", "id_2") VALUES
  (1, 'plain', 10.50, TRUE, '2026-12-12 09:30:00-03:00', '2026-12-12', '\x00ff', '{"a": [1, 2]}', 7),
  (2, 'quote '' " , | \ and
newline', 0.000000000000000000001, FALSE, NULL, NULL, NULL, NULL, NULL);
`,
		Markdown: `| id | name | price | paid | at | day | blob | doc | id_2 |
| ---: | --- | ---: | --- | --- | --- | --- | --- | ---: |
| 1 | plain | 10.50 | true | 2026-12-12 09:30:00-03:00 | 2026-12-12 | \\x00ff | {"a": [1, 2]} | 7 |
| 2 | quote ' " , \| \\ and<br>newline | 0.000000000000000000001 | false | NULL | NULL | NULL | NULL | NULL |
`,
	} {
		if got := write(t, f); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", f, got, want)
		}
	}
	if got := write(t, JSONArr); !strings.HasPrefix(got, "[\n  {\"id\": 1,") || !strings.HasSuffix(got, "}\n]\n") {
		t.Errorf("json array:\n%s", got)
	}
}

func TestLiteralMySQL(t *testing.T) {
	if got := Literal(`a\'b`+"\x00", Text, "mysql"); got != `'a\\''b\0'` {
		t.Error(got)
	}
	if got := QuoteTable("shop.`odd.name`", "mysql"); got != "`shop`.`odd.name`" {
		t.Error(got)
	}
}

func TestValue(t *testing.T) {
	for _, c := range []struct {
		in   any
		kind Kind
		want any
	}{
		{[]byte("42"), Int, int64(42)},
		{[]byte("1.5"), Float, 1.5},
		{[]byte("12.30"), Decimal, "12.30"},
		{[]byte("2026-12-12 23:03:34.000"), Time, time.Date(2026, 12, 12, 23, 3, 34, 0, time.UTC)},
		{[]byte("1"), Bool, true},
		{[]byte{0xff}, Text, []byte{0xff}},
		{uint64(1 << 63), Int, "9223372036854775808"},
	} {
		got := Value(c.in, c.kind)
		if gt, ok := got.(time.Time); ok {
			if !gt.Equal(c.want.(time.Time)) {
				t.Errorf("%v: %v", c.in, got)
			}
			continue
		}
		if !bytes.Equal([]byte(TextOf(got, c.kind)), []byte(TextOf(c.want, c.kind))) {
			t.Errorf("%v → %#v, want %#v", c.in, got, c.want)
		}
	}
}

// TestRoundTrip exports a SQLite table to every format, imports each file
// into an empty copy, and checks the copy matches.
func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, s := range []string{
		`create table src (id integer primary key, name text, price numeric, qty integer, ratio real, note text)`,
		`insert into src values (1, 'plain', 10.5, 3, 0.25, null), (2, 'quote '' " , | \ and
newline, ünïcödé ✓', 0, -1, 1e300, '{"a":1}'), (3, '', 1, 0, -0.5, 'x')`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	want := dump(t, db, "src")
	if strings.Count(want, "\n") != 3 || !strings.Contains(want, "ünïcödé ✓") || !strings.Contains(want, "1e+300") {
		t.Fatalf("the source dump is wrong:\n%s", want)
	}
	t.Logf("\n%s", want)
	for _, f := range []Format{CSV, "tsv", JSONArr, JSONL, Parquet} {
		path := filepath.Join(dir, "out."+string(f))
		out, _ := os.Create(path)
		w, _ := New(f, out, Options{})
		n, err := Export(ctx, db, "select * from src order by id", w, nil)
		out.Close()
		if err != nil || n != 3 {
			t.Fatalf("%s: export %d %v", f, n, err)
		}
		db.Exec("drop table if exists dst")
		db.Exec("create table dst (id integer primary key, name text, price numeric, qty integer, ratio real, note text)")
		r, err := Open(path)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		cols, un := Match(r.Columns(), []string{"ID", "name", "price", "qty", "ratio", "note"})
		if len(un) != 0 {
			t.Fatalf("%s: unmatched %v", f, un)
		}
		n, err = Import(ctx, db, Target{Table: "dst", Columns: cols, Dialect: "sqlite"}, r, nil)
		r.Close()
		if err != nil || n != 3 {
			t.Fatalf("%s: import %d %v", f, n, err)
		}
		got := dump(t, db, "dst")
		// CSV has no NULL apart from the empty field: '' comes back NULL.
		if f == CSV || f == "tsv" {
			want := strings.Replace(want, "3||", "3|<nil>|", 1)
			if got != want {
				t.Errorf("%s:\n%s\nwant\n%s", f, got, want)
			}
			continue
		}
		if got != want {
			t.Errorf("%s:\n%s\nwant\n%s", f, got, want)
		}
	}
}

func dump(t *testing.T, db *sql.DB, table string) string {
	rows, err := db.Query("select * from " + table + " order by id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		v := make([]any, 6)
		p := make([]any, 6)
		for i := range v {
			p[i] = &v[i]
		}
		rows.Scan(p...)
		for i, x := range v {
			if i > 0 {
				b.WriteString("|")
			}
			if s, ok := x.(string); ok && s == "" {
				b.WriteString("")
				continue
			}
			b.WriteString(strings.TrimSpace(strings.ReplaceAll(TextOf(Value(x, Text), Text), "\n", "⏎")))
			if x == nil {
				b.WriteString("<nil>")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// TestImportAllOrNothing: a bad row fails the import and leaves the table
// as it was, and says where the row came from.
func TestImportAllOrNothing(t *testing.T) {
	ctx := context.Background()
	db, _ := sql.Open("sqlite", filepath.Join(t.TempDir(), "t.db"))
	defer db.Close()
	db.Exec("create table t (id integer primary key, name text not null)")
	var b strings.Builder
	b.WriteString("id,name\n")
	for i := 1; i <= 1200; i++ {
		if i == 1100 {
			b.WriteString("1100,\n") // NULL into NOT NULL
			continue
		}
		b.WriteString(strconv.Itoa(i) + ",n\n")
	}
	r, _ := NewCSVReader(io.NopCloser(strings.NewReader(b.String())), ',')
	_, err := Import(ctx, db, Target{Table: "t", Columns: []string{"id", "name"}, Dialect: "sqlite"}, r, nil)
	if err == nil || !strings.Contains(err.Error(), "line 1002") || !strings.Contains(err.Error(), "NOT NULL") {
		t.Fatalf("error: %v", err)
	}
	var n int
	db.QueryRow("select count(*) from t").Scan(&n)
	if n != 0 {
		t.Errorf("%d rows kept from a failed import", n)
	}
}

func TestReadersRefuse(t *testing.T) {
	for name, in := range map[string]string{
		"empty csv":     "",
		"empty json":    "",
		"json scalar":   "42",
		"empty array":   "[]",
		"new key":       `{"a":1}` + "\n" + `{"b":2}`,
		"twice":         `{"a":1,"a":2}`,
		"short csv row": "a,b\n1\n",
	} {
		var r Reader
		var err error
		src := io.NopCloser(strings.NewReader(in))
		if strings.Contains(name, "csv") {
			r, err = NewCSVReader(src, ',')
		} else {
			r, err = NewJSONReader(src)
		}
		for err == nil {
			_, err = r.Next()
		}
		if err == io.EOF {
			t.Errorf("%s: read without an error", name)
		}
	}
}

func TestCSVBOMAndMatch(t *testing.T) {
	r, err := NewCSVReader(io.NopCloser(strings.NewReader("\ufeffID, Name ,extra\n1,a,x\n")), ',')
	if err != nil {
		t.Fatal(err)
	}
	cols, un := Match(r.Columns(), []string{"id", "name"})
	if cols[0] != "id" || cols[1] != "name" || cols[2] != "" || len(un) != 1 || un[0] != "extra" {
		t.Errorf("%q %q", cols, un)
	}
}

func FuzzCSVReader(f *testing.F) {
	f.Add("a,b\n1,\"x\ny\"\n")
	f.Fuzz(func(t *testing.T, s string) {
		r, err := NewCSVReader(io.NopCloser(strings.NewReader(s)), ',')
		for i := 0; err == nil && i < 1000; i++ {
			_, err = r.Next()
		}
	})
}

func FuzzJSONReader(f *testing.F) {
	f.Add(`[{"a":1,"b":{"c":[1]}},{"a":null}]`)
	f.Add(`{"a":"x"}` + "\n" + `{"a":2.5e10}`)
	f.Fuzz(func(t *testing.T, s string) {
		r, err := NewJSONReader(io.NopCloser(strings.NewReader(s)))
		for i := 0; err == nil && i < 1000; i++ {
			_, err = r.Next()
		}
	})
}

func FuzzParquetReader(f *testing.F) {
	var b bytes.Buffer
	w, _ := New(Parquet, &b, Options{})
	w.Begin(cols)
	for _, r := range rows {
		w.Row(r)
	}
	w.End()
	f.Add(b.Bytes())
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := newParquetReader(bytes.NewReader(data), io.NopCloser(nil), int64(len(data)))
		for i := 0; err == nil && i < 1000; i++ {
			_, err = r.Next()
		}
	})
}

func TestParquetTypes(t *testing.T) {
	var b bytes.Buffer
	w, _ := New(Parquet, &b, Options{})
	w.Begin(cols)
	for _, r := range rows {
		if err := w.Row(r); err != nil {
			t.Fatal(err)
		}
	}
	w.End()
	r, err := newParquetReader(bytes.NewReader(b.Bytes()), io.NopCloser(nil), int64(b.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Columns(), ",") != "id,name,price,paid,at,day,blob,doc,id_2" {
		t.Errorf("columns %v", r.Columns())
	}
	got, _ := r.Next()
	at := rows[0][4].(time.Time)
	if got[0] != int64(1) || got[2] != "10.50" || got[3] != true || !got[4].(time.Time).Equal(at) ||
		got[5].(time.Time).Format("2006-01-02") != "2026-12-12" || !bytes.Equal(got[6].([]byte), []byte{0, 255}) || got[8] != int64(7) {
		t.Errorf("%#v", got)
	}
	got, _ = r.Next()
	if got[4] != nil || got[1] != rows[1][1] {
		t.Errorf("%#v", got)
	}
	if _, err := r.Next(); err != io.EOF {
		t.Errorf("after the last row: %v", err)
	}
}
