package ui

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/history"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// A script is every statement in the editor, run in order in the tab's
// session. It stops at the first error, which is marked in the editor
// like a single statement's. The last statement's rows, if it returns
// any, fill the grid; the rows of earlier SELECTs are not kept, since
// the session must be free for the next statement.

// scriptRun is a script that is running or has run.
type scriptRun struct {
	stmts []sqltext.Stmt
	steps []scriptStep // the statements that finished
	at    atomic.Int32 // the statement running now, for the timer card
	stop  atomic.Bool  // ctrl+c: run no more
	took  time.Duration
}

// scriptStep is one finished statement.
type scriptStep struct {
	verb     string
	text     string
	affected int64
	counted  bool
	took     time.Duration
}

type scriptMsg struct {
	id    int
	run   *scriptRun
	steps []scriptStep
	res   *db.Result // the last statement's rows, when it returns some
	err   error
	at    int // the statement that failed
	took  time.Duration
}

// runScript runs every statement in the editor, asking first when any
// destroys data or writes to production.
func (m Model) runScript() (Model, tea.Cmd) {
	q := m.q()
	stmts := sqltext.Split(q.ed.Text(), m.db.Dialect)
	var run []sqltext.Stmt
	for _, st := range stmts {
		if strings.TrimSpace(st.Text) != "" {
			run = append(run, st)
		}
	}
	if len(run) == 0 {
		m.note, m.noteErr = "nothing to run", false
		return m, nil
	}
	if len(run) == 1 {
		q.ed.SetOffset(run[0].Start)
		return m.runCurrent()
	}
	var danger []string
	writes := 0
	for _, st := range run {
		info := sqltext.Classify(st.Text, m.db.Dialect)
		if info.Writes {
			writes++
			if m.db.ReadOnly {
				m.note, m.noteErr = fmt.Sprintf("read-only connection: the script's %s changes the database", info.Verb), true
				return m, nil
			}
		}
		if info.Danger != "" {
			danger = append(danger, fmt.Sprintf("%s %s", info.Verb, info.Danger))
		}
	}
	var ask []string
	if m.prof.Env == profile.Production && writes > 0 {
		ask = append(ask, fmt.Sprintf("PRODUCTION (%s): %d of the %d statements write.", safe.Line(m.prof.Label()), writes, len(run)))
	}
	switch len(danger) {
	case 0:
	case 1:
		ask = append(ask, danger[0]+".")
	default:
		ask = append(ask, fmt.Sprintf("%d statements destroy data, first: %s.", len(danger), danger[0]))
	}
	if len(ask) > 0 {
		m.question = &question{
			msg: strings.Join(ask, " ") + " Run the script?",
			yes: func(m Model) (Model, tea.Cmd) { return m.startScript(m.q(), run) },
		}
		return m, nil
	}
	return m.startScript(q, run)
}

func (m Model) startScript(q *queryTab, stmts []sqltext.Stmt) (Model, tea.Cmd) {
	if q.sess == nil {
		m.note, m.noteErr = "the session is not open yet", true
		if q.sessErr != nil {
			q.sessErr = nil
			return m, m.openSession(q)
		}
		return m, nil
	}
	if q.res != nil {
		q.res.Close()
		q.res = nil
	}
	sr := &scriptRun{stmts: stmts}
	q.script = sr
	q.ran, q.base, q.sortCol, q.filter = stmts[0], "", -1, ""
	q.err, q.errAt, q.detail = nil, -1, false
	q.row, q.col, q.colOff, q.widths, q.measured, q.toEnd = widget.Cursor{}, 0, 0, nil, 0, false
	q.running, q.started = true, time.Now()
	return m, tea.Batch(script(q.id, q.sess, sr), m.tick())
}

func script(id int, s *db.Session, sr *scriptRun) tea.Cmd {
	return func() tea.Msg {
		start := time.Now()
		msg := scriptMsg{id: id, run: sr}
		for i, st := range sr.stmts {
			if sr.stop.Load() {
				msg.err, msg.at = errStopped, i
				break
			}
			sr.at.Store(int32(i))
			t0 := time.Now()
			r, err := s.Run(context.Background(), st.Text)
			if err != nil {
				msg.err, msg.at = err, i
				break
			}
			last := i == len(sr.stmts)-1
			if last && len(r.Columns) > 0 {
				msg.res = r
				break
			}
			step := scriptStep{verb: r.Info.Verb, text: st.Text, took: time.Since(t0)}
			if len(r.Columns) > 0 {
				r.Close()
			} else {
				step.affected, step.counted = r.Affected()
				r.Close()
			}
			if err := r.Err(); err != nil && len(r.Columns) == 0 {
				msg.err, msg.at = err, i
				break
			}
			msg.steps = append(msg.steps, step)
		}
		msg.took = time.Since(start)
		return msg
	}
}

var errStopped = fmt.Errorf("stopped: ctrl+c")

