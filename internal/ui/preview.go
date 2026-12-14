package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/settings"
	"github.com/arthurdaquinosilva/quarry/internal/spill"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// previewState is a write run and rolled back, shown before it runs for
// real.
type previewState struct {
	st      sqltext.Stmt
	info    sqltext.Info
	p       *db.Preview
	err     error
	running bool
	started time.Time
}

type previewMsg struct {
	id  int
	st  sqltext.Stmt
	p   *db.Preview
	err error
	tx  db.TxState
}

// preview runs st's write in a transaction rolled back, to show it first.
func (m Model) preview(q *queryTab, st sqltext.Stmt, info sqltext.Info) (Model, tea.Cmd) {
	if q.unapplied() {
		return m.discardEdits(func(m Model) (Model, tea.Cmd) { return m.preview(q, st, info) })
	}
	if q.sess == nil {
		m.note, m.noteErr = "the tab's connection is not open yet: try again in a moment", true
		return m, nil
	}
	if q.res != nil {
		q.res.Close()
		q.res = nil
	}
	q.err, q.script, q.edits = nil, nil, nil
	q.preview = &previewState{st: st, info: info, running: true, started: time.Now()}
	q.running, q.started, q.ran = true, time.Now(), st
	q.focus = focusGrid
	s, id := q.sess, q.id
	return m, tea.Batch(func() tea.Msg {
		p, err := s.Preview(context.Background(), st.Text)
		return previewMsg{id: id, st: st, p: p, err: err, tx: s.TxState()}
	}, m.tick())
}

func (m Model) updatePreview(msg previewMsg) (Model, tea.Cmd) {
	q := m.find(msg.id)
	if q == nil || q.preview == nil || q.preview.st != msg.st {
		return m, nil
	}
	q.running = false
	q.tx = msg.tx
	pv := q.preview
	pv.running, pv.p, pv.err = false, msg.p, msg.err
	if msg.err != nil && db.IsConnLost(msg.err) {
		q.preview = nil
		return m.lost(q)
	}
	return m, nil
}

// previewKey answers the preview: enter runs the write for real, esc
// drops it.
func (m Model) previewKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	q := m.q()
	pv := q.preview
	switch msg.String() {
	case "ctrl+c":
		if pv.running {
			return m.cancel(q)
		}
		q.preview = nil
	case "esc", "n", "q":
		if pv.running {
			return m, nil
		}
		q.preview = nil
		q.focus = focusEditor
		m.note, m.noteErr = "not run: nothing was written", false
	case "enter", "y":
		if pv.running || pv.err != nil {
			if pv.err != nil {
				q.preview = nil
				q.focus = focusEditor
			}
			return m, nil
		}
		q.preview = nil
		return m.confirmAndStart(q, pv.st, pv.info)
	}
	return m, nil
}

// confirmAndStart runs a statement, asking first when it destroys data or
// writes to production.
func (m Model) confirmAndStart(q *queryTab, st sqltext.Stmt, info sqltext.Info) (Model, tea.Cmd) {
	var ask string
	if info.Danger != "" {
		ask = fmt.Sprintf("%s %s.", info.Verb, info.Danger)
	}
	if m.prof.Env == profile.Production && info.Writes {
		if ask == "" {
			ask = info.Verb + " writes."
		}
		ask = fmt.Sprintf("PRODUCTION (%s): %s", safe.Line(m.prof.Label()), ask)
	}
	if ask != "" {
		m.question = &question{
			msg: ask + " Run it?",
			yes: func(m Model) (Model, tea.Cmd) { return m.start(m.q(), st, st.Text) },
		}
		return m, nil
	}
	return m.start(q, st, st.Text)
}

