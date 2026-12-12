// Package ui is quarry's terminal interface, built on tuikit.
package ui

import (
	"context"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/learn"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// The logo: "quarry" drawn two rows tall with half blocks, in purple
// leaning to pink: pulse has the theme's blue-to-purple, harbor its
// blues, grove its greens.
var logo = chrome.Logo{
	Rows: [2][]string{
		{"█▀█", "█ █", "▄▀█", "█▀█", "█▀█", "█▄█"},
		{"▀▀█", "█▄█", "█▀█", "█▀▄", "█▀▄", " █ "},
	},
	Colors: func() []lipgloss.Color {
		// Only a touch of pink at the end: a quarter of the way from
		// purple to it.
		return []lipgloss.Color{style.C.Purple, style.Ramp(5, style.C.Purple, style.C.Pink)[1]}
	},
}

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

// What the views of later stages will show; the placeholders say so.
var plans = map[tab]string{
	tabPlan: "EXPLAIN ANALYZE drawn as a tree of cards: where the time goes, where the planner's row " +
		"estimates were wrong, and why it chose a sequential scan over an index.",
	tabActivity: "Live sessions, running queries and locks, like pulse for the database: who is blocking " +
		"whom, how long each query has run, and the option to cancel it.",
}

// Options configure the UI.
type Options struct {
	Version string
	Target  *conn.Target // the database to open, if any
	// Open connects to Target. main builds it with the password, so the
	// UI never holds one.
	Open func(ctx context.Context) (*db.DB, error)
	// Tick is how often running statements' timers redraw; 100 ms when
	// zero, never when negative (tests).
	Tick time.Duration
}

// connState is where the connection stands.
type connState int

const (
	disconnected connState = iota
	connecting
	connected
	failed
)

// Model is the Bubble Tea model.
type Model struct {
	w, h    int
	tab     tab
	help    bool
	helpOff int
	opts    Options
	learn   viewport.Model

	state   connState
	db      *db.DB
	cat     *db.Catalog
	connErr error

	queries []*queryTab
	qi      int // the active query tab
	nextID  int

	schema schemaView

	question *question
	prompt   *prompt
	note     string
	noteErr  bool
}

// question is a confirmation in the footer.
type question struct {
	msg string
	yes func(Model) (Model, tea.Cmd)
}

// prompt asks for text in the footer.
type prompt struct {
	label string
	in    textinput.Model
	done  func(Model, string) (Model, tea.Cmd)
}

// New returns the initial model.
func New(opts Options) Model {
	m := Model{opts: opts, learn: viewport.New(0, 0)}
	m.schema.open = map[string]bool{}
	m.newQuery("")
	if opts.Target != nil && opts.Open != nil {
		m.state = connecting
	}
	return m
}

// Init implements tea.Model.
func (m Model) Init() tea.Cmd {
	if m.state == connecting {
		return m.connect()
	}
	return nil
}

type connectedMsg struct {
	db  *db.DB
	cat *db.Catalog
	err error
}

func (m Model) connect() tea.Cmd {
	open := m.opts.Open
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		d, err := open(ctx)
		if err != nil {
			return connectedMsg{err: err}
		}
		cat, err := d.Catalog(ctx)
		return connectedMsg{db: d, cat: cat, err: err}
	}
}

type tickMsg struct{}

