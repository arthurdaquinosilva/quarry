package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/quarry/internal/history"
	"github.com/arthurdaquinosilva/quarry/internal/settings"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

type focus int

const (
	focusEditor focus = iota
	focusGrid
)

// queryTab is one editor and the result of what it last ran, in its own
// session.
type queryTab struct {
	id    int
	name  string
	ed    *editor.Editor
	focus focus
	comp  *completion // the completion list, while it is open

	sess    *db.Session
	sessErr error
	pending string     // a statement waiting for the session to open
	script  *scriptRun // the script that ran last, while its card shows

	running bool // a statement is executing, before its result arrives
	started time.Time
	ran     sqltext.Stmt // what ran, with its place in the editor then
	base    string       // the statement before sort and filter were added
	res     *db.Result
	err     error
	errAt   int // byte offset in the editor of the error, or -1

	sortCol  int // the column sorted by, or -1
	sortDesc bool
	filter   string // a WHERE condition on the result

	row      widget.Cursor
	col      int
	colOff   int // the first unfrozen column in view
	frozen   int // columns held at the left
	widths   []int
	numeric  []bool // right-aligned: a numeric type, or no type and only numbers seen
	measured int    // rows measured into widths
	toEnd    bool   // move to the last row once every row has arrived
	detail   bool   // the selected value in full

	edits *edits // changes queued on the result, not applied yet

	preview *previewState     // a write shown before it runs
	closing bool              // closing was confirmed
	params  map[string]string // the value last typed for each placeholder
	profile *profileState     // a column of the result described
	tx      db.TxState        // the session's transaction, as last seen
}

func (q *queryTab) close() {
	if q.res != nil {
		q.res.Close()
	}
	if q.sess != nil {
		q.sess.Close()
	}
}

// newQuery opens a new query tab holding text and makes it active.
func (m *Model) newQuery(text string) *queryTab {
	m.nextID++
	n := 1
	for taken := true; taken; n++ {
		taken = false
		for _, q := range m.queries {
			if q.name == fmt.Sprintf("Query %d", n) {
				taken = true
			}
		}
		if !taken {
			break
		}
	}
	q := &queryTab{id: m.nextID, name: fmt.Sprintf("Query %d", n), ed: editor.New(text), sortCol: -1, errAt: -1}
	q.ed.SetVi(m.set.Vi)
	m.queries = append(m.queries, q)
	m.qi = len(m.queries) - 1
	return q
}

func (m Model) q() *queryTab { return m.queries[m.qi] }

func (m Model) find(id int) *queryTab {
	for _, q := range m.queries {
		if q.id == id {
			return q
		}
	}
	return nil
}

func (m Model) running() bool {
	for _, q := range m.queries {
		if q.running || (q.res != nil && q.res.Fetching()) {
			return true
		}
	}
	return false
}

type sessionMsg struct {
	id   int
	sess *db.Session
	err  error
}

type runMsg struct {
	id      int
	res     *db.Result
	err     error
	tx      db.TxState
	txKnown bool
}

type rowsMsg struct {
	id  int
	res *db.Result
}

type cancelMsg struct{ err error }

type catalogMsg struct {
	cat *db.Catalog
	err error
}

func (m Model) openSession(q *queryTab) tea.Cmd {
	d, id := m.db, q.id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s, err := d.Session(ctx)
		return sessionMsg{id, s, err}
	}
}

func (m Model) reloadCatalog() tea.Cmd {
	d := m.db
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), catalogTimeout)
		defer cancel()
		c, err := d.Catalog(ctx)
		return catalogMsg{c, err}
	}
}

// catalogTimeout bounds reading a catalog: thousands of tables take a
// while, and the screen says it is reading meanwhile.
const catalogTimeout = 2 * time.Minute

type sizesMsg struct {
	cat   *db.Catalog
	sizes map[string]int64
}