func (m Model) previewCard(q *queryTab, w, h int) string {
	pv := q.preview
	inner := widget.CardInner(w)
	wrap := func(st interface{ Render(...string) string }, s string) []string {
		var out []string
		for _, l := range format.Wrap(s, inner) {
			out = append(out, st.Render(l))
		}
		return out
	}
	title := "Preview: " + pv.info.Verb
	switch {
	case pv.running:
		body := []string{style.S.Big.Render(took(time.Since(pv.started))), style.S.Muted.Render("running it in a transaction that is rolled back · ctrl+c cancels it"), ""}
		body = append(body, wrap(style.S.Subtle, oneLine(pv.st.Text))...)
		return widget.Card(title, style.FG(colWait()).Render("●"), body, w, h, true)
	case pv.err != nil:
		body := wrap(style.FG(colBad()), safe.Line(pv.err.Error()))
		if hint := db.ErrorHint(pv.err); hint != "" {
			body = append(body, "")
			body = append(body, wrap(style.S.Subtle, hint)...)
		}
		body = append(body, "", style.S.Muted.Render("It failed in the preview, so nothing was written. enter or esc goes back to the editor."))
		return widget.Card(title, "", body, w, h, true)
	}
	p := pv.p
	table := safe.Line(p.Table)
	if table == "" {
		table = "the table"
	}
	verb := map[string]string{"UPDATE": "Updates", "DELETE": "Deletes", "INSERT": "Inserts", "REPLACE": "Replaces", "MERGE": "Merges", "UPSERT": "Upserts"}[p.Verb]
	head := fmt.Sprintf("%s %s", verb, plural(int(max(0, p.Affected)), "row"))
	if p.Affected < 0 {
		head = verb + " rows"
	}
	body := []string{style.S.Big.Render(head) + style.S.Muted.Render(" in "+table)}
	// What else it wrote: cascades and triggers.
	var also []string
	for _, e := range p.Effects {
		name := shortTable(e.Table)
		if name == shortTable(p.Table) {
			continue
		}
		var parts []string
		for _, x := range []struct {
			n    int64
			what string
		}{{e.Deleted, "deleted"}, {e.Updated, "updated"}, {e.Inserted, "inserted"}} {
			if x.n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", x.n, x.what))
			}
		}
		also = append(also, safe.Line(name)+": "+strings.Join(parts, ", "))
	}
	if p.Cascaded > 0 {
		also = append(also, fmt.Sprintf("%s more by cascades and triggers", plural(int(p.Cascaded), "row")))
	}
	if len(also) > 0 {
		body = append(body, style.FG(colWarn()).Render("and, through foreign keys and triggers:"))
		for _, a := range also {
			body = append(body, "  "+style.S.Text.Render(a))
		}
	}
	facts := []string{fmt.Sprintf("ran in %s, then rolled back: nothing was written", took(p.Took))}
	if len(p.Locks) > 0 {
		facts = append(facts, "locks it takes: "+safe.Line(strings.Join(p.Locks, ", ")))
	}
	if q.tx == db.TxOpen {
		facts = append(facts, "your transaction stays open: running it adds to it, and COMMIT keeps it")
	}
	for _, f := range facts {
		body = append(body, wrap(style.S.Muted, f)...)
	}
	body = append(body, "")
	body = append(body, m.previewRows(p, inner)...)
	info := style.S.Muted.Render("enter runs it · esc drops it")
	if m.prof.Env == profile.Production {
		info = style.FG(colBad()).Render("PRODUCTION") + style.S.Muted.Render(" · enter asks, then runs it")
	}
	return widget.Card(title, info, body, w, h, true)
}

// previewRows shows the sampled rows: for an UPDATE with the rows as they
// were, only what changed, old → new; otherwise the rows.
func (m Model) previewRows(p *db.Preview, inner int) []string {
	if len(p.After) == 0 {
		if p.Verb == "UPDATE" || p.Verb == "DELETE" {
			return []string{style.S.Muted.Render("The database cannot show the rows it would write; the count above is what it reported.")}
		}
		return nil
	}
	label := "The rows as they would be"
	if p.Verb == "DELETE" {
		label = "The rows it deletes"
	}
	if p.More {
		label += fmt.Sprintf(" (the first %d)", len(p.After))
	}
	out := []string{style.S.Title.Render(label)}
	if p.Before != nil {
		for i, after := range p.After {
			before := p.Before[i]
			var changes []string
			key := ""
			for c := range p.Columns {
				if key == "" {
					key = p.Columns[c] + " " + cellText(after[c])
				}
				if cellText(before[c]) != cellText(after[c]) {
					changes = append(changes, style.S.Subtle.Render(safe.Line(p.Columns[c])+" ")+
						style.FG(colBad()).Render(cellText(before[c]))+style.S.Faint.Render(" → ")+style.FG(colOK()).Render(cellText(after[c])))
				}
			}
			if len(changes) == 0 {
				changes = []string{style.S.Faint.Render("no value changes")}
			}
			line := style.S.Muted.Render(safe.Line(key)+"  ") + strings.Join(changes, style.S.Faint.Render(" · "))
			out = append(out, layout.Fit(line, inner))
		}
		return out
	}
	// A small table: as many columns as fit.
	widths := make([]int, len(p.Columns))
	for c, name := range p.Columns {
		widths[c] = min(24, displayWidth(name))
		for _, r := range p.After {
			widths[c] = min(24, max(widths[c], displayWidth(cellText(r[c]))))
		}
	}
	row := func(cells []string, st func(int) interface{ Render(...string) string }) string {
		var b strings.Builder
		x := 0
		for c, s := range cells {
			if x+widths[c] > inner {
				break
			}
			b.WriteString(st(c).Render(layout.Fit(s, widths[c])) + "  ")
			x += widths[c] + 2
		}
		return b.String()
	}
	out = append(out, row(p.Columns, func(int) interface{ Render(...string) string } { return style.S.Subtle }))
	for _, r := range p.After {
		cells := make([]string, len(r))
		for c := range r {
			cells[c] = cellText(r[c])
		}
		out = append(out, row(cells, func(int) interface{ Render(...string) string } { return style.S.Text }))
	}
	return out
}

