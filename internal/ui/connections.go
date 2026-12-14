package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/conn"
	"github.com/arthurdaquinosilva/quarry/internal/connect"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/secret"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// The connection flow: begin picks where the password comes from (the
// keychain, a prompt, the driver's own sources), open connects, and
// connectedMsg says how it went. A password passes from the keychain or
// the prompt straight into the command that connects; the model never
// keeps it.

type keychainMsg struct {
	p   profile.Profile
	pw  string
	err error
}

type connectedMsg struct {
	p       profile.Profile
	conn    *connect.Conn
	cat     *db.Catalog
	err     error
	asked   bool  // the password came from the prompt
	saved   bool  // and went into the keychain
	saveErr error // or could not
}

type editedMsg struct{ err error }

func (m Model) keychain() secret.Store {
	if m.opts.Keychain != nil {
		return m.opts.Keychain
	}
	return secret.System
}

// list is what the picker shows: a connection named on the command line
// first, then the saved ones, most careful environment first.
func (m Model) list() []profile.Profile {
	var out []profile.Profile
	if s := m.opts.Start; s != nil {
		if _, saved := profile.Find(m.profiles, s.Name); !saved || s.Name == "" {
			out = append(out, *s)
		}
	}
	return append(out, profile.Sorted(m.profiles)...)
}

// closeAll ends every session and the connection, keeping the editors'
// text.
func (m *Model) closeAll() {
	m.keepTabs()
	m.diff, m.comparing, m.er, m.erMap = nil, false, nil, nil
	for _, q := range m.queries {
		q.close()
		q.sess, q.res, q.err, q.running, q.pending, q.sessErr = nil, nil, nil, false, "", nil
	}
	if m.conn != nil {
		m.conn.Close()
	}
	m.conn, m.db, m.cat = nil, nil, nil
	m.schema.reset(nil)
	m.plan, m.activity, m.top = planState{}, activityState{}, topState{}
	m.values = map[string][]string{}
}

// begin connects to p, first finding its password.
func (m Model) begin(p profile.Profile) (Model, tea.Cmd) {
	m.closeAll()
	m.prof, m.state, m.connErr, m.warn = p, connecting, nil, ""
	switch p.Password {
	case profile.Keychain:
		if p.Name == "" {
			return m, m.open(p, "", false, false)
		}
		ks, name := m.keychain(), p.Name
		return m, func() tea.Msg {
			pw, err := ks.Get(name)
			return keychainMsg{p, pw, err}
		}
	case profile.Prompt:
		return m.askPassword(p, false, "")
	}
	return m, m.open(p, "", false, false)
}

// askPassword asks for p's password in the footer, masked; save keeps it
// in the keychain once it works.
func (m Model) askPassword(p profile.Profile, save bool, why string) (Model, tea.Cmd) {
	in := newInput()
	in.Prompt = ""
	in.EchoMode = textinput.EchoPassword
	in.EchoCharacter = '•'
	in.Placeholder = "password for " + p.Label()
	if save {
		in.Placeholder += " (kept in the keychain)"
	}
	in.Focus()
	label := "password"
	if why != "" {
		label = why + ": password"
	}
	m.prompt = &prompt{label: label, in: in,
		done: func(m Model, pw string) (Model, tea.Cmd) {
			return m, m.open(p, pw, save && pw != "", true)
		},
		cancel: func(m Model) Model {
			m.state, m.connErr, m.picking = failed, errors.New("no password given"), true
			return m
		},
	}
	return m, textinput.Blink
}

