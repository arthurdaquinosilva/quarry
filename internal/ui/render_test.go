package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/connect"
	"github.com/arthurdaquinosilva/quarry/internal/demo"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/tuikit/frametest"
	"github.com/arthurdaquinosilva/tuikit/style"
)

// keyMsg turns a key name into the message a terminal sends.
func keyMsg(k string) tea.KeyMsg {
	named := map[string]tea.KeyType{
		"enter": tea.KeyEnter, "esc": tea.KeyEsc, "tab": tea.KeyTab, "up": tea.KeyUp, "down": tea.KeyDown,
		"left": tea.KeyLeft, "right": tea.KeyRight, "pgdown": tea.KeyPgDown, "pgup": tea.KeyPgUp, "backspace": tea.KeyBackspace,
		"ctrl+r": tea.KeyCtrlR, "ctrl+t": tea.KeyCtrlT, "ctrl+w": tea.KeyCtrlW, "ctrl+c": tea.KeyCtrlC, "ctrl+@": tea.KeyCtrlAt, "ctrl+o": tea.KeyCtrlO, "ctrl+u": tea.KeyCtrlU,
		"home": tea.KeyHome, "end": tea.KeyEnd, "space": tea.KeySpace, "f6": tea.KeyF6, "f7": tea.KeyF7,
		"ctrl+x": tea.KeyCtrlX, "ctrl+p": tea.KeyCtrlP, "ctrl+q": tea.KeyCtrlQ, "ctrl+v": tea.KeyCtrlV, "ctrl+g": tea.KeyCtrlG, "ctrl+l": tea.KeyCtrlL, "ctrl+s": tea.KeyCtrlS,
	}
	if strings.HasPrefix(k, "alt+") && len(k) == 5 {
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{rune(k[4])}, Alt: true}
	}
	for name, t := range map[string]tea.KeyType{
		"delete": tea.KeyDelete, "shift+tab": tea.KeyShiftTab, "ctrl+pgdown": tea.KeyCtrlPgDown, "ctrl+pgup": tea.KeyCtrlPgUp,
		"ctrl+home": tea.KeyCtrlHome, "ctrl+end": tea.KeyCtrlEnd, "ctrl+left": tea.KeyCtrlLeft, "ctrl+right": tea.KeyCtrlRight,
		"f1": tea.KeyF1, "f2": tea.KeyF2, "f3": tea.KeyF3, "f4": tea.KeyF4, "f5": tea.KeyF5, "f8": tea.KeyF8, "f9": tea.KeyF9,
		"ctrl+backspace": tea.KeyCtrlH, "ctrl+ ": tea.KeyCtrlAt, "ctrl+space": tea.KeyCtrlAt,
	} {
		named[name] = t
	}
	if t, ok := named[k]; ok {
		if t == tea.KeySpace {
			return tea.KeyMsg{Type: t, Runes: []rune{' '}}
		}
		return tea.KeyMsg{Type: t}
	}
	if c, ok := strings.CutPrefix(k, "ctrl+"); ok && len(c) == 1 && c[0] >= 'a' && c[0] <= 'z' {
		return tea.KeyMsg{Type: tea.KeyCtrlA + tea.KeyType(c[0]-'a')}
	}
	if len([]rune(k)) > 1 {
		panic("keyMsg: no key named " + k + "; type text with type:")
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}

// drive runs cmd and every command it leads to, delivering their
// messages, as the Bubble Tea runtime would, but skipping timers.
func drive(m tea.Model, cmd tea.Cmd) tea.Model {
	queue := []tea.Cmd{cmd}
	for steps := 0; len(queue) > 0 && steps < 5000; steps++ {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		msg := c()
		switch msg := msg.(type) {
		case nil, tea.QuitMsg:
		case tea.BatchMsg:
			queue = append(queue, msg...)
		default:
			if strings.Contains(strings.ToLower(fmt.Sprintf("%T", msg)), "blink") {
				continue
			}
			var next tea.Cmd
			m, next = m.Update(msg)
			queue = append(queue, next)
		}
	}
	return m
}

