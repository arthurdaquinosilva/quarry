package ui

import (
	"github.com/arthurdaquinosilva/quarry/internal/history"
	tea "github.com/charmbracelet/bubbletea"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/tuikit/ansisvg"
	"github.com/arthurdaquinosilva/tuikit/style"
)

// shots are the screens docs/ shows, as keys pressed from the start.
var shots = []struct{ file, title string }{
	{"query", "quarry: a query, streaming"},
	{"complete", "quarry: completing a join along a foreign key"},
	{"schema", "quarry: a table's structure"},
	{"ddl", "quarry: a table's DDL"},
	{"danger", "quarry: asking before a DELETE without WHERE"},
	{"value", "quarry: a value in full"},
	{"connections", "quarry: saved connections, production first"},
	{"script", "quarry: a script, run statement by statement"},
	{"plan", "quarry: EXPLAIN ANALYZE, the slow step and why"},
	{"activity", "quarry: who blocks whom"},
	{"edits", "quarry: changes queued in the grid"},
	{"review", "quarry: the changes as SQL, one transaction"},
	{"history", "quarry: history and saved queries"},
	{"relations", "quarry: a table's relations, column to column"},
	{"compare", "quarry: two schemas compared, and the migration"},
}

var shotKeys = map[string][]string{
	"query": {"type:select o.id, c.name, c.country, o.status, o.placed_at, o.total_cents / 100.0 as total", "enter",
		"type:from orders o", "enter", "type:join customers c on c.id = o.customer_id", "enter", "type:where o.status = 'delivered';",
		"ctrl+r", "right", "right", "down", "down", "down"},
	"complete": {"type:select *", "enter", "type:from orders o", "enter", "type:join ", "ctrl+@"},
	"schema":   {"esc", "2", "down", "down", "down", "down", "down"},
	"ddl":      {"esc", "2", "down", "down", "down", "down", "down", "d"},
	"danger":   {"type:delete from reviews;", "ctrl+r"},
	"edits": {"type:select id, name, email, country from customers order by id;", "ctrl+r", "l", "c", "ctrl+u", "type:Ada Lovelace", "enter",
		"down", "down", "D", "down", "down", "l", "l", "c", "ctrl+u", "type:PT", "enter", "down"},
	"review": {"type:select id, name, email, country from customers order by id;", "ctrl+r", "l", "c", "ctrl+u", "type:Ada Lovelace", "enter",
		"down", "down", "D", "down", "down", "l", "l", "c", "ctrl+u", "type:PT", "enter", "w"},
	"value": {"type:select id, rating, body from reviews where body like 'Great%';", "ctrl+r", "right", "right", "enter"},
	"script": {"type:create temp table restock as select id, stock from products where stock < 20;", "enter",
		"type:update products set stock = stock + 50 where id in (select id from restock);", "enter",
		"type:insert into categories (name) values ('Clearance');", "enter",
		"type:delete from restock where stock > 10;", "alt+r"},
}

// pgPlanModel shows a real PostgreSQL plan: a join that sorts on disk.
func pgPlanModel(t testing.TB, w, h int) tea.Model {
	data, err := os.ReadFile("../plan/testdata/pg-join.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.FromPostgres(data)
	if err != nil {
		t.Fatal(err)
	}
	m := demoModel(t, w, h).(Model)
	m.tab = tabPlan
	stmt := "select c.name, sum(o.total) from orders o join customers c on c.id = o.customer_id where c.country = 'PT' group by c.name order by 2 desc;"
	m, _ = m.updatePlan(planMsg{tab: m.plan.tab, stmt: stmt, p: p})
	m.plan.stmt = stmt
	m, _ = m.updatePlan(planMsg{tab: m.plan.tab, stmt: stmt, p: p})
	return m
}

// savedModel is quarry started without a connection, with some saved.
func savedModel(t testing.TB, w, h int) tea.Model {
	ps := []profile.Profile{
		{Name: "shop-prod", URL: "postgres://app@db.internal:5432/shop?sslmode=verify-full", Env: profile.Production, SSH: "me@bastion.example.com"},
		{Name: "shop-staging", URL: "postgres://app@staging.internal:5432/shop", Env: profile.Staging},
		{Name: "analytics", URL: "mysql://reader@warehouse.internal:3306/events?tls=true", Env: profile.Production, ReadOnly: true},
		{Name: "local", URL: "postgres://me@localhost:5432/shop", Env: profile.Development},
		{Name: "fixtures", URL: "sqlite:testdata/shop.db", Env: profile.Local},
	}
	for i := range ps {
		ps[i] = profile.Defaults(ps[i])
	}
	var m tea.Model = New(Options{Version: "test", Tick: -1, Profiles: ps, ProfilesPath: "~/.config/quarry/connections.toml"})
	m, _ = m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

// TestScreenshots writes docs/*.svg from the demo database when
// QUARRY_SCREENSHOTS names a directory (make screenshots), and the plain
// text of each when QUARRY_FRAMES is set.
func TestScreenshots(t *testing.T) {
	dir := os.Getenv("QUARRY_SCREENSHOTS")
	if dir == "" {
		t.Skip("set QUARRY_SCREENSHOTS=dir to write screenshots")
	}
	lipgloss.SetColorProfile(termenv.TrueColor)
	style.Set("dark")
	for _, sh := range shots {
		var m tea.Model
		switch sh.file {
		case "connections":
			m = savedModel(t, 130, 38)
		case "plan":
			m = pgPlanModel(t, 130, 38)
		case "history":
			hm, _, saved := histModel(t)
			history.Save(saved, "top customers by revenue", "select c.name, sum(o.total_cents) / 100.0 as revenue\nfrom customers c\njoin orders o on o.customer_id = c.id\ngroup by c.name\norder by revenue desc\nlimit 10;")
			hm, _ = hm.Update(tea.WindowSizeMsg{Width: 130, Height: 38})
			for _, q := range []string{"select count(*) from orders where status = 'paid';", "select * from customers where country = 'JP';", "select nope from orders;", "select status, count(*) from orders group by status;"} {
				hm = press(hm, "ctrl+u", "type:"+q, "ctrl+r", "e")
			}
			m = press(hm, "alt+h", "down")
		case "relations":
			m = press(toTable(t, press(demoModel(t, 130, 38), "esc", "2"), "orders"), "r")
		case "compare":
			cm, _ := compareModel(t)
			cm, _ = cm.Update(tea.WindowSizeMsg{Width: 130, Height: 38})
			m = press(pick(press(cm, "esc", "2", "="), "next"), "enter", "down", "down")
		case "activity":
			sm := sessionsModel(t).(Model)
			m, _ = sm.Update(tea.WindowSizeMsg{Width: 130, Height: 38})
			m = press(m, "down")
		default:
			m = press(demoModel(t, 130, 38), shotKeys[sh.file]...)
		}
		svg := ansisvg.Render(m.View(), ansisvg.Options{Title: sh.title})
		path := filepath.Join(dir, sh.file+".svg")
		if err := os.WriteFile(path, []byte(svg), 0o644); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("QUARRY_FRAMES") != "" {
			t.Log("\n" + strings.TrimRight(frame(m), " \n"))
		}
		m.(Model).Close() // a result left open would lock the file for the next shot's writes
	}
}
