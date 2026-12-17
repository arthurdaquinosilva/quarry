package ui

import (
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/settings"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// command is one thing the palette can do: press key in a view.
type command struct {
	name string
	keys string // as shown, the key that does it directly
	tab  tab
	grid bool   // in the result, not the editor
	key  string // what is pressed
}

var commands = []command{
	{"Run the statement under the cursor", "ctrl+r", tabQuery, false, "ctrl+r"},
	{"Run the whole editor as a script", "ctrl+g", tabQuery, false, "ctrl+g"},
	{"Explain the statement (plan)", "ctrl+x", tabQuery, false, "ctrl+x"},
	{"Check the statement before running it: will it be fast, what it locks", "ctrl+f", tabQuery, false, "ctrl+f"},
	{"Format the statement", "ctrl+q", tabQuery, false, "ctrl+q"},
	{"New query tab", "ctrl+t", tabQuery, false, "ctrl+t"},
	{"Next query tab", "ctrl+n", tabQuery, false, "ctrl+n"},
	{"Previous query tab", "[", tabQuery, false, "ctrl+pgup"},
	{"Close the query tab", "ctrl+w", tabQuery, false, "ctrl+w"},
	{"History of statements run", "ctrl+l", tabQuery, false, "ctrl+l"},
	{"Save the query by name", "ctrl+s", tabQuery, false, "ctrl+s"},
	{"Vi keys on or off", "ctrl+v", tabQuery, false, "ctrl+v"},
	{"Commit the transaction", "C", tabQuery, true, "C"},
	{"Roll back the transaction", "R", tabQuery, true, "R"},
	{"Manual commit on or off", "T", tabQuery, true, "T"},
	{"Write preview on or off", "", tabQuery, true, "palette:preview"},
	{"Export the result (CSV, JSON, Parquet, SQL)", "x", tabQuery, true, "x"},
	{"Filter the result", "/", tabQuery, true, "/"},
	{"Profile the column (nulls, distinct, most common)", "p", tabQuery, true, "p"},
	{"Edit the cell", "c", tabQuery, true, "c"},
	{"Connections", "ctrl+o", tabQuery, false, "ctrl+o"},
	{"Schema browser", "2", tabSchema, false, ""},
	{"Compare schemas with another connection", "=", tabSchema, false, "="},
	{"Relations of the table (ER diagram)", "r", tabSchema, false, "r"},
	{"Schema map: every table by its references", "m", tabSchema, false, "m"},
	{"Read the catalog again", "R", tabSchema, false, "R"},
	{"Plan view", "3", tabPlan, false, ""},
	{"Activity: sessions, locks, sizes", "4", tabActivity, false, ""},
	{"Top queries: statements by total time", "t", tabActivity, false, "t"},
	{"Learn: how databases work", "5", tabLearn, false, ""},
	{"All keys", "?", tabQuery, true, "?"},
	{"Quit", "q", tabQuery, true, "q"},
}

type paletteState struct {
	in  textinput.Model
	cur widget.Cursor
}

func (m Model) openPalette() (Model, tea.Cmd) {
	in := newInput()
	in.Prompt = "› "
	in.Placeholder = "type to find a command"
	in.Focus()
	m.palette = &paletteState{in: in}
	return m, textinput.Blink
}

// matches are the commands whose name holds every word typed, in any
// order, or whose key is what was typed.
func (p *paletteState) matches() []command {
	words := strings.Fields(strings.ToLower(p.in.Value()))
	var out []command
	for _, c := range commands {
		name := strings.ToLower(c.name)
		ok := true
		for _, w := range words {
			if !strings.Contains(name, w) && w != strings.ToLower(c.keys) {
				ok = false
			}
		}
		if ok {
			out = append(out, c)
		}
	}
	return out
}

func (m Model) paletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := m.palette
	list := p.matches()
	switch msg.String() {
	case "esc", "ctrl+p", "ctrl+c":
		m.palette = nil
		return m, nil
	case "up", "ctrl+k":
		p.cur.Move(-1, len(list), m.paletteRows())
		return m, nil
	case "down", "ctrl+j":
		p.cur.Move(1, len(list), m.paletteRows())
		return m, nil
	case "enter":
		m.palette = nil
		if p.cur.Pos >= len(list) {
			return m, nil
		}
		return m.do(list[p.cur.Pos])
	}
	var cmd tea.Cmd
	p.in, cmd = p.in.Update(msg)
	p.cur = widget.Cursor{}
	return m, cmd
}

// do carries out c, as pressing its key in its view would.
func (m Model) do(c command) (tea.Model, tea.Cmd) {
	m.tab = c.tab
	if c.key == "" {
		return m, nil
	}
	if c.key == "palette:preview" {
		m.set.PreviewWrites = !m.set.PreviewWrites
		m.note = "write preview off: writes run at once"
		if m.set.PreviewWrites {
			m.note = "write preview on: a write is shown before it runs"
		}
		if m.opts.SettingsPath != "" {
			if err := settings.Save(m.opts.SettingsPath, m.set); err != nil {
				m.note, m.noteErr = "changed, but not saved: "+err.Error(), true
			}
		}
		return m, nil
	}
	if c.tab == tabQuery && m.state == connected {
		if c.grid {
			m.q().focus = focusGrid
		} else {
			m.q().focus = focusEditor
		}
	}
	return m.Update(pressKey(c.key))
}

// pressKey is the key message a terminal sends for k.
func pressKey(k string) tea.KeyMsg {
	named := map[string]tea.KeyType{
		"ctrl+r": tea.KeyCtrlR, "ctrl+g": tea.KeyCtrlG, "ctrl+x": tea.KeyCtrlX, "ctrl+f": tea.KeyCtrlF, "ctrl+n": tea.KeyCtrlN, "ctrl+q": tea.KeyCtrlQ,
		"ctrl+t": tea.KeyCtrlT, "ctrl+w": tea.KeyCtrlW, "ctrl+l": tea.KeyCtrlL, "ctrl+s": tea.KeyCtrlS,
		"ctrl+v": tea.KeyCtrlV, "ctrl+pgup": tea.KeyCtrlPgUp, "ctrl+o": tea.KeyCtrlO,
	}
	if t, ok := named[k]; ok {
		return tea.KeyMsg{Type: t}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}

func (m Model) paletteView(w, h int) (string, []string) {
	p := m.palette
	list := p.matches()
	t := widget.Table{
		Columns: []widget.Column{
			{ID: 0, Title: "Command", Width: 20, Flex: true},
			{ID: 1, Title: "Key", Width: 8, Right: true, Prio: 1},
		},
		Rows:   len(list),
		Cursor: p.cur,
		Empty:  "no command has those words",
		Above:  []string{inputView(p.in), ""},
		Cell: func(i int, c widget.Column, sel bool) string {
			v := list[i].name
			if c.ID == 1 {
				v = list[i].keys
				if !sel {
					return style.S.Key.Render(v)
				}
				return v
			}
			if sel {
				return v
			}
			return style.S.Text.Render(v)
		},
	}
	return t.Render("Commands", "", w, h, true), []string{chrome.Hint("↑↓", "choose"), chrome.Hint("enter", "do it"), chrome.Hint("esc", "close")}
}

// paletteRows is how many commands the palette shows at once.
func (m Model) paletteRows() int {
	_, bh := chrome.BodySize(m.w, m.h)
	return max(1, widget.CardBody(bh)-3)
}