// press sends keys; "type:text" types text, a space as the space key.
func press(m tea.Model, keys ...string) tea.Model {
	for _, k := range keys {
		if text, ok := strings.CutPrefix(k, "type:"); ok {
			for _, r := range text {
				msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
				if r == ' ' {
					msg = keyMsg("space")
				}
				var cmd tea.Cmd
				m, cmd = m.Update(msg)
				m = drive(m, cmd)
			}
			continue
		}
		var cmd tea.Cmd
		m, cmd = m.Update(keyMsg(k))
		m = drive(m, cmd)
	}
	return m
}

var (
	demoOnce sync.Once
	demoPath string
)

// demoTarget makes the demo database once for all tests.
func demoTarget(t testing.TB) *conn.Target {
	demoOnce.Do(func() {
		dir, err := os.MkdirTemp("", "quarry-ui-test-*")
		if err != nil {
			panic(err)
		}
		demoPath = filepath.Join(dir, "shop.db")
		if err := demo.Create(demoPath); err != nil {
			panic(err)
		}
	})
	tg, _ := conn.Parse("sqlite:" + demoPath)
	return &tg
}

func TestMain(m *testing.M) {
	staticCursor = true
	code := m.Run()
	if demoPath != "" {
		os.RemoveAll(filepath.Dir(demoPath))
	}
	os.Exit(code)
}

// demoModel is quarry connected to the demo database, w×h.
func demoModel(t testing.TB, w, h int) tea.Model {
	return demoModelAs(t, w, h, demoProfile(t))
}

// demoProfile is the demo database as a connection named on the command
// line.
func demoProfile(t testing.TB) profile.Profile {
	return profile.Defaults(profile.Profile{URL: demoTarget(t).URL()})
}

// demoModelAs is quarry connected to the demo database as p.
func demoModelAs(t testing.TB, w, h int, p profile.Profile) tea.Model {
	var m tea.Model = New(Options{Version: "test", Start: &p, Tick: -1, Keychain: &secret.Memory{}})
	m, _ = m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	m = drive(m, m.Init())
	if m.(Model).state != connected {
		t.Fatalf("not connected: %v", m.(Model).connErr)
	}
	t.Cleanup(func() { m.(Model).Close() })
	return m
}

func frame(m tea.Model) string { return ansi.Strip(m.View()) }

// Every view must fill every terminal size exactly, in every theme.
func TestFramesFitTerminal(t *testing.T) {
	for _, cards := range style.CardStyles() {
		t.Run(cards, func(t *testing.T) {
			frametest.WithCards(t, cards)
			testFramesFitTerminal(t)
		})
	}
}