// open connects in the background, reads the catalog, and keeps a
// password that worked in the keychain when asked to.
func (m Model) open(p profile.Profile, pw string, save, asked bool) tea.Cmd {
	opener := m.opts.Open
	if opener == nil {
		opener = connect.Open
	}
	ks := m.keychain()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c, err := opener(ctx, p, pw)
		if err != nil {
			return connectedMsg{p: p, err: err, asked: asked}
		}
		cctx, ccancel := context.WithTimeout(context.Background(), catalogTimeout)
		defer ccancel()
		cat, err := c.DB.Catalog(cctx)
		if err != nil {
			c.Close()
			return connectedMsg{p: p, err: err, asked: asked}
		}
		msg := connectedMsg{p: p, conn: c, cat: cat, asked: asked}
		if save {
			msg.saveErr = ks.Set(p.Name, pw)
			msg.saved = msg.saveErr == nil
		}
		return msg
	}
}

func (m Model) updateConn(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case keychainMsg:
		if msg.p != m.prof {
			return m, nil // another connection was chosen meanwhile
		}
		switch {
		case msg.err == nil:
			return m, m.open(msg.p, msg.pw, false, false)
		case errors.Is(msg.err, secret.ErrNotFound):
			return m.askPassword(msg.p, true, "")
		}
		m.warn = msg.err.Error()
		return m.askPassword(msg.p, false, "")
	case connectedMsg:
		if msg.p != m.prof || m.state != connecting {
			if msg.conn != nil {
				msg.conn.Close()
			}
			return m, nil
		}
		if msg.err != nil {
			if db.IsAuthError(msg.err) && msg.p.Password != profile.None {
				why := "login refused"
				if msg.asked {
					why = "wrong password"
				}
				save := msg.p.Name != "" && msg.p.Password == profile.Keychain
				return m.askPassword(msg.p, save, why)
			}
			m.state, m.connErr, m.picking = failed, msg.err, true
			return m, nil
		}
		m.state, m.conn, m.db, m.cat, m.picking = connected, msg.conn, msg.conn.DB, msg.cat, false
		m.schema.reset(m.cat)
		m.restoreTabs()
		switch {
		case msg.saveErr != nil:
			m.note, m.noteErr = "connected, but the password could not be saved: "+msg.saveErr.Error(), true
		case msg.saved:
			m.note, m.noteErr = "connected; the password is in the keychain now", false
		}
		cmds := []tea.Cmd{m.loadSizes()}
		for _, q := range m.queries {
			cmds = append(cmds, m.openSession(q))
		}
		return m, tea.Batch(cmds...)
	case editedMsg:
		if msg.err != nil {
			m.note, m.noteErr = "editor: "+msg.err.Error(), true
			return m, nil
		}
		return m.reloadProfiles(), nil
	}
	return m, nil
}

func (m Model) reloadProfiles() Model {
	if m.opts.ProfilesPath == "" {
		return m
	}
	ps, err := profile.Load(m.opts.ProfilesPath)
	if err != nil {
		m.note, m.noteErr = err.Error(), true
		return m
	}
	m.profiles = ps
	m.picker.Pos = min(m.picker.Pos, max(0, len(m.list())-1))
	m.note, m.noteErr = fmt.Sprintf("%d saved connections", len(ps)), false
	return m
}

func (m Model) pickerRows() int {
	_, bh := chrome.BodySize(m.w, m.h)
	return widget.TableRows(bh, 0)
}

func (m Model) pickerKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	list := m.list()
	n, rows := len(list), m.pickerRows()
	switch msg.String() {
	case "down", "j":
		m.picker.Move(1, n, rows)
	case "up", "k":
		m.picker.Move(-1, n, rows)
	case "home", "g":
		m.picker.Move(-n, n, rows)
	case "end", "G":
		m.picker.Move(n, n, rows)
	case "enter":
		if m.picker.Pos < n {
			if m.comparing {
				return m.compareWith(list[m.picker.Pos])
			}
			return m.begin(list[m.picker.Pos])
		}
	case "esc":
		if m.state == connected {
			m.picking, m.comparing = false, false
		}
	case "a":
		return m.addConnection()
	case "e":
		return m.editProfiles()
	case "r":
		return m.reloadProfiles(), nil
	}
	return m, nil
}

