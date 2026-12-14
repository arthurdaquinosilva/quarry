package ui

import (
	"github.com/arthurdaquinosilva/quarry/internal/history"
)

// tabsKey names the open connection for its kept tabs: its saved name, or
// its connection string, which holds no password.
func (m *Model) tabsKey() string {
	if m.prof.Name != "" {
		return "name:" + m.prof.Name
	}
	return "url:" + m.prof.URL
}

// keepTabs saves the query tabs of the open connection, to be put back
// the next time it opens.
func (m *Model) keepTabs() {
	if m.opts.TabsDir == "" || !m.set.RestoreTabs || m.db == nil {
		return
	}
	t := history.Tabs{Active: m.qi}
	for _, q := range m.queries {
		t.Tabs = append(t.Tabs, history.Tab{Text: q.ed.Text(), Offset: q.ed.Offset()})
	}
	if err := history.SaveTabs(m.opts.TabsDir, m.tabsKey(), t, m.db.Dialect); err != nil {
		m.note, m.noteErr = "the tabs could not be kept: "+err.Error(), true
	}
}

// restoreTabs puts back the tabs kept for the connection just opened,
// unless something has been typed meanwhile.
func (m *Model) restoreTabs() {
	if m.opts.TabsDir == "" || !m.set.RestoreTabs {
		return
	}
	for _, q := range m.queries {
		if q.ed.Text() != "" {
			return
		}
	}
	t, err := history.LoadTabs(m.opts.TabsDir, m.tabsKey())
	if err != nil {
		m.note, m.noteErr = "the tabs kept from last time could not be read: "+err.Error(), true
		return
	}
	if len(t.Tabs) == 0 {
		return
	}
	for _, q := range m.queries {
		q.close()
	}
	m.queries, m.qi = nil, 0
	for _, kt := range t.Tabs {
		q := m.newQuery(kt.Text)
		q.ed.SetOffset(kt.Offset)
	}
	m.qi = max(0, min(t.Active, len(m.queries)-1))
	if m.note == "" {
		m.note = plural(len(t.Tabs), "tab") + " as you left them"
	}
}