func testFramesFitTerminal(t *testing.T) {
	failing := func(context.Context, profile.Profile, string) (*connect.Conn, error) {
		return nil, fmt.Errorf("db.internal:5432: connection refused")
	}
	shop := profile.Defaults(profile.Profile{Name: "shop-prod", URL: "postgres://app@db.internal:5432/shop", Env: profile.Production, SSH: "me@bastion"})
	saved := []profile.Profile{shop, profile.Defaults(profile.Profile{Name: "crm", URL: "mysql://root@localhost/crm", Env: profile.Staging})}
	fromEnv := shop
	fromEnv.Password = profile.FromEnv
	cases := map[string]Options{
		"failed":   {Version: "test", Start: &fromEnv, Profiles: saved, Open: failing, Tick: -1},
		"password": {Version: "test", Start: &shop, Profiles: saved, Open: failing, Tick: -1, Keychain: &secret.Memory{}},
		"none":     {Version: "test", Tick: -1},
		"saved":    {Version: "test", Tick: -1, Profiles: saved},
	}
	// A connected model, in the states worth seeing.
	base := demoModel(t, 120, 40)
	states := map[string]tea.Model{
		"editor":   press(base, "type:select o.id, c.name, o.status, o.total_cents from orders o join customers c on c.id = o.customer_id;"),
		"schema":   press(base, "esc", "2", "down", "down", "down", "down"),
		"ddl":      press(base, "esc", "2", "down", "down", "down", "down", "d"),
		"complete": press(base, "type:select * from orders o join ", "ctrl+@"),
	}
	states["result"] = press(states["editor"], "ctrl+r", "right", "down")
	states["value"] = press(states["result"], "enter")
	states["sorted"] = press(states["result"], "s", "f")
	states["error"] = press(base, "type:select nope from orders;", "ctrl+r")
	states["script"] = press(demoModel(t, 120, 40), "type:create temp table s(x int); insert into s values (1), (2); update s set x = x + 1; select * from s;", "alt+r")
	states["script-done"] = press(demoModel(t, 120, 40), "type:create temp table s(x int); insert into s values (1), (2); update s set x = x + 1;", "alt+r")
	states["script-error"] = press(demoModel(t, 120, 40), "type:create temp table s(x int); insert into s values (1); selec x from s; select 1;", "alt+r")
	states["plan"] = press(demoModel(t, 120, 40), "type:select c.name, count(*) from orders o join customers c on c.id = o.customer_id group by c.name order by 2 desc;", "alt+e")
	states["plan-error"] = press(demoModel(t, 120, 40), "type:select nope from orders;", "alt+e")
	states["check"] = press(demoModel(t, 120, 40), "type:select * from customers where country = 'BR' order by created_at desc limit 20;", "f9")
	states["check-good"] = press(demoModel(t, 120, 40), "type:select * from orders where id = 42;", "f9")
	states["measure"] = press(demoModel(t, 120, 40), "type:select * from orders where status = 'pending' order by placed_at desc limit 20;", "f9", "m")
	states["measure-one"] = press(demoModel(t, 120, 40), "type:select * from orders where id = 42;", "f9", "m", "down")
	states["measure-error"] = press(demoModel(t, 120, 40), "type:select load_extension('x') from orders;", "f9", "m")
	states["check-write"] = press(demoModel(t, 120, 40), "type:delete from customers where id = 3;", "f9", "down")
	states["check-error"] = press(demoModel(t, 120, 40), "type:select nope from orders;", "f9")
	states["sizes"] = press(demoModel(t, 120, 40), "esc", "4")
	states["sessions"] = sessionsModel(t)
	hm, _, _ := histModel(t)
	em, _ := privateDemo(t, false)
	em = press(gridOn(em, "select id, name, email from customers order by id;"), "l", "c", "ctrl+u", "type:Ada Lovelace", "enter", "down", "D", "down", "l", "N")
	states["edits"] = em
	er, _ := privateDemo(t, false)
	states["edits-review"] = press(gridOn(er, "select id, name, email from customers order by id;"), "l", "c", "ctrl+u", "type:Ada", "enter", "w")
	cm, _ := compareModel(t)
	states["diff"] = press(pick(press(cm, "esc", "2", "="), "next"), "enter", "down")
	cm2, _ := compareModel(t)
	states["diff-picker"] = press(cm2, "esc", "2", "=")
	states["relations"] = press(toTable(t, press(demoModel(t, 120, 30), "esc", "2"), "orders"), "r")
	states["relations-leaf"] = press(toTable(t, press(demoModel(t, 120, 30), "esc", "2"), "order_items"), "r", "down")
	states["export"] = press(demoModel(t, 120, 30), "type:select * from customers;", "ctrl+r", "x")
	states["history"] = press(hm, "type:select 1;", "ctrl+r", "e", "alt+h")
	states["exec"] = press(base, "type:update products set stock = stock where id = 1;", "ctrl+r")
	pm, _ := writableModel(t)
	states["preview"] = press(pm, "type:update customers set name = upper(name) where id <= 3;", "ctrl+r")
	pm2, _ := writableModel(t)
	states["preview-delete"] = press(pm2, "type:delete from orders where id <= 3;", "ctrl+r")
	states["profile"] = press(demoModel(t, 120, 40), "type:select id, country from customers;", "ctrl+r", "l", "p")
	states["top"] = press(demoModel(t, 120, 40), "esc", "4", "t")
	states["map"] = press(toTable(t, press(demoModel(t, 120, 30), "esc", "2"), "orders"), "m")
	states["palette"] = press(demoModel(t, 120, 40), "ctrl+p", "type:run")
	vm := demoModel(t, 120, 40)
	states["vi"] = press(vm, "ctrl+v", "i", "type:select id,\n  name from customers;", "esc", "k", "V", "j")
	for _, theme := range style.Names() {
		frametest.WithTheme(t, theme, termenv.TrueColor)
		for _, sz := range frametest.Sizes {
			check := func(name string, m tea.Model) {
				m, _ = m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
				f := m.View()
				frametest.Check(t, fmt.Sprintf("%s/%s/%dx%d", theme, name, sz[0], sz[1]), f, sz[0], sz[1])
				if theme == "mono" {
					frametest.NoColour(t, name, f)
				}
				if strings.Contains(f, ":pw@") {
					t.Fatalf("%s: password drawn", name)
				}
			}
			for name, opts := range cases {
				var m tea.Model = New(opts)
				m = drive(m, m.Init())
				for _, key := range []string{"1", "2", "3", "4", "5", "?"} {
					check(name+"/"+key, press(m, key))
				}
			}
			for name, m := range states {
				check(name, m)
			}
			check("help", press(base, "esc", "?"))
		}
	}
}