// addConnection asks for a name, a connection string and an environment
// in turn, and saves them.
func (m Model) addConnection() (Model, tea.Cmd) {
	if m.opts.ProfilesPath == "" {
		m.note, m.noteErr = "no connections file", true
		return m, nil
	}
	ask := func(label, placeholder, value string, done func(Model, string) (Model, tea.Cmd)) (Model, tea.Cmd) {
		in := newInput()
		in.Prompt, in.Placeholder = "", placeholder
		in.SetValue(value)
		in.CursorEnd()
		in.Focus()
		m.prompt = &prompt{label: label, in: in, done: done}
		return m, textinput.Blink
	}
	var p profile.Profile
	return ask("name", "shop-prod", "", func(m Model, name string) (Model, tea.Cmd) {
		p.Name = strings.TrimSpace(name)
		if p.Name == "" {
			return m, nil
		}
		return ask("connection string", "postgres://user@host:5432/db?sslmode=require", "", func(m Model, url string) (Model, tea.Cmd) {
			url = strings.TrimSpace(url)
			t, err := conn.Parse(url)
			switch {
			case err != nil:
				m.note, m.noteErr = err.Error(), true
				return m, nil
			case t.HasPass:
				m.note, m.noteErr = "leave the password out: quarry asks for it once and keeps it in the keychain", true
				return m, nil
			}
			p.URL = url
			return ask("environment", "production, staging, development or local", "development", func(m Model, env string) (Model, tea.Cmd) {
				p.Env = profile.Env(strings.ToLower(strings.TrimSpace(env)))
				p = profile.Defaults(p)
				if err := profile.Add(m.opts.ProfilesPath, p); err != nil {
					m.note, m.noteErr = err.Error(), true
					return m, nil
				}
				m = m.reloadProfiles()
				for i, q := range m.list() {
					if q.Name == p.Name {
						m.picker.Pos = i
					}
				}
				m.note, m.noteErr = "saved "+p.Name+"; enter connects", false
				return m, nil
			})
		})
	})
}

// editProfiles opens the connections file in $VISUAL or $EDITOR.
func (m Model) editProfiles() (Model, tea.Cmd) {
	path := m.opts.ProfilesPath
	if path == "" {
		m.note, m.noteErr = "no connections file", true
		return m, nil
	}
	if err := profile.Ensure(path); err != nil {
		m.note, m.noteErr = err.Error(), true
		return m, nil
	}
	ed := os.Getenv("VISUAL")
	if ed == "" {
		ed = os.Getenv("EDITOR")
	}
	if ed == "" {
		ed = "vi"
	}
	args := strings.Fields(ed)
	c := exec.Command(args[0], append(args[1:], path)...)
	return m, tea.ExecProcess(c, func(err error) tea.Msg { return editedMsg{err} })
}

// envBadge is how the header shows a connection's environment: only
// production and staging stand out.
func envBadge(e profile.Env) string {
	switch e {
	case profile.Production:
		return style.FG(colBad()).Bold(true).Render("▲ production")
	case profile.Staging:
		return style.FG(colWait()).Render("staging")
	}
	return style.S.Muted.Render(string(e))
}

