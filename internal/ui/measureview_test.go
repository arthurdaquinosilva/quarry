package ui

import (
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/profile"
)

const byStatus = "type:select * from orders where status = 'nope' order by placed_at desc limit 20;"

func TestMeasureView(t *testing.T) {
	m := press(demoModel(t, 130, 40), byStatus, "ctrl+f", "m")
	f := frame(m)
	for _, want := range []string{"Measure", "as written", "common", "rare", "Usually", "Calls/s a core", "How far to trust this", "read-only"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	// c goes back to the report, m measures again, e to the editor.
	if c := press(m, "c").(Model); c.plan.measuring || !strings.Contains(frame(c), "not run") {
		t.Errorf("c:\n%s", frame(c))
	}
	if a := press(m, "down", "down", "m").(Model); !a.plan.measuring || a.plan.measured == nil || a.plan.mcur.Pos != 0 {
		t.Error("m did not measure again")
	}
	if x := press(m, "x").(Model); x.plan.measuring || x.plan.p == nil {
		t.Errorf("x did not explain: %v", x.plan.err)
	}
	// The tab still runs statements.
	if q := press(m, "e", "ctrl+r").(Model).q(); q.err != nil || q.res == nil {
		t.Errorf("run after: %v", q.err)
	}
}

func TestMeasureAsksOnProduction(t *testing.T) {
	m := press(demoModel(t, 120, 40), byStatus, "ctrl+f").(Model)
	m.prof.Env = profile.Production
	asked := press(m, "m").(Model)
	if asked.question == nil || asked.plan.measuring || !strings.Contains(asked.question.msg, "PRODUCTION") {
		t.Fatalf("did not ask: %+v", asked.question)
	}
	if no := press(asked, "n").(Model); no.plan.measuring {
		t.Error("n measured")
	}
	if yes := press(asked, "y").(Model); yes.plan.measured == nil {
		t.Error("y did not measure")
	}
}

func TestMeasureRefusesWrites(t *testing.T) {
	m, _ := writableModel(t)
	m = press(m, "type:delete from customers where id = 3;", "ctrl+f", "m")
	if mm := m.(Model); mm.plan.measuring || !strings.Contains(mm.note, "only a statement that reads") {
		t.Errorf("note %q", mm.note)
	}
	m = press(demoModel(t, 120, 40), "type:select load_extension('x') from orders;", "ctrl+f", "m")
	if f := frame(m); !strings.Contains(f, "may do more than read") {
		t.Errorf("\n%s", f)
	}
}