func TestHeader(t *testing.T) {
	m := demoModel(t, 140, 30)
	top := strings.Split(frame(m), "\n")[1]
	for _, want := range []string{"SQLite 3.", "sqlite · shop.db", "● connected"} {
		if !strings.Contains(top, want) {
			t.Errorf("header %q lacks %q", top, want)
		}
	}
	var none tea.Model = New(Options{})
	none, _ = none.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	if !strings.Contains(frame(none), "not connected") || !strings.Contains(frame(none), "no saved connections") || !strings.Contains(frame(none), "quarry --demo") {
		t.Errorf("not connected:\n%s", frame(none))
	}
}

func TestTabClicks(t *testing.T) {
	m := New(Options{})
	m.w = 120
	for i, sp := range m.header().Layout(120) {
		got, _ := m.Update(tea.MouseMsg{X: sp.X, Y: 2, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if got.(Model).tab != tab(i) {
			t.Errorf("clicking %q selected tab %d", sp.Label, got.(Model).tab)
		}
	}
}

func TestRunAndStream(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select id, status from orders order by id;", "ctrl+r")
	f := frame(m)
	if !strings.Contains(f, "1–") || !strings.Contains(f, "of 1,000+") {
		t.Fatalf("first batch:\n%s", f)
	}
	m = press(m, "end")
	f = frame(m)
	if !strings.Contains(f, "of 24,000") || strings.Contains(f, "24,000+") || !strings.Contains(f, "24000  ") {
		t.Fatalf("after end:\n%s", f)
	}
	// Back in the editor, the text is still there.
	m = press(m, "esc")
	if m.(Model).q().focus != focusEditor || !strings.Contains(frame(m), "select id, status") {
		t.Error("esc did not return to the editor")
	}
}

func TestCtrlCKeepsRowsThatCame(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select * from order_items;", "ctrl+r", "ctrl+c")
	f := frame(m)
	if !strings.Contains(f, "of 1,000+") || !strings.Contains(f, "stopped") || !strings.Contains(f, "cancelled") {
		t.Fatalf("after ctrl+c:\n%s", f)
	}
	m = press(m, "down")
	if mm := m.(Model); mm.q().res.Len() != 1000 || mm.q().row.Pos != 1 {
		t.Error("rows lost after ctrl+c")
	}
}

func TestDangerAsks(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:delete from reviews;", "ctrl+r")
	if f := frame(m); !strings.Contains(f, "DELETE has no WHERE") {
		t.Fatalf("no question:\n%s", f)
	}
	m = press(m, "n")
	if q := m.(Model).q(); q.res != nil || q.running {
		t.Fatal("ran without a yes")
	}
	m = press(m, "esc", "ctrl+r", "y")
	if f := frame(m); !strings.Contains(f, "6,000 rows deleted") {
		t.Errorf("after yes:\n%s", f)
	}
}

func TestSortAndFilter(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select id, total_cents from orders;", "ctrl+r", "right", "s", "s")
	f := frame(m)
	if !strings.Contains(f, "total_cents ▼") {
		t.Fatalf("not sorted:\n%s", f)
	}
	m = press(m, "/", "type:id < 10", "enter")
	f = frame(m)
	if !strings.Contains(f, "Result where id < 10") || !strings.Contains(f, "1–9 of 9") {
		t.Errorf("not filtered:\n%s", f)
	}
}

func TestCompletionJoins(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select * from orders o join ", "ctrl+@")
	if f := frame(m); !strings.Contains(f, "customers c on c.id = o.customer_id") {
		t.Fatalf("no join offered:\n%s", f)
	}
	m = press(m, "enter")
	if got := m.(Model).q().ed.Text(); got != "select * from orders o join customers c on c.id = o.customer_id" {
		t.Errorf("accepted: %q", got)
	}
	// Typing a column prefix after an alias offers its columns; enter
	// ends the line rather than accepting a list nobody asked for.
	m = press(m, "type: where o.sta")
	if f := frame(m); !strings.Contains(f, "status") || m.(Model).q().comp == nil {
		t.Errorf("no columns offered:\n%s", f)
	}
	m = press(m, "enter")
	if got := m.(Model).q().ed.Text(); !strings.HasSuffix(got, "o.sta\n") {
		t.Errorf("enter accepted an unasked completion: %q", got)
	}
	m = press(m, "type:and o.sta", "tab")
	if got := m.(Model).q().ed.Text(); !strings.HasSuffix(got, "and o.status") {
		t.Errorf("tab did not accept: %q", got)
	}
}

func TestHostileDataIsShownNotObeyed(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select name from customers where id = 1337;", "ctrl+r")
	raw := m.View()
	if strings.Contains(raw, "\x1b]0;") || strings.Contains(raw, "\x07") {
		t.Fatal("the terminal escape in a value reached the screen")
	}
	if !strings.Contains(frame(m), "Mallory ␛]0;pwned␇") {
		t.Errorf("hostile value not shown:\n%s", frame(m))
	}
}

func TestSchemaBrowse(t *testing.T) {
	m := press(demoModel(t, 120, 40), "esc", "2")
	f := frame(m)
	for _, want := range []string{"▾ main", "orders", "24,000", "customer_totals"} {
		if !strings.Contains(f, want) {
			t.Errorf("schema lacks %q:\n%s", want, f)
		}
	}
	// orders is the fifth table: categories, customer_totals, customers,
	// order_items, orders.
	m = press(m, "down", "down", "down", "down", "down")
	f = frame(m)
	if !strings.Contains(f, "Referenced by") || !strings.Contains(f, "customer_id → customers (id)") {
		t.Errorf("detail:\n%s", f)
	}
	m = press(m, "d")
	if f := frame(m); !strings.Contains(strings.ToLower(f), "create index orders_customer") {
		t.Errorf("DDL:\n%s", f)
	}
	m = press(m, "enter")
	if mm := m.(Model); mm.tab != tabQuery || !strings.Contains(frame(m), "select * from orders") || mm.q().res == nil {
		t.Errorf("browse:\n%s", frame(m))
	}
}

func TestAltSwitchesViewsWhileTyping(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select 2")
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2"), Alt: true})
	if mm := m.(Model); mm.tab != tabSchema || mm.q().ed.Text() != "select 2" {
		t.Errorf("alt+2: tab %d, text %q", mm.tab, mm.q().ed.Text())
	}
}

func TestTabs(t *testing.T) {
	m := press(demoModel(t, 120, 40), "type:select 1;", "ctrl+t", "type:select 2;")
	mm := m.(Model)
	if len(mm.queries) != 2 || mm.qi != 1 || !strings.Contains(frame(m), "‹ 2 of 2 ›") {
		t.Fatalf("tabs: %d, active %d", len(mm.queries), mm.qi)
	}
	m = press(m, "ctrl+r")
	if mm := m.(Model); mm.q().res == nil || mm.q().sess == nil {
		t.Fatal("the new tab did not run")
	}
	m = press(m, "ctrl+w")
	if mm := m.(Model); len(mm.queries) != 1 || mm.q().ed.Text() != "select 1;" {
		t.Errorf("after close: %d tabs, %q", len(mm.queries), mm.q().ed.Text())
	}
}