// loadSizes reads SQLite's table sizes in the background, for cat.
func (m Model) loadSizes() tea.Cmd {
	d, cat := m.db, m.cat
	if d == nil || cat == nil || d.Dialect != sqltext.SQLite {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		sizes, err := d.TableSizes(ctx)
		if err != nil {
			return nil // sizes stay unknown, as without dbstat
		}
		return sizesMsg{cat, sizes}
	}
}

// waitRows waits for rows to arrive or the result to end. Call it only
// while rows are being fetched: one that waits for more to be asked for
// would wait until the result is closed.
func waitRows(id int, r *db.Result) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-r.Changed():
		case <-r.Ended():
		}
		return rowsMsg{id, r}
	}
}

// want asks for rows up to n (-1 for all) and waits for them.
func want(q *queryTab, n int) tea.Cmd {
	if q.res == nil || q.res.Done() {
		return nil
	}
	q.res.Want(n)
	return waitRows(q.id, q.res)
}

// runCurrent runs the statement under the cursor, asking first when it
// destroys data.
func (m Model) runCurrent() (Model, tea.Cmd) {
	q := m.q()
	text := q.ed.Text()
	st, ok := sqltext.At(text, q.ed.Offset(), m.db.Dialect)
	if !ok {
		m.note, m.noteErr = "nothing to run here", false
		return m, nil
	}
	return m.withParams(q, st, func(m Model, st sqltext.Stmt) (Model, tea.Cmd) { return m.runStmt(m.q(), st) })
}

// runStmt runs st, its placeholders filled in: shown first when it writes
// and previews are on, asked about when it is dangerous.
func (m Model) runStmt(q *queryTab, st sqltext.Stmt) (Model, tea.Cmd) {
	info := sqltext.Classify(st.Text, m.db.Dialect)
	if m.db.ReadOnly && info.Writes {
		m.note, m.noteErr = fmt.Sprintf("read-only connection: %s changes the database", info.Verb), true
		return m, nil
	}
	if db.Previewable(info) && m.set.PreviewWrites && q.sess != nil && q.tx != db.TxFailed {
		return m.preview(q, st, info)
	}
	return m.confirmAndStart(q, st, info)
}

// start runs text in q's session: st is where it came from in the editor,
// text what actually runs (st's statement, sorted or filtered).
func (m Model) start(q *queryTab, st sqltext.Stmt, text string) (Model, tea.Cmd) {
	if q.unapplied() {
		return m.discardEdits(func(m Model) (Model, tea.Cmd) { return m.start(q, st, text) })
	}
	q.edits = nil
	if text == st.Text {
		q.base, q.sortCol, q.filter = st.Text, -1, ""
	}
	if q.res != nil {
		q.res.Close()
		q.res = nil
	}
	q.ran, q.err, q.errAt, q.detail, q.script = st, nil, -1, false, nil
	if q.profile != nil {
		q.profile.cancel()
		q.profile = nil
	}
	q.row, q.col, q.colOff, q.widths, q.measured, q.toEnd = widget.Cursor{}, 0, 0, nil, 0, false
	q.running, q.started = true, time.Now()
	if q.sess == nil {
		q.pending = text
		if q.sessErr != nil {
			q.sessErr = nil
			return m, tea.Batch(m.openSession(q), m.tick())
		}
		return m, m.tick()
	}
	return m, tea.Batch(m.runIn(q, text), m.tick())
}

// runIn runs text in q's session; with manual commit, a write begins a
// transaction first when none is open.
func (m Model) runIn(q *queryTab, text string) tea.Cmd {
	info := sqltext.Classify(text, m.db.Dialect)
	begin := m.set.ManualCommit && q.tx == db.TxNone && info.Writes &&
		(db.Previewable(info) || m.db.Dialect != sqltext.MySQL) // MySQL commits DDL whatever
	s, id := q.sess, q.id
	if !begin {
		return run(id, s, text)
	}
	return func() tea.Msg {
		if err := s.Begin(context.Background()); err != nil {
			return runMsg{id: id, err: err, tx: s.TxState(), txKnown: true}
		}
		return run(id, s, text)()
	}
}