func (m Model) updateScript(msg scriptMsg) (Model, tea.Cmd) {
	q := m.find(msg.id)
	if q == nil || q.script != msg.run {
		if msg.res != nil {
			msg.res.Close()
		}
		return m, nil
	}
	sr := q.script
	sr.steps, sr.took = msg.steps, msg.took
	q.running = false
	var recs []tea.Cmd
	for _, st := range msg.steps {
		rows := int64(-1)
		if st.counted {
			rows = st.affected
		}
		recs = append(recs, m.record(history.Entry{SQL: st.text, Ms: float64(st.took) / float64(time.Millisecond), Rows: rows}))
	}
	if msg.err != nil && msg.at < len(sr.stmts) && msg.err != errStopped {
		recs = append(recs, m.record(history.Entry{SQL: sr.stmts[msg.at].Text, Rows: -1, Err: msg.err.Error()}))
	}
	if msg.res != nil {
		recs = append(recs, m.record(history.Entry{SQL: sr.stmts[len(sr.stmts)-1].Text, Rows: -1}))
	}
	m, cmd := m.finishScript(q, msg)
	return m, tea.Batch(append(recs, cmd)...)
}

func (m Model) finishScript(q *queryTab, msg scriptMsg) (Model, tea.Cmd) {
	sr := q.script
	if msg.err != nil {
		q.err = msg.err
		q.ran = sr.stmts[msg.at]
		if pos := db.ErrorPosition(msg.err); pos > 0 {
			rs := []rune(q.ran.Text)
			q.errAt = q.ran.Start + len(string(rs[:min(pos-1, len(rs))]))
		}
		if db.IsConnLost(msg.err) {
			return m.lost(q)
		}
		return m, m.reloadAfter(sr)
	}
	q.ran = sr.stmts[len(sr.stmts)-1]
	cmds := []tea.Cmd{m.reloadAfter(sr)}
	if msg.res != nil {
		q.res, q.base = msg.res, q.ran.Text
		q.focus = focusGrid
		cmds = append(cmds, waitRows(q.id, q.res))
	}
	return m, tea.Batch(cmds...)
}

// reloadAfter reloads the catalog when the script changed the schema.
func (m Model) reloadAfter(sr *scriptRun) tea.Cmd {
	for _, st := range sr.steps {
		switch st.verb {
		case "CREATE", "ALTER", "DROP", "RENAME", "COMMENT":
			return m.reloadCatalog()
		}
	}
	return nil
}

// scriptCard shows a script: running, failed, or done.
func (m Model) scriptCard(q *queryTab, w, h int, focused bool) string {
	sr := q.script
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, s string) []string { return strings.Split(st.Width(inner).Render(s), "\n") }
	n := len(sr.stmts)
	if q.running {
		at := int(sr.at.Load())
		body := []string{style.S.Big.Render(took(time.Since(q.started))),
			style.S.Muted.Render(fmt.Sprintf("statement %d of %d · ctrl+c stops the script", at+1, n)), ""}
		body = append(body, wrap(style.S.Subtle, oneLine(sr.stmts[at].Text))...)
		return widget.Card("Running script", style.FG(colWait()).Render("●"), body, w, h, focused)
	}
	var body []string
	title := "Script"
	if q.err != nil {
		title = "Script stopped"
		done := len(sr.steps)
		if sr.stop.Load() {
			body = append(body, style.FG(colWait()).Bold(true).Render(fmt.Sprintf("cancelled at statement %d of %d", done+1, n)), "")
		} else {
			body = append(body, style.FG(colBad()).Bold(true).Render(fmt.Sprintf("statement %d of %d failed", done+1, n)), "")
			body = append(body, m.errorBody(q, inner)...)
		}
		body = append(body, "")
		if done > 0 {
			kept := "The " + plural(done, "statement") + " before it ran and are kept"
			if done == 1 {
				kept = "The statement before it ran and is kept"
			}
			body = append(body, wrap(style.S.Muted, kept+"; if the script began a transaction, it is still open: COMMIT or ROLLBACK it.")...)
		} else {
			body = append(body, wrap(style.S.Muted, "Nothing before it ran.")...)
		}
	} else {
		var changed int64
		for _, st := range sr.steps {
			changed += st.affected
		}
		head := style.FG(colOK()).Render("✓ ") + style.S.Big.Render(plural(n, "statement")) + style.S.Muted.Render("  in "+took(sr.took))
		body = append(body, head)
		if changed > 0 {
			body = append(body, style.S.Muted.Render(plural64(changed, "row")+" changed"))
		}
	}
	body = append(body, "")
	room := widget.CardBody(h) - len(body)
	steps := sr.steps
	if len(steps) > room {
		steps = steps[len(steps)-max(0, room):]
	}
	for _, st := range steps {
		line := style.FG(colOK()).Render("✓ ") + style.S.Text.Render(layout8(st.verb))
		if st.counted && st.affected > 0 {
			line += style.S.Muted.Render(layout10(plural64(st.affected, "row")))
		} else {
			line += strings.Repeat(" ", 10)
		}
		rest := max(0, inner-lipgloss.Width(line)-1)
		line += " " + style.S.Subtle.Render(clip(oneLine(st.text), rest))
		body = append(body, line)
	}
	return widget.Card(title, "", body, w, h, focused)
}

func layout8(s string) string  { return fmt.Sprintf("%-8s", s) }
func layout10(s string) string { return fmt.Sprintf("%-10s", s) }

func clip(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r))+1 > w {
		r = r[:len(r)-1]
	}
	if w <= 0 {
		return ""
	}
	return string(r) + "…"
}

func plural(n int, noun string) string { return plural64(int64(n), noun) }

func plural64(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	switch {
	case noun == "index":
		return count(n) + " indexes"
	case strings.HasSuffix(noun, "s") || strings.HasSuffix(noun, "x") || strings.HasSuffix(noun, "ch"):
		return count(n) + " " + noun + "es"
	}
	return count(n) + " " + noun + "s"
}
