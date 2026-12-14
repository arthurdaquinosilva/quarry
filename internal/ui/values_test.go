package ui

import "testing"

func TestValuesComplete(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select * from customers where country = 'G")
	q := m.(Model).q()
	if q.comp == nil || len(q.comp.items) == 0 || q.comp.items[0].Label != "GB" {
		t.Fatalf("no values: %+v", q.comp)
	}
	m = press(m, "tab")
	if got := m.(Model).q().ed.Text(); got != "select * from customers where country = 'GB'" {
		t.Errorf("accepted: %q", got)
	}
}