// lost opens a new session for q after its connection was lost (the
// server restarted, a proxy dropped it, an administrator ended it): the
// statement is not run again, since it may have written, and whatever
// transaction the session held is gone, which the note says.
func (m Model) lost(q *queryTab) (Model, tea.Cmd) {
	if q.sess != nil {
		q.sess.Close()
		q.sess = nil
	}
	m.note, m.noteErr = "the connection was lost: reconnecting; run the statement again (an open transaction was rolled back)", true
	return m, m.openSession(q)
}

func run(id int, s *db.Session, text string) tea.Cmd {
	return func() tea.Msg {
		r, err := s.Run(context.Background(), text)
		msg := runMsg{id: id, res: r, err: err}
		// While rows stream the connection is busy; a query does not
		// change the transaction anyway.
		if err != nil || len(r.Columns) == 0 {
			msg.tx, msg.txKnown = s.TxState(), true
		}
		return msg
	}
}

func (m Model) updateQuery(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case previewMsg:
		return m.updatePreview(msg)
	case profileMsg:
		return m.updateProfile(msg)
	case valuesMsg:
		return m.updateValues(msg)
	case txMsg:
		return m.updateTx(msg)
	case sessionMsg:
		q := m.find(msg.id)
		if q == nil {
			if msg.sess != nil {
				msg.sess.Close()
			}
			return m, nil
		}
		q.sess, q.sessErr = msg.sess, msg.err
		if msg.err != nil {
			if q.pending != "" {
				q.running, q.err, q.pending = false, msg.err, ""
			}
			return m, nil
		}
		if q.pending != "" {
			text := q.pending
			q.pending = ""
			return m, m.runIn(q, text)
		}
	case runMsg:
		q := m.find(msg.id)
		if q == nil {
			if msg.res != nil {
				msg.res.Close()
			}
			return m, nil
		}
		q.running = false
		if msg.txKnown {
			q.tx = msg.tx
		}
		entry := history.Entry{SQL: q.ran.Text, Ms: float64(time.Since(q.started)) / float64(time.Millisecond), Rows: -1}
		if msg.err != nil {
			q.err = msg.err
			entry.Err = msg.err.Error()
			rec := m.record(entry)
			if db.IsConnLost(msg.err) {
				mm, cmd := m.lost(q)
				return mm, tea.Batch(cmd, rec)
			}
			if pos := db.ErrorPosition(msg.err); pos > 0 && q.base == q.ran.Text {
				// The position counts characters of the statement.
				q.errAt = q.ran.Start + len(string([]rune(q.ran.Text)[:min(pos-1, len([]rune(q.ran.Text)))]))
			}
			return m, rec
		}
		q.res = msg.res
		if n, ok := q.res.Affected(); ok {
			entry.Rows = n
		}
		cmds := []tea.Cmd{m.record(entry)}
		if len(q.res.Columns) > 0 {
			q.focus = focusGrid
			cmds = append(cmds, waitRows(q.id, q.res))
		}
		switch q.res.Info.Verb {
		case "CREATE", "ALTER", "DROP", "RENAME", "COMMENT":
			cmds = append(cmds, m.reloadCatalog())
		}
		return m, tea.Batch(cmds...)
	case rowsMsg:
		q := m.find(msg.id)
		if q == nil || q.res != msg.res {
			return m, nil
		}
		if q.toEnd {
			q.row.Pos = q.res.Len() - 1
			q.row.Scroll(q.res.Len(), m.gridRows())
		}
		m.measure(q)
		if q.res.Done() && db.IsConnLost(q.res.Err()) {
			return m.lost(q)
		}
		if q.res.Done() {
			if q.toEnd && strings.HasPrefix(m.note, "fetching") {
				m.note = ""
			}
			q.toEnd = false
			if err := q.res.Err(); err != nil {
				q.err = err
			}
			return m, nil
		}
		if !q.res.Fetching() {
			return m, nil // enough for now: scrolling asks for more
		}
		return m, waitRows(q.id, q.res)
	case cancelMsg:
		m.note, m.noteErr = "cancelled", false
		if msg.err != nil {
			m.note, m.noteErr = "cancel failed: "+msg.err.Error(), true
		}
	}
	return m, nil
}

