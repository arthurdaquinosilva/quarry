package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/check"
)

const slowQuery = "type:select * from customers where country = 'BR' order by created_at desc limit 20;"

func TestCheckView(t *testing.T) {
	for _, k := range []string{"ctrl+f", "f9", "alt+c"} {
		m := press(demoModel(t, 120, 40), slowQuery, k)
		f := frame(m)
		for _, want := range []string{"Risky", "not run", "Reads all 2,400 rows of customers", "CREATE INDEX customers_country_created_at", "What this report cannot see"} {
			if !strings.Contains(f, want) {
				t.Errorf("%s lacks %q:\n%s", k, want, f)
			}
		}
	}
	m := press(demoModel(t, 120, 40), slowQuery, "f9")
	// c shows the plan behind it, and c again the report.
	p := press(m, "c")
	if f := frame(p); !strings.Contains(f, "Scan") || strings.Contains(f, "Risky") {
		t.Errorf("no plan:\n%s", f)
	}
	if f := frame(press(p, "c")); !strings.Contains(f, "Risky") {
		t.Errorf("no way back:\n%s", f)
	}
	// f opens the fix in a tab, and does not run it.
	fx := press(m, "f").(Model)
	if q := fx.q(); fx.tab != tabQuery || !strings.HasPrefix(q.ed.Text(), "CREATE INDEX") || q.res != nil || q.running {
		t.Errorf("f: tab %v, %q", fx.tab, q.ed.Text())
	}
	// x runs a read for real.
	if x := press(m, "x").(Model); x.plan.checking || x.plan.p == nil {
		t.Errorf("x did not explain: %v", x.plan.err)
	}
}

// TestCheckNeverRuns checks a write without writing, and refuses to run it.
func TestCheckNeverRuns(t *testing.T) {
	m, _ := writableModel(t)
	m = press(m, "type:delete from customers where id = 3;", "f9")
	if r := m.(Model).plan.report; r == nil || r.Write != "DELETE" || r.Verdict != check.Warn {
		t.Fatalf("report %+v, %v", r, m.(Model).plan.err)
	}
	m = press(m, "x")
	if mm := m.(Model); !mm.plan.checking || !strings.Contains(mm.note, "it writes") {
		t.Errorf("x on a write: %q", mm.note)
	}
	var n int
	if err := m.(Model).db.Pool().QueryRow("select count(*) from customers where id = 3").Scan(&n); err != nil || n != 1 {
		t.Errorf("customer 3 is gone: %d %v", n, err)
	}
}

func TestCheckNarrowShowsTheFix(t *testing.T) {
	m := press(demoModel(t, 120, 40), slowQuery, "f9")
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if f := frame(m); !strings.Contains(f, "CREATE INDEX") || !strings.Contains(f, "pgdn more") {
		t.Errorf("\n%s", f)
	}
	if f := frame(press(m, "pgdown", "pgdown", "pgdown")); !strings.Contains(f, "serves the ORDER BY as well") {
		t.Errorf("pgdn:\n%s", f)
	}
}

func TestCheckParamsAndOthers(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select * from orders where id = :id;", "f9")
	if m.(Model).prompt == nil {
		t.Fatal("did not ask for :id")
	}
	m = press(m, "type:42", "enter")
	if r := m.(Model).plan.report; r == nil || r.Verdict != check.Good {
		t.Errorf("report %+v, %v", r, m.(Model).plan.err)
	}
	m = press(demoModel(t, 120, 40), "type:drop table orders;", "f9")
	if f := frame(m); !strings.Contains(f, "DROP cannot be checked") {
		t.Errorf("\n%s", f)
	}
}

// TestCheckKeyAnywhere checks ctrl+f where the editor or a list could take
// it: vi's normal mode, the completion list, the result.
func TestCheckKeyAnywhere(t *testing.T) {
	for name, keys := range map[string][]string{
		"vi normal": {"ctrl+v", "i", "type:select * from orders where id = 1;", "esc", "ctrl+f"},
		"list open": {"type:select * from orde", "ctrl+space", "tab", "type: o where o.id = 1 and o.sta", "ctrl+space", "ctrl+f"},
		"result":    {"type:select * from orders where id = 1;", "ctrl+r", "ctrl+f"},
		"palette":   {"type:select * from orders where id = 1;", "ctrl+p", "type:check the statement", "enter"},
	} {
		if m := press(demoModel(t, 120, 40), keys...).(Model); m.tab != tabPlan || !m.plan.checking {
			t.Errorf("%s: no check (tab %v, note %q)", name, m.tab, m.note)
		}
	}
}
