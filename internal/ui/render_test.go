package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/tuikit/frametest"
	"github.com/arthurdaquinosilva/tuikit/style"
)

func press(m tea.Model, key string) tea.Model {
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	return m
}

func target(s string) *conn.Target {
	t, err := conn.Parse(s)
	if err != nil {
		panic(err)
	}
	return &t
}

var cases = map[string]Options{
	"postgres": {Version: "test", Target: target("postgres://app:pw@db.internal:5432/shop")},
	"sqlite":   {Version: "test", Target: target("sqlite:chinook.db")},
	"none":     {Version: "test"},
}

// Every view must fill every terminal size exactly, in every theme.
func TestFramesFitTerminal(t *testing.T) {
	for _, theme := range style.Names() {
		frametest.WithTheme(t, theme, termenv.TrueColor)
		for name, opts := range cases {
			for _, sz := range frametest.Sizes {
				var m tea.Model = New(opts)
				m, _ = m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
				for _, key := range []string{"1", "2", "3", "4", "5", "?"} {
					frame := press(m, key).View()
					frametest.Check(t, fmt.Sprintf("%s/%s/%dx%d/%s", theme, name, sz[0], sz[1], key), frame, sz[0], sz[1])
					if theme == "mono" {
						frametest.NoColour(t, key, frame)
					}
					if strings.Contains(frame, ":pw@") {
						t.Fatalf("%s: password drawn", name)
					}
				}
			}
		}
	}
}

func TestHeaderNamesTheDatabase(t *testing.T) {
	for name, want := range map[string]string{"postgres": "app@db.internal:5432/shop", "sqlite": "sqlite · chinook.db", "none": "not connected"} {
		var m tea.Model = New(cases[name])
		m, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
		if top := ansi.Strip(strings.Split(m.View(), "\n")[1]); !strings.Contains(top, want) {
			t.Errorf("%s: header %q lacks %q", name, top, want)
		}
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