// queryLayout splits the body between the editor and the grid.
func queryLayout(bh int) (edH, gridH int) {
	edH = max(6, bh/3)
	edH = min(edH, bh-1-7)
	return edH, bh - edH - 1
}

// gridRows is how many rows of the result are in view.
func (m Model) gridRows() int {
	_, bh := chrome.BodySize(m.w, m.h)
	_, gh := queryLayout(bh)
	return max(1, widget.CardBody(gh)-1)
}

func (m Model) gridInner() int {
	bw, _ := chrome.BodySize(m.w, m.h)
	return widget.CardInner(bw)
}

func (m Model) queryKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	q := m.q()
	k := msg.String()
	if q.preview != nil {
		return m.previewKey(msg)
	}
	// [ and ] switch tabs wherever they would not be typed: out of the
	// editor, and in vi's normal mode, which also has vim's gt and gT.
	free, afterG := q.focus != focusEditor || q.ed.Idle(), q.focus == focusEditor && q.ed.AfterG()
	switch {
	case k == "ctrl+n" && q.comp == nil: // the completion list moves down with it
		k = "ctrl+pgdown"
	case k == "]" && free, k == "t" && afterG:
		return m.stepTab(1), nil
	case k == "[" && free, k == "T" && afterG:
		return m.stepTab(-1), nil
	}
	switch k {
	case "ctrl+t":
		nq := m.newQuery("")
		return m, m.openSession(nq)
	case "ctrl+v":
		return m.toggleVi()
	case "ctrl+w":
		if len(m.queries) == 1 {
			m.note = "the last tab stays open"
			return m, nil
		}
		if q.tx != db.TxNone && !q.closing {
			m.question = &question{msg: "This tab has a transaction open. Close it and roll the transaction back?", yes: func(m Model) (Model, tea.Cmd) {
				m.q().closing = true
				mm, cmd := m.queryKey(msg)
				return mm.(Model), cmd
			}}
			return m, nil
		}
		if q.unapplied() {
			return m.discardEdits(func(m Model) (Model, tea.Cmd) {
				mm, cmd := m.queryKey(msg)
				return mm.(Model), cmd
			})
		}
		q.close()
		m.queries = append(m.queries[:m.qi], m.queries[m.qi+1:]...)
		m.qi = min(m.qi, len(m.queries)-1)
		return m, nil
	case "ctrl+pgdown", "alt+]":
		m.qi = (m.qi + 1) % len(m.queries)
		return m, nil
	case "ctrl+pgup", "alt+[":
		m.qi = (m.qi + len(m.queries) - 1) % len(m.queries)
		return m, nil
	case "ctrl+x", "alt+e", "f7":
		return m.explainCurrent()
	case "ctrl+f", "f9", "alt+c":
		return m.checkCurrent()
	case "ctrl+q", "f8":
		return m.formatCurrent()
	case "ctrl+l", "alt+h":
		return m.openHistory()
	case "ctrl+s", "alt+s":
		return m.saveQuery()
	case "ctrl+g", "alt+r", "f6":
		if q.running {
			m.note = "a statement is running: ctrl+c cancels it"
			return m, nil
		}
		return m.runScript()
	case "ctrl+c":
		if q.running || (q.res != nil && !q.res.Done()) {
			return m.cancel(q)
		}
		if q.focus == focusEditor {
			q.focus = focusGrid
			m.note = "press q to quit"
			return m, nil
		}
		return m, tea.Quit
	}
	if m.state != connected {
		return m, nil
	}
	if q.focus == focusEditor {
		return m.editorKey(msg)
	}
	return m.gridKey(msg)
}

