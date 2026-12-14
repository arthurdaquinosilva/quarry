package erd

import (
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/db"
)

func TestLayers(t *testing.T) {
	tb := func(name string, refs ...string) *db.Table {
		x := &db.Table{Schema: "s", Name: name}
		for _, r := range refs {
			x.FKs = append(x.FKs, db.ForeignKey{RefSchema: "s", RefTable: r})
		}
		return x
	}
	tables := []*db.Table{
		tb("order_items", "orders", "products"), tb("orders", "customers"), tb("customers"),
		tb("products", "categories"), tb("categories", "categories"), tb("a", "b"), tb("b", "a"), tb("elsewhere", "nope"),
	}
	ls := Layers(tables)
	at := map[string]int{}
	for i, col := range ls {
		for _, x := range col {
			at[x.Name] = i
		}
	}
	for name, want := range map[string]int{"customers": 0, "categories": 0, "elsewhere": 0, "orders": 1, "products": 1, "order_items": 2} {
		if at[name] != want {
			t.Errorf("%s in column %d, want %d", name, at[name], want)
		}
	}
	if len(at) != len(tables) {
		t.Errorf("%d of %d tables placed", len(at), len(tables))
	}
	if len(ls) != 3 || at["a"]+at["b"] != 1 {
		t.Errorf("a cycle ran away: %d %d", at["a"], at["b"])
	}
}