func shortTable(t string) string {
	if i := strings.LastIndex(t, "."); i >= 0 {
		return strings.Trim(t[i+1:], `"`)
	}
	return strings.Trim(t, `"`)
}

// ── transactions ─────────────────────────────────────────────────────

type txMsg struct {
	id    int
	what  string
	state db.TxState
	err   error
}

// endTx commits or rolls back the tab's transaction.
func (m Model) endTx(q *queryTab, commit bool) (Model, tea.Cmd) {
	if q.sess == nil || q.tx == db.TxNone {
		m.note, m.noteErr = "no transaction open in this tab", false
		return m, nil
	}
	if q.running {
		m.note, m.noteErr = "a statement is running: ctrl+c cancels it", true
		return m, nil
	}
	s, id := q.sess, q.id
	what := "rolled back"
	if commit {
		what = "committed"
		if q.tx == db.TxFailed {
			m.note, m.noteErr = "the transaction failed: only R (rollback) ends it", true
			return m, nil
		}
		if m.prof.Env == profile.Production {
			m.question = &question{msg: "PRODUCTION (" + safe.Line(m.prof.Label()) + "): commit the transaction?", yes: func(m Model) (Model, tea.Cmd) {
				return m, txCmd(id, s, true)
			}}
			return m, nil
		}
	}
	m.note = what + "…"
	return m, txCmd(id, s, commit)
}

func txCmd(id int, s *db.Session, commit bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		var err error
		what := "rolled back"
		if commit {
			what = "committed"
			err = s.Commit(ctx)
		} else {
			err = s.Rollback(ctx)
		}
		return txMsg{id: id, what: what, state: s.TxState(), err: err}
	}
}

func (m Model) updateTx(msg txMsg) (Model, tea.Cmd) {
	q := m.find(msg.id)
	if q == nil {
		return m, nil
	}
	q.tx = msg.state
	if msg.err != nil {
		m.note, m.noteErr = msg.err.Error(), true
		return m, nil
	}
	m.note, m.noteErr = "transaction "+msg.what, false
	if msg.what == "committed" {
		return m, m.reloadCatalog()
	}
	return m, nil
}

// toggleManualCommit switches between each statement committing on its
// own and quarry beginning a transaction before the first write.
func (m Model) toggleManualCommit() (Model, tea.Cmd) {
	m.set.ManualCommit = !m.set.ManualCommit
	m.note, m.noteErr = "auto-commit: each statement is kept as it runs", false
	if m.set.ManualCommit {
		m.note = "manual commit: a transaction begins before the first write; C commits, R rolls back"
	}
	if m.opts.SettingsPath != "" {
		if err := settings.Save(m.opts.SettingsPath, m.set); err != nil {
			m.note, m.noteErr = "changed, but not saved: "+err.Error(), true
		}
	}
	return m, nil
}

// txBadge is the tab's transaction, for its card's title.
func txBadge(q *queryTab) string {
	switch q.tx {
	case db.TxOpen:
		return style.FG(colWarn()).Render("● transaction open")
	case db.TxFailed:
		return style.FG(colBad()).Render("● transaction failed: R rolls back")
	}
	return ""
}

// txHints are the keys for an open transaction.
func txHints(q *queryTab) []string {
	switch q.tx {
	case db.TxOpen:
		return []string{chrome.Hint("C", "commit"), chrome.Hint("R", "rollback")}
	case db.TxFailed:
		return []string{chrome.Hint("R", "rollback")}
	}
	return nil
}

func cellText(c spill.Cell) string {
	if c.Null {
		return "NULL"
	}
	return c.Text
}