// stepTab goes to the next or the previous tab with a key that is text
// when typed. The tab opened takes the focus of the one left, and vi's
// normal mode, so that the same key again goes one further instead of
// being typed there.
func (m Model) stepTab(by int) Model {
	from := m.q()
	if from.focus == focusEditor {
		from.ed.ToNormal() // a g waiting for its second key
	}
	m.qi = (m.qi + by + len(m.queries)) % len(m.queries)
	q := m.q()
	q.comp = nil
	if q.focus = from.focus; q.focus == focusEditor {
		q.ed.ToNormal()
	}
	return m
}

// cancel stops q's statement: a result waiting to be asked for more rows
// stops where it is, keeping them; a running one is cancelled on the
// server.
func (m Model) cancel(q *queryTab) (Model, tea.Cmd) {
	s, r := q.sess, q.res
	if s == nil {
		return m, nil
	}
	if q.script != nil && q.running {
		q.script.stop.Store(true)
	}
	m.note, m.noteErr = "cancelling…", false
	return m, func() tea.Msg {
		if r != nil && !r.Done() {
			r.Stop()
			return cancelMsg{}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return cancelMsg{s.Cancel(ctx)}
	}
}

func (m Model) editorKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	q := m.q()
	if q.comp != nil && msg.String() == "esc" && q.ed.Vi() {
		q.comp = nil // vi's esc closes the list and leaves insert mode
	}
	if q.comp != nil {
		if mm, cmd, ok := m.completionKey(msg); ok {
			return mm, cmd
		}
	}
	switch msg.String() {
	case "ctrl+r", "f5":
		return m.runCurrent()
	case "esc":
		if !q.ed.WantsEsc() {
			q.focus = focusGrid
			return m, nil
		}
		q.comp = nil
	case "ctrl+@", "ctrl+ ", "ctrl+space":
		if !q.ed.Typing() {
			return m, nil
		}
		return m, m.openCompletion(q, true)
	}
	_, bh := chrome.BodySize(m.w, m.h)
	eh, _ := queryLayout(bh)
	before := q.ed.Version()
	q.ed.Key(msg, max(1, widget.CardBody(eh)-1))
	q.errAt = -1
	var cmd tea.Cmd
	switch {
	case !q.ed.Typing():
		q.comp = nil
	case q.ed.Version() != before && (msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace):
		cmd = m.openCompletion(q, false)
	case q.ed.Version() != before:
		q.comp = nil
	}
	return m, cmd
}

// toggleVi turns vi keys on or off in every tab, and keeps the choice.
func (m Model) toggleVi() (tea.Model, tea.Cmd) {
	m.set.Vi = !m.set.Vi
	for _, q := range m.queries {
		q.ed.SetVi(m.set.Vi)
		q.comp = nil
	}
	m.note, m.noteErr = "vi keys off", false
	if m.set.Vi {
		m.note = "vi keys on: esc to normal mode, i to type; ctrl+v turns them off"
		m.q().focus = focusEditor
	}
	if m.opts.SettingsPath != "" {
		if err := settings.Save(m.opts.SettingsPath, m.set); err != nil {
			m.note, m.noteErr = "vi keys changed, but not saved: "+err.Error(), true
		}
	}
	return m, nil
}

