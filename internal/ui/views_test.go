package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/settings"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"path/filepath"
)

func TestExplainShowsThePlan(t *testing.T) {
	m := press(demoModel(t, 140, 40), "type:select c.name, count(*) from orders o join customers c on c.id = o.customer_id group by c.name order by 2 desc;", "alt+e")
	mm := m.(Model)
	if mm.tab != tabPlan || mm.plan.p == nil {
		t.Fatalf("tab %v, err %v", mm.tab, mm.plan.err)
	}
	f := frame(m)
	for _, want := range []string{"SQLite EXPLAIN QUERY PLAN", "Scan", "Reads every row of"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	// The query tab is free again, and r explains once more.
	if mm.q().running {
		t.Error("the tab still runs")
	}
	if again := press(m, "r"); again.(Model).plan.p == nil {
		t.Error("r lost the plan")
	}
	if back := press(m, "e"); back.(Model).tab != tabQuery {
		t.Error("e does not go back to the editor")
	}
}

func TestExplainError(t *testing.T) {
	m := press(demoModel(t, 140, 40), "type:select nope from orders;", "alt+e")
	if m.(Model).plan.err == nil || !strings.Contains(frame(m), "no such column") {
		t.Errorf("\n%s", frame(m))
	}
}

func TestPlanTree(t *testing.T) {
	p, _ := plan.FromSQLite([]plan.SQLiteRow{{ID: 1, Parent: 0, Detail: "SCAN a"}, {ID: 2, Parent: 1, Detail: "SEARCH b USING INDEX i (x=?)"}, {ID: 3, Parent: 1, Detail: "SCAN c"}, {ID: 4, Parent: 0, Detail: "SCAN d"}})
	got := strings.Join(treePrefix(p), "|")
	if got != "|├ |│ ├ |│ └ |└ " {
		t.Errorf("%q", got)
	}
}

func TestSizesOnSQLite(t *testing.T) {
	m := press(demoModel(t, 140, 40), "esc", "4")
	f := frame(m)
	for _, want := range []string{"Sizes", "order_items", "Indexes", "SQLite runs inside quarry"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	d := press(m, "down")
	if !strings.Contains(frame(d), "on disk") {
		t.Errorf("no detail:\n%s", frame(d))
	}
}

// sessionsModel shows a server's sessions: one holding a lock, one
// waiting for it, one idle in a transaction, one idle.
func sessionsModel(t testing.TB) tea.Model {
	m := demoModel(t, 120, 40).(Model)
	pg := *m.db
	pg.Dialect = sqltext.Postgres
	m.db = &pg
	m.tab = tabActivity
	m.activity.at = time.Now()
	m.activity.paused = true
	list := []db.Backend{
		{ID: 41, User: "app", State: "idle", Since: 3 * time.Second, Xact: -1, Query: -1, Text: "select 1"},
		{ID: 77, User: "app", App: "billing", State: "active", Query: 12 * time.Second, Since: 12 * time.Second, Xact: 12 * time.Second,
			WaitType: "Lock", Wait: "transactionid", Blocked: []int64{52}, Text: "update orders set status = 'paid' where id = 9"},
		{ID: 52, User: "ana", App: "psql", State: "idle in transaction", Since: 4 * time.Minute, Xact: 5 * time.Minute, Query: 4 * time.Minute,
			WaitType: "Client", Wait: "ClientRead", Text: "update orders set status = 'void' where id = 9"},
		{ID: 60, User: "app", State: "active", Query: 2 * time.Second, Since: 2 * time.Second, Xact: 2 * time.Second, WaitType: "IO", Wait: "DataFileRead",
			Text: "select * from orders where placed_at > now() - interval '1 day'"},
		{ID: 99, Self: true, State: "active", Text: "select pid from pg_stat_activity"},
	}
	m.activity.list, m.activity.depth = arrange(list)
	return m
}

func TestSessionsTree(t *testing.T) {
	m := sessionsModel(t).(Model)
	var order []int64
	for _, b := range m.activity.list {
		order = append(order, b.ID)
	}
	if len(order) != 4 || order[0] != 52 || order[1] != 77 || m.activity.depth[1] != 1 || order[2] != 60 || order[3] != 41 {
		t.Fatalf("order %v depth %v", order, m.activity.depth)
	}
	f := frame(m)
	for _, want := range []string{"4 sessions", "1 waiting", "└ 77", "session 52", "Blocks session 77", "in transaction", "VACUUM cannot remove"} {
		if !strings.Contains(f, want) {
			t.Errorf("lacks %q:\n%s", want, f)
		}
	}
	w := press(m, "down")
	if !strings.Contains(frame(w), "Waits for a lock held by session 52") {
		t.Errorf("\n%s", frame(w))
	}
	k := press(w, "K")
	if q := k.(Model).question; q == nil || !strings.Contains(q.msg, "End session 77 (app, billing)") {
		t.Errorf("question %+v", q)
	}
}

// TestKeysWithoutAlt checks the keys that stand in for alt ones, which a
// macOS terminal sends only when Option is set to act as Meta.
func TestKeysWithoutAlt(t *testing.T) {
	sel := "type:select count(*) from orders;"
	for _, k := range []string{"ctrl+x", "f7"} {
		if m := press(demoModel(t, 120, 40), sel, k).(Model); m.tab != tabPlan || m.plan.p == nil {
			t.Errorf("%s did not explain: tab %v, err %v", k, m.tab, m.plan.err)
		}
	}
	m := press(demoModel(t, 120, 40), "type:select 1; select 2;", "ctrl+g")
	if q := m.(Model).q(); q.err != nil || q.res == nil {
		t.Errorf("ctrl+g did not run the script: %v", q.err)
	}
	h := press(demoModel(t, 120, 40), "ctrl+l")
	if h.(Model).hist == nil {
		t.Error("ctrl+l did not open the history")
	}
	if press(h, "ctrl+l").(Model).hist != nil {
		t.Error("ctrl+l did not close the history")
	}
	hm, _, _ := histModel(t)
	if s := press(hm, sel, "ctrl+s").(Model); s.prompt == nil {
		t.Errorf("ctrl+s did not ask for a name: %q", s.note)
	}
}

func TestViKeys(t *testing.T) {
	dir := t.TempDir()
	m := demoModel(t, 120, 40)
	mm := m.(Model)
	mm.opts.SettingsPath = filepath.Join(dir, "settings.toml")
	m = press(mm, "ctrl+v")
	if !m.(Model).set.Vi || !m.(Model).q().ed.Vi() {
		t.Fatal("ctrl+v did not turn vi keys on")
	}
	if s, err := settings.Load(filepath.Join(dir, "settings.toml")); err != nil || !s.Vi {
		t.Errorf("not saved: %+v %v", s, err)
	}
	if f := frame(m); !strings.Contains(f, "NORMAL") {
		t.Errorf("no mode shown:\n%s", f)
	}
	m = press(m, "i", "type:select 1 as one from orde")
	if m.(Model).q().comp == nil {
		t.Fatal("no completion while typing")
	}
	m = press(m, "esc", "d", "a", "w", "d", "a", "w")
	if q := m.(Model).q(); q.ed.Mode() != editor.Normal || q.comp != nil {
		t.Fatalf("esc with the list open: %v, list %v, %q", q.ed.Mode(), q.comp != nil, q.ed.Text())
	}
	m = press(m, "A", "type:;", "esc")
	if q := m.(Model).q(); q.ed.Mode() != editor.Normal || q.focus != focusEditor || q.ed.Text() != "select 1 as one;" {
		t.Fatalf("after typing: %v %v %q", q.ed.Mode(), q.focus, q.ed.Text())
	}
	m = press(m, "0", "w", "c", "w", "type:42", "esc", "ctrl+r")
	q := m.(Model).q()
	if q.ed.Text() != "select 42 as one;" || q.err != nil || q.res == nil {
		t.Fatalf("cw then run: %q %v", q.ed.Text(), q.err)
	}
	// In normal mode, letters are commands, not text, and open no
	// completion.
	m = press(m, "e")
	if m.(Model).q().comp != nil {
		t.Error("completion opened in normal mode")
	}
	// esc with nothing half typed leaves the editor, as without vi.
	if q := press(m, "esc").(Model).q(); q.focus != focusGrid {
		t.Error("esc in normal mode stayed in the editor")
	}
	if q := press(m, "d", "esc").(Model).q(); q.focus != focusEditor {
		t.Error("esc dropping a half command left the editor")
	}
	if m = press(m, "ctrl+v"); m.(Model).q().ed.Vi() {
		t.Error("ctrl+v did not turn vi keys off")
	}
}
