// Package ui is quarry's terminal interface, built on tuikit.
package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/connect"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/history"
	"github.com/arthurdaquinosilva/quarry/internal/measure"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/quarry/internal/settings"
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

// Options configure the UI.
type Options struct {
	Version string
	// Start is the connection to open at once: one named on the command
	// line, saved or not. Without it quarry shows the saved connections.
	Start *profile.Profile
	// Profiles are the saved connections, read from ProfilesPath.
	Profiles     []profile.Profile
	ProfilesPath string
	// Open connects; connect.Open when nil. The password passes through
	// it and is not kept.
	Open func(ctx context.Context, p profile.Profile, password string) (*connect.Conn, error)
	// Keychain keeps passwords; the system's when nil.
	Keychain secret.Store
	// History records the statements run, when set; SavedDir holds the
	// queries saved by name.
	History  *history.Store
	SavedDir string
	// TabsDir keeps each connection's query tabs between runs, when set
	// and restore_tabs is on.
	TabsDir string
	// Tick is how often running statements' timers redraw; 100 ms when
	// zero, never when negative (tests).
	Tick time.Duration
	// Measure bounds the runs of a statement measured; its defaults when
	// zero.
	Measure measure.Options
	// Settings are the preferences, kept at SettingsPath when they change
	// in the app (nowhere when it is empty).
	Settings     settings.Settings
	SettingsPath string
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
	set     settings.Settings
	learn   viewport.Model

	state    connState
	prof     profile.Profile // the connection opened, or being opened
	conn     *connect.Conn
	db       *db.DB
	cat      *db.Catalog
	connErr  error
	warn     string // something to know while connecting: no keychain
	profiles []profile.Profile
	picking  bool          // the connections list is showing
	picker   widget.Cursor // its selection

	queries []*queryTab
	qi      int // the active query tab
	nextID  int

	hist      *histPicker // the history list, while it shows
	job       *job        // the export or import running
	diff      *diffState  // a comparison with another connection's schema
	comparing bool        // the connections show to pick one to compare with
	er        *erState    // the relations diagram
	schema    schemaView
	plan      planState
	activity  activityState

	question *question
	prompt   *prompt
	palette  *paletteState
	top      topState
	values   map[string][]string // each column's values, read once to complete strings
	erMap    *mapState           // the whole schema's tables by their references
	note     string
	noteErr  bool
}

// question is a confirmation in the footer.
type question struct {
	msg string
	yes func(Model) (Model, tea.Cmd)
	no  func(Model) (Model, tea.Cmd) // when set, runs on any other answer
}

// prompt asks for text in the footer.
type prompt struct {
	label  string
	in     textinput.Model
	done   func(Model, string) (Model, tea.Cmd)
	cancel func(Model) Model // on esc, when set
	tag    any               // who opened it, for work that finishes later
}

// New returns the initial model.
func New(opts Options) Model {
	m := Model{opts: opts, set: opts.Settings, learn: viewport.New(0, 0), profiles: opts.Profiles}
	m.schema.open = map[string]bool{}
	m.values = map[string][]string{}
	m.newQuery("")
	if opts.Start != nil {
		m.state, m.prof = connecting, *opts.Start
	} else {
		m.picking = true
	}
	return m
}

type startMsg struct{}