func (m Model) gridKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	q := m.q()
	k := msg.String()
	if q.profile != nil {
		switch k {
		case "ctrl+c":
			q.profile.cancel()
		case "esc", "p", "q":
			q.profile.cancel()
			q.profile = nil
		}
		return m, nil
	}
	switch k {
	case "p":
		return m.profileColumn(q)
	case "esc", "i", "e", "a":
		if q.detail && k == "esc" {
			q.detail = false
			return m, nil
		}
		q.focus = focusEditor
		return m, nil
	case "ctrl+r", "f5", "r":
		if q.base == "" {
			return m.runCurrent()
		}
		return m.rerun(q)
	case "C":
		return m.endTx(q, true)
	case "R":
		return m.endTx(q, false)
	case "T":
		return m.toggleManualCommit()
	}
	if q.res == nil || len(q.res.Columns) == 0 {
		return m, nil
	}
	n, rows := q.res.Len(), m.gridRows()
	cols := len(q.res.Columns)
	switch k {
	case "down", "j":
		q.row.Move(1, n, rows)
	case "up", "k":
		q.row.Move(-1, n, rows)
	case "pgdown", " ", "ctrl+d", ".":
		q.row.Move(rows, n, rows)
	case "pgup", "ctrl+u", ",":
		q.row.Move(-rows, n, rows)
	case "home", "g", "<":
		q.row.Move(-n, n, rows)
	case "end", "G", ">":
		q.row.Move(n, n, rows)
		if !q.res.Done() {
			q.toEnd = true
			m.note = "fetching every row…"
			return m, want(q, -1)
		}
	case "right", "l":
		q.col = min(cols-1, q.col+1)
	case "left", "h":
		q.col = max(0, q.col-1)
	case "0", "^":
		q.col = 0
	case "$":
		q.col = cols - 1
	case "enter":
		q.detail = !q.detail
	case "f":
		if q.frozen == q.col+1 {
			q.frozen = 0
		} else {
			q.frozen = q.col + 1
		}
	case "s":
		return m.sortBy(q, q.col)
	case "x":
		return m.exportGrid()
	case "c":
		return m.changeCell()
	case "N":
		return m.setNull()
	case "D":
		return m.toggleDelete()
	case "u":
		return m.undoEdit()
	case "w":
		return m.review()
	case "U":
		if q.unapplied() {
			return m.discardEdits(nil)
		}
		return m, nil
	case "/":
		return m.askFilter(q)
	case "y":
		if row, err := q.res.Row(q.row.Pos); err == nil && q.col < len(row) {
			termenv.DefaultOutput().Copy(row[q.col].Text)
			m.note = "copied"
		}
	}
	m.measure(q)
	m.showCol(q)
	if !q.res.Done() && !q.res.Fetching() && q.row.Pos+2*rows >= n {
		return m, want(q, n+db.FirstBatch)
	}
	return m, nil
}

// rerun runs the tab's statement again, sorted and filtered as asked.
func (m Model) rerun(q *queryTab) (Model, tea.Cmd) {
	text := q.query()
	col, frozen := q.col, q.frozen
	m, cmd := m.start(q, q.ran, text)
	q.col, q.frozen = col, frozen
	return m, cmd
}

// query is the tab's statement, sorted and filtered as asked.
func (q *queryTab) query() string {
	text := q.base
	if q.filter != "" || q.sortCol >= 0 {
		text = "select * from (" + strings.TrimRight(q.base, "; \n") + ") q"
		if q.filter != "" {
			text += " where " + q.filter
		}
		if q.sortCol >= 0 {
			text += fmt.Sprintf(" order by %d", q.sortCol+1)
			if q.sortDesc {
				text += " desc"
			}
		}
	}
	return text
}

// sortBy sorts the result by column c on the server: ascending, then
// descending, then as the statement had it.
func (m Model) sortBy(q *queryTab, c int) (Model, tea.Cmd) {
	if !wrappable(q.res) {
		m.note, m.noteErr = "only the rows of a SELECT can be sorted", true
		return m, nil
	}
	switch {
	case q.sortCol != c:
		q.sortCol, q.sortDesc = c, false
	case !q.sortDesc:
		q.sortDesc = true
	default:
		q.sortCol = -1
	}
	return m.rerun(q)
}

func wrappable(r *db.Result) bool {
	if r == nil {
		return false
	}
	switch r.Info.Verb {
	case "SELECT", "WITH", "VALUES", "TABLE":
		return !r.Info.Writes
	}
	return false
}

func (m Model) askFilter(q *queryTab) (Model, tea.Cmd) {
	if !wrappable(q.res) {
		m.note, m.noteErr = "only the rows of a SELECT can be filtered", true
		return m, nil
	}
	in := newInput()
	in.Prompt = ""
	in.Placeholder = "status = 'paid' and total_cents > 10000"
	in.SetValue(q.filter)
	in.CursorEnd()
	in.Focus()
	m.prompt = &prompt{label: "where", in: in, done: func(m Model, s string) (Model, tea.Cmd) {
		q := m.q()
		q.filter = strings.TrimSpace(s)
		return m.rerun(q)
	}}
	return m, textinput.Blink
}

