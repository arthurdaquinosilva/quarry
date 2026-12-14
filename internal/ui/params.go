package ui

import (
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// withParams asks in the footer for a value for each of st's placeholders
// (:name, $1, ?), each offered as last typed in this tab, then hands then
// the statement with the values in place. A statement without any goes
// straight on.
func (m Model) withParams(q *queryTab, st sqltext.Stmt, then func(Model, sqltext.Stmt) (Model, tea.Cmd)) (Model, tea.Cmd) {
	names := sqltext.Params(st.Text, m.db.Dialect)
	if len(names) == 0 {
		return then(m, st)
	}
	if q.params == nil {
		q.params = map[string]string{}
	}
	values := map[string]string{}
	var ask func(m Model, i int) (Model, tea.Cmd)
	ask = func(m Model, i int) (Model, tea.Cmd) {
		if i == len(names) {
			bound := st
			bound.Text = sqltext.Bind(st.Text, m.db.Dialect, values)
			return then(m, bound)
		}
		name := names[i]
		in := newInput()
		in.Prompt = ""
		in.Placeholder = "text is quoted; numbers, null, true and 'quoted' go as they are"
		in.SetValue(q.params[name])
		in.CursorEnd()
		in.Focus()
		label := "value for " + safe.Line(name)
		if len(names) > 1 {
			label = fmt.Sprintf("%s (%d of %d)", label, i+1, len(names))
		}
		m.prompt = &prompt{label: label, in: in, done: func(m Model, typed string) (Model, tea.Cmd) {
			q.params[name] = typed
			values[name] = sqltext.Literal(typed, m.db.Dialect)
			return ask(m, i+1)
		}, cancel: func(m Model) Model {
			m.note = "not run: no value given"
			return m
		}}
		return m, textinput.Blink
	}
	return ask(m, 0)
}
