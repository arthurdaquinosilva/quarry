package complete

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/demo"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

func shop(t *testing.T) *db.Catalog {
	path := filepath.Join(t.TempDir(), "shop.db")
	if err := demo.Create(path); err != nil {
		t.Fatal(err)
	}
	tg, _ := conn.Parse("sqlite:" + path)
	d, err := db.Open(context.Background(), tg, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	c, err := d.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// suggest completes at the | in s.
func suggest(c *db.Catalog, s string) []string {
	pos := strings.Index(s, "|")
	var out []string
	for _, it := range Suggest(c, sqltext.SQLite, strings.Replace(s, "|", "", 1), pos) {
		out = append(out, it.Insert)
	}
	return out
}

func has(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestSuggest(t *testing.T) {
	c := shop(t)
	cases := []struct {
		src, want string
		first     bool // want must come first
	}{
		{"select * from ord|", "orders", false},
		{"select * from orders o, cust|", "customers", false},
		{"select o.| from orders o", "status", false},
		{"select o.tot| from orders o", "total_cents", true},
		{"select * from orders o join |", "customers c on c.id = o.customer_id", true},
		{"select * from orders o join |", "order_items oi on oi.order_id = o.id", false},
		{"select * from orders o join customers c on |", "c.id = o.customer_id", true},
		{"select * from order_items oi join orders o on |", "o.id = oi.order_id", true},
		{"select na| from customers", "name", true},
		{"select c.name from customers c where c.cou|", "country", true},
		{"select * from customers where cou|", "country", true},
		{"sel|", "select", true},
	}
	for _, cs := range cases {
		got := suggest(c, cs.src)
		if !has(got, cs.want) || (cs.first && (len(got) == 0 || got[0] != cs.want)) {
			t.Errorf("%q: got %q, want %q (first: %v)", cs.src, got, cs.want, cs.first)
		}
	}
}

func TestAlias(t *testing.T) {
	taken := map[string]bool{"o": true}
	for _, c := range [][2]string{{"order_items", "oi"}, {"orders", "o2"}, {"Customers", "c"}, {"in_stock", "is_"}, {"other", "o3"}} {
		if got := Alias(c[0], taken); got != c[1] {
			t.Errorf("Alias(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}

func TestRefsWithSchemaAndQuotes(t *testing.T) {
	c := shop(t)
	refs := Refs(c, sqltext.SQLite, `select * from main."orders" as x join customers on true`)
	if len(refs) != 2 || refs[0].Alias != "x" || refs[1].Alias != "customers" {
		t.Errorf("refs = %+v", refs)
	}
}

func FuzzSuggest(f *testing.F) {
	f.Add("select o.| from orders o join customers c on ", 10)
	c := &db.Catalog{Schemas: []*db.Schema{{Name: "main", Tables: []*db.Table{{Schema: "main", Name: "t", Columns: []db.Column{{Name: "a"}}}}}}, Current: "main"}
	f.Fuzz(func(t *testing.T, s string, pos int) {
		Suggest(c, sqltext.Postgres, s, pos)
	})
}
