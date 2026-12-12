package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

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
}

var shotKeys = map[string][]string{
	"query": {"type:select o.id, c.name, c.country, o.status, o.placed_at, o.total_cents / 100.0 as total", "enter",
		"type:from orders o", "enter", "type:join customers c on c.id = o.customer_id", "enter", "type:where o.status = 'delivered';",
		"ctrl+r", "right", "right", "down", "down", "down"},
	"complete": {"type:select *", "enter", "type:from orders o", "enter", "type:join ", "ctrl+@"},
	"schema":   {"esc", "2", "down", "down", "down", "down", "down"},
	"ddl":      {"esc", "2", "down", "down", "down", "down", "down", "d"},
	"danger":   {"type:delete from reviews;", "ctrl+r"},
	"value":    {"type:select id, rating, body from reviews where body like 'Great%';", "ctrl+r", "right", "right", "enter"},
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
		m := press(demoModel(t, 130, 38), shotKeys[sh.file]...)
		svg := ansisvg.Render(m.View(), ansisvg.Options{Title: sh.title})
		path := filepath.Join(dir, sh.file+".svg")
		if err := os.WriteFile(path, []byte(svg), 0o644); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("QUARRY_FRAMES") != "" {
			t.Log("\n" + strings.TrimRight(frame(m), " \n"))
		}
	}
}
