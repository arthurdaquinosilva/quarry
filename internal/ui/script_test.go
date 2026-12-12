package ui

import (
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/profile"
)

func TestScriptRunsInOrder(t *testing.T) {
	m := press(demoModel(t, 140, 40),
		"type:create temp table s(x int);\ninsert into s values (1), (2), (3);\nupdate s set x = x * 10 where x > 1;\nselect x from s order by x;", "alt+r")
	q := m.(Model).q()
	if q.err != nil {
		t.Fatal(q.err)
	}
	if q.res == nil || q.res.Len() != 3 {
		t.Fatalf("the last statement's rows are not shown:\n%s", frame(m))
	}
	if v, _ := q.res.Row(2); v[0].Text != "30" {
		t.Errorf("last row %v", v[0].Text)
	}
	if n := len(q.script.steps); n != 3 {
		t.Errorf("%d steps", n)
	}
	// A script that ends in a write shows each statement.
	d := press(demoModel(t, 140, 40), "type:create temp table s(x int); insert into s values (1), (2); delete from s where x = 1;", "f6")
	f := frame(d)
	for _, want := range []string{"✓ 3 statements", "3 rows changed", "CREATE", "INSERT", "2 rows", "DELETE", "1 row "} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
}

func TestScriptStopsAtError(t *testing.T) {
	m := press(demoModel(t, 140, 40), "type:create temp table s(x int);\ninsert into s values (1);\nselec x from s;\ninsert into s values (2);", "alt+r")
	q := m.(Model).q()
	if q.err == nil || len(q.script.steps) != 2 {
		t.Fatalf("err %v, %d steps", q.err, len(q.script.steps))
	}
	f := frame(m)
	if !strings.Contains(f, "statement 3 of 4 failed") || !strings.Contains(f, "The 2 statements before it ran and are kept") {
		t.Errorf("frame:\n%s", f)
	}
	if !strings.HasPrefix(q.ran.Text, "selec") {
		t.Errorf("marks %q", q.ran.Text)
	}
	// The fourth never ran: in the same session, s holds one row.
	r := press(m, "type:\nselect count(*) from s;", "ctrl+r")
	rq := r.(Model).q()
	if rq.res == nil {
		t.Fatalf("count did not run: %v", rq.err)
	}
	if v, _ := rq.res.Row(0); v[0].Text != "1" {
		t.Errorf("s holds %s rows", v[0].Text)
	}
}

func TestScriptAsksOnce(t *testing.T) {
	p := demoProfile(t)
	p.Name, p.Env = "shop-prod", profile.Production
	m := press(demoModelAs(t, 140, 40, p), "type:select 1; update products set stock = stock; delete from reviews; insert into categories(name) values ('x');", "alt+r")
	qu := m.(Model).question
	if qu == nil || !strings.Contains(qu.msg, "PRODUCTION (shop-prod): 3 of the 4 statements write.") || !strings.Contains(qu.msg, "2 statements destroy data") {
		t.Fatalf("question %+v", qu)
	}
	if n := press(m, "n"); n.(Model).q().script != nil {
		t.Error("n ran it")
	}
	ro := demoProfile(t)
	ro.ReadOnly = true
	r := press(demoModelAs(t, 140, 40, ro), "type:select 1; drop table reviews;", "alt+r")
	if !strings.Contains(r.(Model).note, "read-only") || r.(Model).q().script != nil {
		t.Errorf("read-only ran a writing script: %q", r.(Model).note)
	}
}