// measure widens columns to fit the rows measured so far and those in
// view. Widths only grow, so columns do not jump while scrolling.
func (m Model) measure(q *queryTab) {
	if q.res == nil {
		return
	}
	cols := q.res.Columns
	if len(q.widths) != len(cols) {
		q.widths = make([]int, len(cols))
		q.numeric = make([]bool, len(cols))
		for i, c := range cols {
			q.widths[i] = min(maxColW, max(4, displayWidth(c.Name)+2))
			// SQLite gives no type for an expression: judge by the values.
			q.numeric[i] = c.Numeric || c.Type == ""
		}
		q.measured = 0
	}
	n := q.res.Len()
	fit := func(i int) {
		row, err := q.res.Row(i)
		if err != nil {
			return
		}
		for j, c := range row {
			if j < len(q.widths) {
				q.widths[j] = max(q.widths[j], min(maxColW, displayWidth(c.Text)))
				if q.numeric[j] && !c.Null && cols[j].Type == "" {
					if _, err := strconv.ParseFloat(c.Text, 64); err != nil {
						q.numeric[j] = false
					}
				}
			}
		}
	}
	for ; q.measured < min(n, 200); q.measured++ {
		fit(q.measured)
	}
	for i := q.row.Offset; i < min(n, q.row.Offset+m.gridRows()); i++ {
		fit(i)
	}
}

// maxColW is the widest a column is drawn; enter shows a value in full.
const maxColW = 40

// showCol scrolls the columns sideways so the selected one is in view.
func (m Model) showCol(q *queryTab) {
	if q.col < q.frozen {
		return
	}
	if q.col < q.colOff || q.colOff < q.frozen {
		q.colOff = max(q.frozen, min(q.col, q.colOff))
		if q.col < q.colOff {
			q.colOff = q.col
		}
	}
	inner := m.gridInner()
	for q.colOff < q.col {
		vis := q.visibleCols(inner)
		if last := vis[len(vis)-1]; last.c > q.col || (last.c == q.col && last.w == q.widths[q.col]) {
			break
		}
		q.colOff++
	}
}

type visCol struct{ c, w int }

// visibleCols lays out the columns that fit in inner cells: the frozen
// ones, then from colOff on; the last may be cut short.
func (q *queryTab) visibleCols(inner int) []visCol {
	var out []visCol
	used := 0
	add := func(c int) bool {
		need := q.widths[c]
		if len(out) > 0 {
			need += widget.TableGap
		}
		if used+need > inner {
			if room := inner - used - widget.TableGap; len(out) > 0 && room >= 4 {
				out = append(out, visCol{c, room})
			} else if len(out) == 0 {
				out = append(out, visCol{c, inner})
			}
			return false
		}
		out = append(out, visCol{c, q.widths[c]})
		used += need
		return true
	}
	for c := 0; c < q.frozen && c < len(q.widths); c++ {
		if !add(c) {
			return out
		}
	}
	for c := max(q.colOff, q.frozen); c < len(q.widths); c++ {
		if !add(c) {
			break
		}
	}
	return out
}

// formatCurrent lays out the statement under the cursor; ctrl+z takes it
// back.
func (m Model) formatCurrent() (Model, tea.Cmd) {
	q := m.q()
	text := q.ed.Text()
	st, ok := sqltext.At(text, q.ed.Offset(), m.db.Dialect)
	if !ok {
		m.note, m.noteErr = "nothing to format here", false
		return m, nil
	}
	out := sqltext.Format(st.Text, m.db.Dialect)
	if out == st.Text {
		m.note, m.noteErr = "already formatted", false
		return m, nil
	}
	q.ed.ReplaceRange(st.Start, st.End, out)
	m.note, m.noteErr = "formatted: ctrl+z undoes it", false
	return m, nil
}