// pickerView lists the saved connections beside the selected one's
// detail.
func (m Model) pickerView(w, h int) (string, []string) {
	list := m.list()
	lw := max(30, min(60, w*2/5))
	dw := w - lw - layout.GapX
	t := widget.Table{
		Columns: []widget.Column{
			{ID: 0, Title: "Name", Width: 12, Flex: true},
			{ID: 1, Title: "Env", Width: 12, Prio: 1},
		},
		Rows:   len(list),
		Cursor: m.picker,
		Empty:  "no saved connections: a adds one",
		Cell: func(i int, c widget.Column, sel bool) string {
			p := list[i]
			if c.ID == 1 {
				if sel {
					if p.Env == profile.Production {
						return "▲ production"
					}
					return string(p.Env)
				}
				return envBadge(p.Env)
			}
			label := p.Label()
			if p.Name == "" {
				label += " (command line)"
			}
			if sel {
				return label
			}
			return style.S.Text.Render(label)
		},
	}
	title := "Connections"
	if m.comparing {
		title = "Compare " + m.prof.Label() + " with"
	}
	left := t.Render(title, "", lw, h, true)
	var right string
	if m.picker.Pos < len(list) {
		right = m.profileDetail(list[m.picker.Pos], dw, h)
	} else {
		right = m.noConnections(dw, h)
	}
	hints := []string{chrome.Hint("↑↓", "select"), chrome.Hint("enter", "connect"), chrome.Hint("a", "add"),
		chrome.Hint("e", "edit file"), chrome.Hint("?", "all keys"), chrome.Hint("q", "quit")}
	if m.comparing {
		hints = []string{chrome.Hint("↑↓", "select"), chrome.Hint("enter", "compare"), chrome.Hint("esc", "back")}
	}
	if m.state == connected {
		hints = append([]string{chrome.Hint("esc", "back")}, hints...)
	}
	return layout.Row(left, right), hints
}

func (m Model) noConnections(w, h int) string {
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, s string) []string { return strings.Split(st.Width(inner).Render(s), "\n") }
	body := []string{style.S.Big.Render("No database"), ""}
	body = append(body, wrap(style.S.Subtle, "Press a to save a connection, or start quarry with one:")...)
	body = append(body, "",
		"  "+style.S.Text.Render("quarry postgres://user@host:5432/db"),
		"  "+style.S.Text.Render("quarry mysql://user@host:3306/db"),
		"  "+style.S.Text.Render("quarry app.db"),
		"")
	more := "Or try quarry --demo: a made-up shop, in SQLite."
	if m.opts.ProfilesPath != "" {
		more += " Saved connections live in " + m.opts.ProfilesPath + "."
	}
	body = append(body, wrap(style.S.Muted, more)...)
	return widget.Card("Connect", "", body, w, h, false)
}

// profileDetail shows a saved connection, and how connecting to it went.
func (m Model) profileDetail(p profile.Profile, w, h int) string {
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, s string) []string { return strings.Split(st.Width(inner).Render(s), "\n") }
	body := []string{style.S.Big.Render(p.Label()) + "  " + envBadge(p.Env), ""}
	row := func(k, v string) {
		body = append(body, style.S.Muted.Render(layout.Fit(k, 10))+style.S.Text.Render(v))
	}
	if t, err := p.Target(); err == nil {
		row("database", t.String())
	}
	if p.SSH != "" {
		row("through", "ssh "+p.SSH)
	}
	row("password", map[profile.Password]string{
		profile.Keychain: "from the keychain (asked once)", profile.Prompt: "asked every time",
		profile.FromEnv: "PGPASSWORD, ~/.pgpass or MYSQL_PWD", profile.None: "none",
	}[p.Password])
	if p.ReadOnly {
		row("writes", "refused: read-only")
	} else if p.Env == profile.Production {
		row("writes", "asked about, one by one")
	}
	if p == m.prof {
		body = append(body, "")
		switch m.state {
		case connecting:
			body = append(body, style.FG(colWait()).Render("○ connecting…"))
			if m.warn != "" {
				body = append(body, "")
				body = append(body, wrap(style.FG(colWait()), m.warn)...)
			}
		case connected:
			body = append(body, style.FG(colOK()).Render("● connected"))
		case failed:
			body = append(body, style.FG(colBad()).Bold(true).Render("Could not connect"))
			body = append(body, wrap(style.S.Text, m.connErr.Error())...)
			body = append(body, "")
			body = append(body, wrap(style.S.Muted, "quarry doctor "+doctorArg(p)+" checks each step: the name, the port, the tunnel, TLS, the login.")...)
		}
	}
	return widget.Card("Connection", "", body, w, h, false)
}

func doctorArg(p profile.Profile) string {
	if p.Name != "" {
		return p.Name
	}
	return "<connection string>"
}