// Init implements tea.Model.
func (m Model) Init() tea.Cmd {
	if m.state == connecting {
		return func() tea.Msg { return startMsg{} }
	}
	return nil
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

// Update implements tea.Model. Whatever the message, the Activity view
// reads the server again when it shows and its list is old.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	mm, ok := next.(Model)
	if !ok || !mm.activityDue() {
		return next, cmd
	}
	mm, load := mm.loadActivity()
	return mm, tea.Batch(cmd, load)
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		bw, bh := chrome.BodySize(m.w, m.h)
		m.learn.Width, m.learn.Height = widget.CardInner(bw), widget.CardBody(bh)
		m.learn.SetContent(learn.Render("What quarry shows, and where the database keeps it.", topics, m.learn.Width))
		return m, nil
	case startMsg:
		return m.begin(m.prof)
	case keychainMsg, connectedMsg, editedMsg:
		return m.updateConn(msg)
	case sizesMsg:
		if msg.cat == m.cat {
			m.cat.SetSizes(msg.sizes)
		}
		return m, nil
	case catalogMsg:
		if msg.err != nil {
			m.note, m.noteErr = msg.err.Error(), true
		} else {
			m.cat = msg.cat
			m.schema.reset(m.cat)
			if m.noSessions() {
				m.activity.sizes = nil // read again on the next visit
			}
			if m.diff != nil && !m.diff.loading {
				m.diff = nil // the schema changed: the comparison is out of date
			}
			m.erMap = nil // drawn from the old catalog
			if m.er != nil {
				if t := m.cat.Table(m.er.center.Schema, m.er.center.Name); t != nil {
					m.er = &erState{center: t}
				} else {
					m.er = nil
				}
			}
			// Keep a note that says more, such as what an import did.
			if m.note == "" || m.noteErr || strings.HasPrefix(m.note, "reloading") {
				m.note, m.noteErr = "catalog reloaded", false
			}
			return m, m.loadSizes()
		}
		return m, nil
	case tickMsg:
		if m.running() {
			return m, m.tick()
		}
		return m, nil
	case noteMsg:
		m.note, m.noteErr = msg.text, msg.err
		return m, nil
	case jobTickMsg, jobDoneMsg:
		return m.updateJob(msg)
	case editRowMsg:
		return m.updateEditRow(msg)
	case diffLoadedMsg, diffPasswordMsg:
		return m.updateDiff(msg)
	case scriptMsg:
		return m.updateScript(msg)
	case measureMsg:
		return m.updateMeasure(msg)
	case checkMsg:
		return m.updateCheck(msg)
	case planMsg:
		return m.updatePlan(msg)
	case topMsg:
		m.top.loading, m.top.list, m.top.note, m.top.err = false, msg.list, msg.note, msg.err
		m.top.cur.Move(0, len(msg.list), m.activityRows())
		return m, nil
	case activityMsg, activityTickMsg, signalMsg:
		return m.updateActivity(msg)
	case sessionMsg, runMsg, rowsMsg, cancelMsg, previewMsg, txMsg, profileMsg, valuesMsg:
		return m.updateQuery(msg)
	case ddlMsg:
		return m.updateSchema(msg)
	case tea.KeyMsg:
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 && !msg.Paste {
			return m.burst(msg)
		}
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
	return m.prompt != nil || m.hist != nil || (!m.help && !m.picking && m.tab == tabQuery && m.state == connected && m.q().focus == focusEditor)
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
		if q.no != nil {
			return q.no(m)
		}
		return m, nil
	}
	if m.prompt != nil {
		switch k {
		case "esc":
			p := m.prompt
			m.prompt = nil
			if p.cancel != nil {
				m = p.cancel(m)
			}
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
	if m.job != nil && k == "ctrl+c" {
		m.job.cancel()
		return m, nil
	}
	if m.hist != nil && m.tab == tabQuery && !m.help && !m.showsPicker() {
		if k == "ctrl+c" {
			m.hist = nil
			return m, nil
		}
		if !strings.HasPrefix(k, "alt+") || k == "alt+h" || k == "ctrl+l" {
			if k == "alt+h" || k == "ctrl+l" {
				m.hist = nil
				return m, nil
			}
			return m.histKey(msg)
		}
	}
	if m.palette != nil {
		return m.paletteKey(msg)
	}
	if k == "ctrl+p" && m.question == nil && !(m.tab == tabQuery && m.q().comp != nil) {
		return m.openPalette()
	}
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
	case "ctrl+o": // the connections, even while typing
		m.picking = !m.picking || m.state != connected
		if m.picking {
			for i, p := range m.list() {
				if p == m.prof {
					m.picker.Pos = i
				}
			}
		}
		return m, nil
	}
	if m.typing() {
		return m.queryKey(msg)
	}
	switch k {
	case "q":
		return m.quit()
	case "ctrl+c":
		if q := m.q(); m.tab == tabQuery && (q.running || q.res != nil && !q.res.Done()) {
			return m.queryKey(msg)
		}
		if m.tab == tabPlan && m.plan.running && !m.showsPicker() {
			return m.planKey(msg)
		}
		return m.quit()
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
	if m.picking && m.showsPicker() {
		return m.pickerKey(msg)
	}
	switch m.tab {
	case tabQuery:
		return m.queryKey(msg)
	case tabSchema:
		return m.schemaKey(msg)
	case tabPlan:
		return m.planKey(msg)
	case tabActivity:
		return m.activityKey(msg)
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
	if m.state != disconnected {
		status = append(status, style.S.Subtle.Render(safe.Line(m.prof.Label())))
		if m.prof.Env == profile.Production || m.prof.Env == profile.Staging {
			status = append(status, envBadge(m.prof.Env))
		}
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
	case m.palette != nil:
		body, hints = m.paletteView(bw, bh)
	case m.help:
		body = chrome.HelpScrolled(style.S.Muted.Render("quarry "+m.opts.Version), helpGroups, helpNote, bw, bh, m.helpOff)
		hints = []string{chrome.Hint("↑↓", "scroll"), chrome.Hint("esc", "close")}
	case m.tab == tabLearn:
		body = widget.Card("Learn", style.S.Muted.Render(format.Percent(m.learn.ScrollPercent()*100)),
			strings.Split(m.learn.View(), "\n"), bw, bh, false)
		hints = []string{chrome.Hint("↑↓", "scroll"), chrome.Hint("tab", "next view"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	case m.showsPicker():
		body, hints = m.pickerView(bw, bh)
	case m.tab == tabQuery && m.hist != nil:
		body, hints = m.historyView(bw, bh)
	case m.tab == tabQuery:
		body, hints = m.queryView(bw, bh)
	case m.tab == tabSchema && m.diff != nil:
		body, hints = m.diffView(bw, bh)
	case m.tab == tabSchema && m.erMap != nil:
		body, hints = m.mapView(bw, bh)
	case m.tab == tabSchema && m.er != nil:
		body, hints = m.erView(bw, bh)
	case m.tab == tabSchema:
		body, hints = m.schemaView(bw, bh)
	case m.tab == tabPlan:
		body, hints = m.planView(bw, bh)
	case m.tab == tabActivity:
		body, hints = m.activityView(bw, bh)
	}
	footer := chrome.Footer(hints, m.noteText(), m.w)
	switch {
	case m.question != nil:
		footer = chrome.Question(m.question.msg, m.w)
	case m.prompt != nil:
		footer = chrome.Prompt(m.prompt.label, inputView(m.prompt.in), m.w)
	}
	return chrome.Screen{Header: m.header(), Body: body, Footer: footer}.Render(m.w, m.h)
}

// quit ends quarry, asking first when changes are queued and not applied.
func (m Model) quit() (Model, tea.Cmd) {
	n := 0
	for _, q := range m.queries {
		if q.unapplied() {
			n += q.edits.count()
		}
	}
	if n > 0 {
		m.question = &question{msg: fmt.Sprintf("%s not applied. Quit and lose them?", plural(n, "change")), yes: func(m Model) (Model, tea.Cmd) {
			return m, tea.Quit
		}}
		return m, nil
	}
	open := 0
	for _, q := range m.queries {
		if q.tx != db.TxNone {
			open++
		}
	}
	if open > 0 {
		m.question = &question{msg: fmt.Sprintf("%s open. Quit and roll back?", plural(open, "transaction")), yes: func(m Model) (Model, tea.Cmd) {
			return m, tea.Quit
		}}
		return m, nil
	}
	return m, tea.Quit
}

func (m Model) noteText() string {
	if m.note == "" && m.job != nil {
		return style.S.Muted.Render(m.job.status())
	}
	if m.note == "" {
		return ""
	}
	if m.noteErr {
		return style.FG(colBad()).Render(m.note)
	}
	return style.S.Muted.Render(m.note)
}

// Close frees the database: main calls it when the program ends.
func (m Model) Close() {
	m.closeAll()
}

// showsPicker reports whether the view shows the connections list: on
// the views that need a database, until one is open, and on ctrl+o.
func (m Model) showsPicker() bool {
	return !m.help && m.tab != tabLearn && (m.picking || m.state != connected)
}

// WithNote starts the model with a note in the footer: a problem found
// before it ran, such as a broken connections file.
func (m Model) WithNote(note string, isErr bool) Model {
	m.note, m.noteErr = note, isErr
	return m
}

// staticCursor stops text inputs' cursors blinking: tests set it, as a
// blink is a timer that would hold up every keystroke.
var staticCursor bool

// inputView draws in with the theme's styles, taken when drawn so that a
// change of theme applies: the library's placeholder is a fixed grey.
func inputView(in textinput.Model) string {
	in.PlaceholderStyle = style.S.Muted
	in.TextStyle = style.S.Text
	in.PromptStyle = style.S.Text
	in.Cursor.TextStyle = style.S.Text
	return in.View()
}

// newInput is a text input for the footer or a list's filter.
func newInput() textinput.Model {
	in := textinput.New()
	if staticCursor {
		in.Cursor.SetMode(cursor.CursorStatic)
	}
	return in
}

// burst handles several characters that arrived as one key message, as a
// fast paste without bracketed paste, or typing over a slow link, sends
// them. Whole, they could spell a key's name ("delete", "end"), so the
// editor takes them as text and everything else as single keys.
func (m Model) burst(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.typing() && m.prompt == nil && m.hist == nil && m.palette == nil && m.question == nil &&
		m.tab == tabQuery && m.state == connected && !m.showsPicker() {
		q := m.q()
		if q.focus == focusEditor && q.ed.Typing() {
			q.comp = nil
			q.ed.Insert(string(msg.Runes))
			q.errAt = -1
			return m, nil
		}
	}
	var cmds []tea.Cmd
	var mm tea.Model = m
	for _, r := range msg.Runes {
		k := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: msg.Alt}
		switch r {
		case '\r', '\n':
			k = tea.KeyMsg{Type: tea.KeyEnter}
		case '\t':
			k = tea.KeyMsg{Type: tea.KeyTab}
		case ' ':
			k = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
		}
		var cmd tea.Cmd
		mm, cmd = mm.Update(k)
		cmds = append(cmds, cmd)
	}
	return mm, tea.Batch(cmds...)
}