func (m Model) tick() tea.Cmd {
	d := m.opts.Tick
	if d < 0 {
		return nil
	}
	if d == 0 {
		d = 100 * time.Millisecond
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return tickMsg{} })
}

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		bw, bh := chrome.BodySize(m.w, m.h)
		m.learn.Width, m.learn.Height = widget.CardInner(bw), widget.CardBody(bh)
		m.learn.SetContent(learn.Render("What quarry shows, and where the database keeps it.", topics, m.learn.Width))
		return m, nil
	case connectedMsg:
		if msg.err != nil {
			m.state, m.connErr = failed, msg.err
			if msg.db != nil {
				msg.db.Close()
			}
			return m, nil
		}
		m.state, m.db, m.cat = connected, msg.db, msg.cat
		m.schema.reset(m.cat)
		var cmds []tea.Cmd
		for _, q := range m.queries {
			cmds = append(cmds, m.openSession(q))
		}
		return m, tea.Batch(cmds...)
	case catalogMsg:
		if msg.err != nil {
			m.note, m.noteErr = msg.err.Error(), true
		} else {
			m.cat = msg.cat
			m.schema.reset(m.cat)
			m.note, m.noteErr = "catalog reloaded", false
		}
		return m, nil
	case tickMsg:
		if m.running() {
			return m, m.tick()
		}
		return m, nil
	case sessionMsg, runMsg, rowsMsg, cancelMsg:
		return m.updateQuery(msg)
	case ddlMsg:
		return m.updateSchema(msg)
	case tea.KeyMsg:
		return m.key(msg)
	case tea.MouseMsg:
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft && (msg.Y == chrome.TabRow || msg.Y == chrome.TabRow+1) {
			if i, ok := m.header().TabAt(msg.X, m.w); ok {
				m.tab, m.help = tab(i), false
			}
			return m, nil
		}
		if msg.Action == tea.MouseActionPress && (msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown) {
			k := "up"
			if msg.Button == tea.MouseButtonWheelDown {
				k = "down"
			}
			return m.key(tea.KeyMsg{Type: map[string]tea.KeyType{"up": tea.KeyUp, "down": tea.KeyDown}[k]})
		}
	}
	return m, nil
}

// typing reports whether keys go to the editor or a prompt, so that
// letters and digits are text rather than commands.
func (m Model) typing() bool {
	return m.prompt != nil || (!m.help && m.tab == tabQuery && m.state == connected && m.q().focus == focusEditor)
}

