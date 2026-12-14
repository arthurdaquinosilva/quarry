package ui

import (
	"strings"
	"testing"
)

func TestSchemaMap(t *testing.T) {
	m := press(toTable(t, press(demoModel(t, 140, 36), "esc", "2"), "orders"), "m")
	s := m.(Model).erMap
	if s == nil || s.selected() == nil || s.selected().Name != "orders" {
		t.Fatalf("no map on orders: %+v", s)
	}
	f := frame(m)
	for _, want := range []string{"Schema map", "◂ customers", "▸ order_items", "References", "Referenced by"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	if s.col == 0 {
		t.Error("orders references customers, so it is not in the first column")
	}
	m = press(m, "enter")
	if m.(Model).erMap != nil || m.(Model).er == nil || m.(Model).er.center.Name != "orders" {
		t.Error("enter did not open the relations of orders")
	}
	m = press(m, "esc", "m", "esc")
	if m.(Model).erMap != nil {
		t.Error("esc did not close the map")
	}
}
