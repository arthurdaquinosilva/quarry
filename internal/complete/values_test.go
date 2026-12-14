package complete

import (
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

func TestValueSlot(t *testing.T) {
	c := &db.Catalog{Current: "public", Schemas: []*db.Schema{{Name: "public", Tables: []*db.Table{
		{Schema: "public", Name: "orders", Columns: []db.Column{{Name: "id"}, {Name: "status"}}},
	}}}}
	for stmt, want := range map[string]string{
		"select * from orders where status = 'sh":             "status/sh",
		"select * from orders o where o.status <> '":          "status/",
		"select * from orders where status in ('new', 'pa":    "status/pa",
		"update orders set note = 1 where status != 'it''s ":  "status/it's ",
		"select * from orders where status = 'new' and id = ": "",
		"select * from orders where nope = 'x":                "",
		"select 'abc":                                         "",
	} {
		s, ok := ValueSlot(c, sqltext.Postgres, stmt, len(stmt))
		got := ""
		if ok {
			got = s.Column + "/" + s.Typed
		}
		if got != want {
			t.Errorf("%q: %q, want %q", stmt, got, want)
		}
	}
	items := ValueItems([]string{"new", "paid", "o'brien"}, "")
	if len(items) != 3 || items[2].Insert != "o''brien'" {
		t.Errorf("%+v", items)
	}
	if items := ValueItems([]string{"new", "paid"}, "P"); len(items) != 1 || items[0].Label != "paid" {
		t.Errorf("%+v", items)
	}
}

func FuzzValueSlot(f *testing.F) {
	c := &db.Catalog{Current: "public", Schemas: []*db.Schema{{Name: "public", Tables: []*db.Table{
		{Schema: "public", Name: "t", Columns: []db.Column{{Name: "a"}}},
	}}}}
	f.Add("select * from t where a in ('x', '", 5)
	f.Fuzz(func(t *testing.T, s string, pos int) {
		for _, d := range []sqltext.Dialect{sqltext.Postgres, sqltext.MySQL, sqltext.SQLite} {
			ValueSlot(c, d, s, pos)
		}
	})
}