func (m Model) key(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if m.question != nil {
		q := m.question
		m.question = nil
		if k == "y" {
			return q.yes(m)
		}
		m.note, m.noteErr = "cancelled", false
		return m, nil
	}
	if m.prompt != nil {
		switch k {
		case "esc":
			m.prompt = nil
			return m, nil
		case "enter":
			p := m.prompt
			m.prompt = nil
			return p.done(m, p.in.Value())
		}
		var cmd tea.Cmd
		m.prompt.in, cmd = m.prompt.in.Update(msg)
		return m, cmd
	}
	m.note = ""
	if m.help {
		switch k {
		case "?", "esc", "h", "q":
			m.help = false
		case "ctrl+c":
			return m, tea.Quit
		case "down", "j":
			m.helpOff++
		case "up", "k":
			m.helpOff = max(0, m.helpOff-1)
		case "pgdown", " ":
			m.helpOff += 10
		case "pgup":
			m.helpOff = max(0, m.helpOff-10)
		}
		m.helpOff = min(m.helpOff, max(0, len(chrome.HelpLines(helpGroups, nil, m.w-2))-widget.CardBody(m.h-chrome.Height)))
		return m, nil
	}
	switch k {
	case "alt+1", "alt+2", "alt+3", "alt+4", "alt+5": // views, even while typing
		m.tab = tab(k[4] - '1')
		return m, nil
	}
	if m.typing() {
		return m.queryKey(msg)
	}
	switch k {
	case "q":
		return m, tea.Quit
	case "ctrl+c":
		if q := m.q(); m.tab == tabQuery && (q.running || q.res != nil && !q.res.Done()) {
			return m.queryKey(msg)
		}
		return m, tea.Quit
	case "?":
		m.help, m.helpOff = true, 0
		return m, nil
	case "1", "2", "3", "4", "5":
		m.tab = tab(k[0] - '1')
		return m, nil
	case "tab":
		m.tab = (m.tab + 1) % numTabs
		return m, nil
	case "shift+tab":
		m.tab = (m.tab + numTabs - 1) % numTabs
		return m, nil
	}
	switch m.tab {
	case tabQuery:
		return m.queryKey(msg)
	case tabSchema:
		return m.schemaKey(msg)
	case tabLearn:
		var cmd tea.Cmd
		m.learn, cmd = m.learn.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) header() chrome.Header {
	active := int(m.tab)
	if m.help {
		active = -1
	}
	var status []string
	if m.db != nil {
		status = append(status, style.S.Muted.Render(m.db.Version))
		if m.db.ReadOnly {
			status = append(status, style.S.Subtle.Render("read-only"))
		}
	}
	if t := m.opts.Target; t != nil {
		status = append(status, style.S.Subtle.Render(t.String()))
	}
	switch m.state {
	case connecting:
		status = append(status, style.FG(colWait()).Render("○")+style.S.Muted.Render(" connecting"))
	case connected:
		status = append(status, style.FG(colOK()).Render("●")+style.S.Muted.Render(" connected"))
	case failed:
		status = append(status, style.FG(colBad()).Render("✕")+style.S.Muted.Render(" not connected"))
	default:
		status = append(status, style.FG(colWait()).Render("○")+style.S.Muted.Render(" not connected"))
	}
	return chrome.Header{Logo: logo, Tabs: tabs, Active: active, Status: status}
}

// View implements tea.Model.
func (m Model) View() string {
	bw, bh := chrome.BodySize(m.w, m.h)
	hints := []string{chrome.Hint("tab", "next view"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	var body string
	switch {
	case m.help:
		body = chrome.HelpScrolled(style.S.Muted.Render("quarry "+m.opts.Version), helpGroups, helpNote, bw, bh, m.helpOff)
		hints = []string{chrome.Hint("↑↓", "scroll"), chrome.Hint("esc", "close")}
	case m.tab == tabLearn:
		body = widget.Card("Learn", style.S.Muted.Render(format.Percent(m.learn.ScrollPercent()*100)),
			strings.Split(m.learn.View(), "\n"), bw, bh, false)
		hints = []string{chrome.Hint("↑↓", "scroll"), chrome.Hint("tab", "next view"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	case m.state != connected && (m.tab == tabQuery || m.tab == tabSchema):
		body = m.notConnected(bw, bh)
	case m.tab == tabQuery:
		body, hints = m.queryView(bw, bh)
	case m.tab == tabSchema:
		body, hints = m.schemaView(bw, bh)
	default:
		body = m.placeholder(bw, bh)
	}
	footer := chrome.Footer(hints, m.noteText(), m.w)
	switch {
	case m.question != nil:
		footer = chrome.Question(m.question.msg, m.w)
	case m.prompt != nil:
		footer = chrome.Prompt(m.prompt.label, m.prompt.in.View(), m.w)
	}
	return chrome.Screen{Header: m.header(), Body: body, Footer: footer}.Render(m.w, m.h)
}

func (m Model) noteText() string {
	if m.note == "" {
		return ""
	}
	if m.noteErr {
		return style.FG(colBad()).Render(m.note)
	}
	return style.S.Muted.Render(m.note)
}

// notConnected explains how to connect, or why connecting failed.
func (m Model) notConnected(w, h int) string {
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, s string) []string {
		return strings.Split(st.Width(inner).Render(s), "\n")
	}
	var body []string
	switch m.state {
	case connecting:
		body = append(body, style.S.Big.Render("Connecting…"), "")
		body = append(body, wrap(style.S.Subtle, m.opts.Target.String())...)
	case failed:
		body = append(body, style.FG(colBad()).Bold(true).Render("Could not connect"), "")
		body = append(body, wrap(style.S.Text, m.connErr.Error())...)
		body = append(body, "")
		body = append(body, wrap(style.S.Muted, "Passwords come from PGPASSWORD, ~/.pgpass or MYSQL_PWD; TLS from sslmode= (PostgreSQL) or tls= (MySQL) in the connection string.")...)
	default:
		body = append(body, style.S.Big.Render("No database"), "")
		body = append(body, wrap(style.S.Subtle, "Start quarry with a connection string or a SQLite file:")...)
		body = append(body, "",
			"  "+style.S.Text.Render("quarry postgres://user@host:5432/db"),
			"  "+style.S.Text.Render("quarry mysql://user@host:3306/db"),
			"  "+style.S.Text.Render("quarry app.db"),
			"")
		body = append(body, wrap(style.S.Muted, "Or try quarry --demo: a made-up shop, in SQLite. Passwords belong in PGPASSWORD, ~/.pgpass or MYSQL_PWD, never on the command line.")...)
	}
	return widget.Card(tabs[m.tab].Name, "", body, w, h, true)
}

// placeholder stands in for views not built yet.
func (m Model) placeholder(w, h int) string {
	body := []string{style.S.Big.Render("Coming next"), ""}
	body = append(body, strings.Split(style.S.Subtle.Width(widget.CardInner(w)).Render(plans[m.tab]), "\n")...)
	return widget.Card(tabs[m.tab].Name, "", body, w, h, true)
}

// Close frees the database: main calls it when the program ends.
func (m Model) Close() {
	for _, q := range m.queries {
		q.close()
	}
	if m.db != nil {
		m.db.Close()
	}
}
