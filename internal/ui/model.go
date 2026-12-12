// Package ui is quarry's terminal interface, built on tuikit.
package ui

import (
	"strings"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/learn"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// The logo: "quarry" drawn two rows tall with half blocks.
var logo = chrome.Logo{Rows: [2][]string{
	{"█▀█", "█ █", "▄▀█", "█▀█", "█▀█", "█▄█"},
	{"▀▀█", "█▄█", "█▀█", "█▀▄", "█▀▄", " █ "},
}}

type tab int

const (
	tabQuery tab = iota
	tabSchema
	tabPlan
	tabActivity
	tabLearn
	numTabs
)

var tabs = []chrome.Tab{
	{Name: "Query", Short: "Qry"},
	{Name: "Schema", Short: "Sch"},
	{Name: "Plan"},
	{Name: "Activity", Short: "Act"},
	{Name: "Learn"},
}

// What each view will show; the placeholders say so until it exists.
var plans = map[tab]string{
	tabQuery: "An editor that knows your schema (completion, joins on foreign keys, run the statement " +
		"under the cursor), and a result grid that scrolls through millions of rows without loading them all.",
	tabSchema: "Tables, views, indexes, constraints, triggers and functions as a tree, with the DDL behind " +
		"each, their sizes on disk, and the relationships between them.",
	tabPlan: "EXPLAIN ANALYZE drawn as a tree of cards: where the time goes, where the planner's row " +
		"estimates were wrong, and why it chose a sequential scan over an index.",
	tabActivity: "Live sessions, running queries and locks, like pulse for the database: who is blocking " +
		"whom, how long each query has run, and the option to cancel it.",
}

var helpGroups = []chrome.Group{
	{Title: "General", Items: []chrome.Binding{
		{Keys: "1 – 5", Desc: "Query · Schema · Plan · Activity · Learn"},
		{Keys: "tab", Desc: "next view"},
		{Keys: "? h", Desc: "toggle this help"},
		{Keys: "q ctrl+c", Desc: "quit"},
	}},
}

// Options configure the UI.
type Options struct {
	Version string
	Target  *conn.Target // the database named on the command line, if any
}

// Model is the Bubble Tea model.
type Model struct {
	w, h  int
	tab   tab
	help  bool
	opts  Options
	learn viewport.Model
}

// New returns the initial model.
func New(opts Options) Model {
	return Model{opts: opts, learn: viewport.New(0, 0)}
}

// Init implements tea.Model.
func (m Model) Init() tea.Cmd { return nil }

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		bw, bh := chrome.BodySize(m.w, m.h)
		m.learn.Width, m.learn.Height = widget.CardInner(bw), widget.CardBody(bh)
		m.learn.SetContent(learn.Render("What quarry shows, and where the database keeps it.", topics, m.learn.Width))
	case tea.KeyMsg:
		switch k := msg.String(); k {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "?", "h":
			m.help = !m.help
		case "esc":
			m.help = false
		case "1", "2", "3", "4", "5":
			m.tab, m.help = tab(k[0]-'1'), false
		case "tab":
			m.tab, m.help = (m.tab+1)%numTabs, false
		default:
			if m.tab == tabLearn {
				var cmd tea.Cmd
				m.learn, cmd = m.learn.Update(msg)
				return m, cmd
			}
		}
	case tea.MouseMsg:
		if msg.Action == tea.MouseActionPress && (msg.Y == chrome.TabRow || msg.Y == chrome.TabRow+1) {
			if i, ok := m.header().TabAt(msg.X, m.w); ok {
				m.tab, m.help = tab(i), false
			}
		}
	}
	return m, nil
}

func (m Model) header() chrome.Header {
	active := int(m.tab)
	if m.help {
		active = -1
	}
	status := []string{style.FG(style.C.Yellow).Render("○") + style.S.Muted.Render(" not connected")}
	if t := m.opts.Target; t != nil {
		status = append([]string{style.S.Subtle.Render(t.String())}, status...)
	}
	return chrome.Header{Logo: logo, Tabs: tabs, Active: active, Status: status}
}

// View implements tea.Model.
func (m Model) View() string {
	bw, bh := chrome.BodySize(m.w, m.h)
	hints := []string{chrome.Hint("tab", "next view"), chrome.Hint("?", "help"), chrome.Hint("q", "quit")}
	var body string
	switch {
	case m.help:
		body = chrome.Help(style.S.Muted.Render("quarry "+m.opts.Version), helpGroups, nil, bw, bh)
		hints = []string{chrome.Hint("esc", "close")}
	case m.tab == tabLearn:
		body = widget.Card("Learn", style.S.Muted.Render(format.Percent(m.learn.ScrollPercent()*100)),
			strings.Split(m.learn.View(), "\n"), bw, bh, false)
	default:
		body = m.placeholder(bw, bh)
	}
	return chrome.Screen{Header: m.header(), Body: body, Footer: chrome.Footer(hints, "", m.w)}.Render(m.w, m.h)
}

// placeholder stands in for views not built yet.
func (m Model) placeholder(w, h int) string {
	body := []string{style.S.Big.Render("Coming next"), ""}
	body = append(body, strings.Split(style.S.Subtle.Width(widget.CardInner(w)).Render(plans[m.tab]), "\n")...)
	return widget.Card(tabs[m.tab].Name, "", body, w, h, true)
}
