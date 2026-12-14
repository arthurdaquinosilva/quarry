package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/tuikit/chrome"
	"github.com/arthurdaquinosilva/tuikit/format"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// activityState is the Activity view: the server's sessions, refreshed
// every two seconds while the view shows, and the biggest tables.
type activityState struct {
	list    []db.Backend
	depth   []int // each session's place under the session it waits for
	note    string
	err     error
	sizes   []db.RelSize
	sizeErr error

	sizesView bool // the sizes instead of the sessions
	all       bool // the server's own processes too
	paused    bool
	loading   bool
	at        time.Time // when the list was read
	gen       int       // refreshes started; a stale tick is ignored
	cur, scur widget.Cursor
	selID     int64 // the selected session, kept across refreshes
}

type activityMsg struct {
	gen     int
	list    []db.Backend
	note    string
	err     error
	sizes   []db.RelSize
	sizeErr error
	withSz  bool
}

type activityTickMsg struct{ gen int }

type signalMsg struct {
	id   int64
	kill bool
	err  error
}

// refreshEvery is how often the sessions are read while the view shows.
const refreshEvery = 2 * time.Second

// noSessions reports whether the database has no sessions to list.
func (m Model) noSessions() bool { return m.db != nil && m.db.Dialect == sqltext.SQLite }

// activityDue reports whether the view should read the server again.
func (m Model) activityDue() bool {
	a := m.activity
	if m.noSessions() && a.sizes != nil {
		// SQLite has no sessions to watch, and its sizes come from reading
		// every page of the file: read once, again on r or a new catalog.
		return false
	}
	return m.tab == tabActivity && !m.top.on && !m.help && m.state == connected && !m.showsPicker() && !a.loading && !a.paused &&
		(a.at.IsZero() || time.Since(a.at) >= refreshEvery)
}

// loadActivity reads the sessions, and the sizes when they show or were
// never read.
func (m Model) loadActivity() (Model, tea.Cmd) {
	m.activity.loading = true
	m.activity.gen++
	d, gen, all := m.db, m.activity.gen, m.activity.all
	withSizes := m.activity.sizesView || m.activity.sizes == nil || m.noSessions()
	sessions := !m.noSessions()
	timeout := 10 * time.Second
	if !sessions {
		timeout = 2 * time.Minute // dbstat reads the whole file
	}
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		msg := activityMsg{gen: gen, withSz: withSizes}
		if sessions {
			msg.list, msg.note, msg.err = d.Sessions(ctx, all)
		}
		if withSizes {
			msg.sizes, msg.sizeErr = d.Sizes(ctx)
		}
		return msg
	}
}

func (m Model) updateActivity(msg tea.Msg) (Model, tea.Cmd) {
	a := &m.activity
	switch msg := msg.(type) {
	case activityMsg:
		if msg.gen != a.gen {
			return m, nil
		}
		a.loading, a.at = false, time.Now()
		a.err, a.note = msg.err, msg.note
		if msg.err == nil {
			a.list, a.depth = arrange(msg.list)
			a.cur.Pos = 0
			for i, b := range a.list {
				if b.ID == a.selID {
					a.cur.Pos = i
				}
			}
			a.cur.Move(0, len(a.list), m.activityRows())
		}
		if msg.withSz {
			a.sizes, a.sizeErr = msg.sizes, msg.sizeErr
			a.scur.Move(0, len(a.sizes), m.activityRows())
		}
		if m.opts.Tick < 0 {
			return m, nil
		}
		gen := a.gen
		return m, tea.Tick(refreshEvery, func(time.Time) tea.Msg { return activityTickMsg{gen} })
	case activityTickMsg:
		if msg.gen == a.gen && m.activityDue() {
			return m.loadActivity()
		}
	case signalMsg:
		what := "cancelled the statement of session"
		if msg.kill {
			what = "ended session"
		}
		if msg.err != nil {
			m.note, m.noteErr = msg.err.Error(), true
		} else {
			m.note, m.noteErr = fmt.Sprintf("%s %d", what, msg.id), false
		}
		a.at = time.Time{}
		if m.activityDue() {
			return m.loadActivity()
		}
	}
	return m, nil
}

// arrange orders sessions so each one waiting for a lock comes right
// under the session it waits for; then those blocking others, the
// running ones (longest first), open transactions, and the idle.
func arrange(list []db.Backend) ([]db.Backend, []int) {
	var keep []db.Backend
	for _, b := range list {
		if !b.Self {
			keep = append(keep, b)
		}
	}
	byID := map[int64]int{}
	for i, b := range keep {
		byID[b.ID] = i
	}
	children := map[int64][]int{}
	blocks := map[int64]int{}
	root := make([]bool, len(keep))
	for i, b := range keep {
		root[i] = true
		for _, h := range b.Blocked {
			if _, ok := byID[h]; ok && h != b.ID {
				children[h] = append(children[h], i)
				root[i] = false
				blocks[h]++
				break
			}
		}
	}
	rank := func(b db.Backend) (int, time.Duration) {
		switch {
		case blocks[b.ID] > 0:
			return 0, b.Query
		case b.Active():
			return 1, b.Query
		case strings.HasPrefix(b.State, "idle in transaction"):
			return 2, b.Xact
		}
		return 3, -b.Since
	}
	less := func(x, y int) bool {
		rx, dx := rank(keep[x])
		ry, dy := rank(keep[y])
		if rx != ry {
			return rx < ry
		}
		if dx != dy {
			return dx > dy
		}
		return keep[x].ID < keep[y].ID
	}
	var roots []int
	for i := range keep {
		if root[i] {
			roots = append(roots, i)
		}
	}
	sort.SliceStable(roots, func(i, j int) bool { return less(roots[i], roots[j]) })
	var out []db.Backend
	var depth []int
	seen := map[int]bool{}
	var walk func(i, d int)
	walk = func(i, d int) {
		if seen[i] {
			return
		}
		seen[i] = true
		out = append(out, keep[i])
		depth = append(depth, d)
		kids := children[keep[i].ID]
		sort.SliceStable(kids, func(a, b int) bool { return less(kids[a], kids[b]) })
		for _, k := range kids {
			walk(k, d+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	for i := range keep { // a cycle of waits: a deadlock the server is about to break
		walk(i, 0)
	}
	return out, depth
}

func (m Model) activityRows() int {
	_, bh := chrome.BodySize(m.w, m.h)
	top, _ := activitySplit(bh)
	return widget.TableRows(top, 0)
}

// activitySplit shares the height between the list and the detail card.
func activitySplit(h int) (int, int) {
	detail := max(8, h*2/5)
	if h-detail-layout.GapY < 8 {
		return h, 0
	}
	return h - detail - layout.GapY, detail
}

// tabNames maps each query tab's session to the tab's name.
func (m Model) tabNames() map[int64]string {
	out := map[int64]string{}
	for _, q := range m.queries {
		if q.sess != nil && q.sess.ID() != 0 {
			out[q.sess.ID()] = q.name
		}
	}
	return out
}

func (m Model) activityKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	if m.top.on {
		return m.topKey(msg)
	}
	if msg.String() == "t" {
		m.top.on = true
		return m.loadTop()
	}
	a := &m.activity
	rows := m.activityRows()
	if a.sizesView || m.noSessions() {
		n := len(a.sizes)
		switch msg.String() {
		case "down", "j":
			a.scur.Move(1, n, rows)
		case "up", "k":
			a.scur.Move(-1, n, rows)
		case "home", "g":
			a.scur.Move(-n, n, rows)
		case "end", "G":
			a.scur.Move(n, n, rows)
		case "z", "s":
			if !m.noSessions() {
				a.sizesView = false
				a.at = time.Time{}
			}
		case "r":
			a.at, a.sizes = time.Time{}, nil
		}
		return m.activityAfterKey()
	}
	n := len(a.list)
	switch msg.String() {
	case "down", "j":
		a.cur.Move(1, n, rows)
	case "up", "k":
		a.cur.Move(-1, n, rows)
	case "home", "g":
		a.cur.Move(-n, n, rows)
	case "end", "G":
		a.cur.Move(n, n, rows)
	case "pgdown":
		a.cur.Move(rows, n, rows)
	case "pgup":
		a.cur.Move(-rows, n, rows)
	case "z":
		a.sizesView = true
		a.at = time.Time{}
	case "a":
		a.all = !a.all
		a.at = time.Time{}
	case "p", " ":
		a.paused = !a.paused
		if a.paused {
			m.note, m.noteErr = "paused: p resumes", false
		}
	case "r":
		a.at = time.Time{}
	case "c", "K":
		if a.cur.Pos < n {
			return m.askSignal(a.list[a.cur.Pos], msg.String() == "K"), nil
		}
	}
	if a.cur.Pos < n {
		a.selID = a.list[a.cur.Pos].ID
	}
	return m.activityAfterKey()
}

func (m Model) activityAfterKey() (Model, tea.Cmd) {
	if m.activityDue() {
		return m.loadActivity()
	}
	return m, nil
}

// askSignal asks before cancelling a session's statement or ending it.
func (m Model) askSignal(b db.Backend, kill bool) Model {
	who := fmt.Sprintf("session %d", b.ID)
	if name, ok := m.tabNames()[b.ID]; ok {
		who += " (quarry's " + name + ")"
	} else if b.User != "" {
		who += " (" + safe.Line(b.User)
		if b.App != "" {
			who += ", " + safe.Line(b.App)
		}
		who += ")"
	}
	msg := fmt.Sprintf("Cancel the statement %s is running?", who)
	if !b.Active() {
		msg = fmt.Sprintf("%s is not running a statement. Cancel anyway?", who)
	}
	if kill {
		msg = fmt.Sprintf("End %s? Its connection closes and its open transaction rolls back.", who)
	}
	if m.prof.Env == profile.Production {
		msg = "PRODUCTION: " + msg
	}
	d, id := m.db, b.ID
	m.question = &question{msg: msg, yes: func(m Model) (Model, tea.Cmd) {
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return signalMsg{id, kill, d.Signal(ctx, id, kill)}
		}
	}}
	return m
}

func (m Model) activityView(w, h int) (string, []string) {
	if m.top.on {
		return m.topView(w, h)
	}
	if m.activity.sizesView || m.noSessions() {
		return m.sizesView(w, h)
	}
	a := m.activity
	hints := []string{chrome.Hint("↑↓", "select"), chrome.Hint("c", "cancel"), chrome.Hint("K", "end"),
		chrome.Hint("z", "sizes"), chrome.Hint("t", "top queries"), chrome.Hint("a", "all"), chrome.Hint("p", "pause"), chrome.Hint("?", "all keys")}
	top, bottom := activitySplit(h)
	names := m.tabNames()
	active, waiting, idleTx := 0, 0, 0
	for _, b := range a.list {
		switch {
		case len(b.Blocked) > 0:
			waiting++
		case b.Active():
			active++
		case strings.HasPrefix(b.State, "idle in transaction"):
			idleTx++
		}
	}
	info := plural(len(a.list), "session") + fmt.Sprintf(" · %d running", active)
	if waiting > 0 {
		info += style.FG(colBad()).Render(fmt.Sprintf(" · %d waiting", waiting))
	}
	if idleTx > 0 {
		info += fmt.Sprintf(" · %d in transaction", idleTx)
	}
	switch {
	case a.paused:
		info += style.FG(colWait()).Render(" · paused")
	case a.loading && a.at.IsZero():
		info = "reading…"
	}
	t := widget.Table{
		Columns: []widget.Column{
			{ID: 0, Title: "Session", Width: 9},
			{ID: 1, Title: "User", Width: 10, Prio: 3},
			{ID: 2, Title: "State", Width: 16},
			{ID: 3, Title: "For", Width: 8, Right: true, Prio: 1},
			{ID: 4, Title: "Waiting on", Width: 14, Prio: 2},
			{ID: 5, Title: "Statement", Width: 16, Flex: true},
		},
		Rows:   len(a.list),
		Cursor: a.cur,
		Empty:  "no sessions",
		Cell: func(i int, c widget.Column, sel bool) string {
			b := a.list[i]
			paint := func(st lipgloss.Style, v string) string {
				if sel {
					return v
				}
				return st.Render(v)
			}
			switch c.ID {
			case 0:
				lead := ""
				if a.depth[i] > 0 {
					lead = strings.Repeat("  ", a.depth[i]-1) + "└ "
				}
				return paint(style.S.Faint, lead) + paint(style.S.Text, fmt.Sprint(b.ID))
			case 1:
				return paint(style.S.Subtle, safe.Line(b.User))
			case 2:
				dot, col := "○ ", style.S.Muted
				switch {
				case len(b.Blocked) > 0:
					dot, col = "● ", style.FG(colBad())
				case b.Active():
					dot, col = "● ", style.FG(colOK())
				case strings.HasPrefix(b.State, "idle in transaction"):
					dot, col = "◐ ", style.FG(colWait())
				}
				state := b.State
				switch {
				case len(b.Blocked) > 0:
					state = "waiting"
				case state == "idle in transaction":
					state = "in transaction"
				case state == "idle in transaction (aborted)":
					state = "failed transaction"
				}
				if state == "" && b.Kind != "" {
					state = b.Kind
				}
				return paint(col, dot) + paint(style.S.Text, safe.Line(state))
			case 3:
				d := b.Since
				if b.Active() && b.Query >= 0 {
					d = b.Query
				}
				if d < 0 {
					return ""
				}
				st := style.S.Muted
				if b.Active() && d > 10*time.Second || strings.HasPrefix(b.State, "idle in transaction") && d > time.Minute {
					st = style.FG(colWait())
				}
				return paint(st, age(d))
			case 4:
				if len(b.Blocked) > 0 {
					return paint(style.FG(colBad()), fmt.Sprintf("session %d", b.Blocked[0]))
				}
				if b.WaitType == "" || b.WaitType == "Client" && b.Wait == "ClientRead" || b.WaitType == "Activity" {
					return ""
				}
				return paint(style.S.Muted, safe.Line(b.Wait))
			case 5:
				lead := ""
				if name, ok := names[b.ID]; ok {
					lead = paint(style.FG(style.C.Accent), name+" ")
				}
				return lead + paint(style.S.Subtle, oneLine(safe.Line(b.Text)))
			}
			return ""
		},
	}
	var above string
	if a.err != nil {
		body := strings.Split(style.FG(colBad()).Width(widget.CardInner(w)).Render(a.err.Error()), "\n")
		above = widget.Card("Sessions", "", body, w, top, true)
	} else {
		above = t.Render("Sessions", info, w, top, true)
	}
	if bottom == 0 {
		return above, hints
	}
	var sel *db.Backend
	if a.cur.Pos < len(a.list) {
		sel = &a.list[a.cur.Pos]
	}
	return layout.Stack(above, m.sessionCard(sel, w, bottom)), hints
}

// age is a duration as the Activity view shows it: 4.2 s, 12 min, 3 h.
func age(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1f h", d.Hours())
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// sessionCard says what the selected session is doing, and what that
// means for everyone else.
func (m Model) sessionCard(b *db.Backend, w, h int) string {
	if b == nil {
		return widget.Card("Session", "", nil, w, h, false)
	}
	inner := widget.CardInner(w)
	wrap := func(st lipgloss.Style, t string) []string { return strings.Split(st.Width(inner).Render(t), "\n") }
	who := []string{}
	for _, s := range []string{b.User, b.Database, b.App, b.Client, b.Kind} {
		if s != "" && s != "client backend" {
			who = append(who, safe.Line(s))
		}
	}
	title := fmt.Sprintf("Session %d", b.ID)
	var body []string
	body = append(body, wrap(style.S.Subtle, strings.Join(who, " · "))...)
	if name, ok := m.tabNames()[b.ID]; ok {
		body = append(body, style.FG(style.C.Accent).Render("quarry's "+name+", in this window"))
	}
	body = append(body, "")
	say := func(level int, t string) {
		mark, st := "· ", style.S.Text
		switch level {
		case 1:
			mark, st = "▲ ", style.FG(colWait())
		case 2:
			mark, st = "● ", style.FG(colBad())
		}
		for i, l := range strings.Split(style.S.Text.Width(inner-2).Render(t), "\n") {
			lead := "  "
			if i == 0 {
				lead = st.Render(mark)
			}
			body = append(body, lead+l)
		}
	}
	if len(b.Blocked) > 0 {
		var holders []string
		for _, id := range b.Blocked {
			h := fmt.Sprintf("session %d", id)
			for _, o := range m.activity.list {
				if o.ID == id && o.Text != "" {
					h += " (" + clip(oneLine(safe.Line(o.Text)), 40) + ")"
				}
			}
			holders = append(holders, h)
		}
		say(2, fmt.Sprintf("Waits for a lock held by %s, for %s. It moves when that transaction commits or rolls back; c on the holder cancels its statement, K ends it.",
			strings.Join(holders, ", "), age(max(0, b.Since))))
	}
	var blocking []string
	for _, o := range m.activity.list {
		for _, id := range o.Blocked {
			if id == b.ID {
				blocking = append(blocking, fmt.Sprint(o.ID))
			}
		}
	}
	if len(blocking) > 0 {
		say(2, fmt.Sprintf("Blocks session %s: they wait for locks this session's transaction holds.", strings.Join(blocking, ", ")))
	}
	switch {
	case b.State == "idle in transaction (aborted)":
		say(1, "Its transaction failed and waits for a ROLLBACK; until then it holds its locks.")
	case strings.HasPrefix(b.State, "idle in transaction"):
		lvl := 0
		if b.Since > time.Minute {
			lvl = 1
		}
		say(lvl, fmt.Sprintf("Has a transaction open (%s) and runs nothing (%s): its locks stay held, and VACUUM cannot remove rows deleted after it began.",
			age(max(0, b.Xact)), age(max(0, b.Since))))
	case b.Active():
		d := b.Query
		say(0, fmt.Sprintf("Running a statement for %s.", age(max(0, d))))
		if b.Xact > d+time.Second {
			say(0, fmt.Sprintf("Its transaction has been open for %s.", age(b.Xact)))
		}
	case b.State == "idle":
		say(0, fmt.Sprintf("Connected and idle for %s; the statement below is the last it ran.", age(max(0, b.Since))))
	}
	if w := waitText(b); w != "" && len(b.Blocked) == 0 {
		say(0, w)
	}
	if b.Text != "" {
		body = append(body, "")
		d := sqltext.Postgres
		if m.db != nil {
			d = m.db.Dialect
		}
		wrapped := lipgloss.NewStyle().Width(inner).Render(safe.Line(strings.Join(strings.Fields(b.Text), " ")))
		body = append(body, editor.Highlight(wrapped, d)...)
	}
	return widget.Card(title, "", body, w, h, false)
}

// waitText says what a PostgreSQL wait event means.
func waitText(b *db.Backend) string {
	ev := safe.Line(b.Wait)
	switch b.WaitType {
	case "":
		return ""
	case "Lock":
		return "Waiting for a lock (" + ev + ") that another session holds."
	case "LWLock":
		return "Waiting for one of the server's internal locks (" + ev + "): busy shared memory, usually brief."
	case "IO":
		return "Waiting for the disk (" + ev + "): the pages it needs are not in memory."
	case "Client":
		if b.Wait == "ClientRead" {
			return "Waiting for its client to send the next statement."
		}
		return "Waiting for its client to read what it sent (" + ev + ")."
	case "IPC":
		return "Waiting for another server process (" + ev + ")."
	case "Timeout":
		return "Sleeping (" + ev + ")."
	case "Activity":
		return "A background process, waiting for work (" + ev + ")."
	case "State":
		return "MySQL says: " + ev + "."
	}
	return "Waiting: " + safe.Line(b.WaitType) + ", " + ev + "."
}

// sizesView lists the biggest tables, with their indexes and dead rows.
func (m Model) sizesView(w, h int) (string, []string) {
	a := m.activity
	hints := []string{chrome.Hint("↑↓", "select"), chrome.Hint("r", "read again")}
	if !m.noSessions() {
		hints = append(hints, chrome.Hint("z", "sessions"))
	}
	hints = append(hints, chrome.Hint("?", "all keys"), chrome.Hint("q", "quit"))
	top, bottom := activitySplit(h)
	var total int64
	for _, r := range a.sizes {
		total += r.Total()
	}
	info := fmt.Sprintf("%s in %d tables", format.Bytes(uint64(total)), len(a.sizes))
	if a.sizes == nil && a.loading {
		info = "reading…"
	}
	cols := []widget.Column{
		{ID: 0, Title: "Table", Width: 14, Flex: true},
		{ID: 1, Title: "Total", Width: 9, Right: true},
		{ID: 2, Title: "", Width: 8, Prio: 4},
		{ID: 3, Title: "Indexes", Width: 9, Right: true, Prio: 1},
		{ID: 4, Title: "Rows", Width: 8, Right: true, Prio: 2},
	}
	for _, r := range a.sizes {
		if r.Dead >= 0 { // PostgreSQL counts dead rows and vacuums; the others do not
			cols = append(cols, widget.Column{ID: 5, Title: "Dead", Width: 7, Right: true, Prio: 2},
				widget.Column{ID: 6, Title: "Vacuumed", Width: 10, Right: true, Prio: 3})
			break
		}
	}
	t := widget.Table{
		Columns: cols,
		Rows:    len(a.sizes),
		Cursor:  a.scur,
		Empty:   "no tables",
		Cell: func(i int, c widget.Column, sel bool) string {
			r := a.sizes[i]
			paint := func(st lipgloss.Style, v string) string {
				if sel {
					return v
				}
				return st.Render(v)
			}
			switch c.ID {
			case 0:
				name := safe.Line(r.Name)
				if r.Schema != "" && r.Schema != "public" && r.Schema != "main" {
					return paint(style.S.Muted, safe.Line(r.Schema)+".") + paint(style.S.Text, name)
				}
				return paint(style.S.Text, name)
			case 1:
				return paint(style.S.Text, format.Bytes(uint64(r.Total())))
			case 2:
				frac := 0.0
				if total > 0 {
					frac = float64(r.Total()) / float64(total)
				}
				if sel {
					return widget.PlainBar(frac, c.Width)
				}
				return widget.Bar(frac, c.Width, style.C.Accent)
			case 3:
				return paint(style.S.Subtle, format.Bytes(uint64(r.Indexes)))
			case 4:
				if r.Rows < 0 {
					return paint(style.S.Faint, "?")
				}
				return paint(style.S.Subtle, compact(r.Rows))
			case 5:
				p := deadShare(r)
				if p < 0 {
					return ""
				}
				st := style.S.Muted
				if p >= 0.2 && r.Dead > 1000 {
					st = style.FG(colWait())
				}
				return paint(st, fmt.Sprintf("%.0f%%", 100*p))
			case 6:
				switch {
				case r.Vacuumed >= 0:
					return paint(style.S.Muted, age(r.Vacuumed)+" ago")
				case r.Dead >= 0:
					return paint(style.S.Faint, "never")
				}
			}
			return ""
		},
	}
	var above string
	if a.sizeErr != nil {
		above = widget.Card("Sizes", "", strings.Split(style.FG(colBad()).Width(widget.CardInner(w)).Render(a.sizeErr.Error()), "\n"), w, top, true)
	} else {
		above = t.Render("Sizes", info, w, top, true)
	}
	if bottom == 0 {
		return above, hints
	}
	var sel *db.RelSize
	if a.scur.Pos < len(a.sizes) {
		sel = &a.sizes[a.scur.Pos]
	}
	return layout.Stack(above, m.sizeCard(sel, total, w, bottom)), hints
}

// deadShare is the fraction of a table's rows that are dead, or -1 when
// not known.
func deadShare(r db.RelSize) float64 {
	if r.Dead < 0 {
		return -1
	}
	all := float64(r.Dead) + max(0, r.Rows)
	if r.Rows < 0 || all <= 0 {
		return -1
	}
	return float64(r.Dead) / all
}

func (m Model) sizeCard(r *db.RelSize, total int64, w, h int) string {
	if r == nil {
		var body []string
		if m.noSessions() {
			body = strings.Split(style.S.Muted.Width(widget.CardInner(w)).Render("SQLite runs inside quarry: there is no server and no other sessions, so this view shows the file's tables and indexes."), "\n")
		}
		return widget.Card("Table", "", body, w, h, false)
	}
	inner := widget.CardInner(w)
	var body []string
	say := func(level int, t string) {
		mark, st := "· ", style.S.Text
		if level == 1 {
			mark, st = "▲ ", style.FG(colWait())
		}
		for i, l := range strings.Split(style.S.Text.Width(inner-2).Render(t), "\n") {
			lead := "  "
			if i == 0 {
				lead = st.Render(mark)
			}
			body = append(body, lead+l)
		}
	}
	share := 0.0
	if total > 0 {
		share = 100 * float64(r.Total()) / float64(total)
	}
	say(0, fmt.Sprintf("%s on disk, %.0f%% of what this list holds: %s of table pages and %s of indexes.",
		format.Bytes(uint64(r.Total())), share, format.Bytes(uint64(r.Table)), format.Bytes(uint64(r.Indexes))))
	if r.Table > 0 && r.Indexes > r.Table {
		say(0, "Its indexes are bigger than the table: each one is a copy of its columns, kept sorted, and every write updates them all. Unused ones cost writes and memory for nothing.")
	}
	if p := deadShare(*r); p >= 0 {
		lvl := 0
		if p >= 0.2 && r.Dead > 1000 {
			lvl = 1
		}
		say(lvl, fmt.Sprintf("%s dead rows (%.0f%%): an UPDATE or DELETE leaves the old version in place for transactions that may still see it (MVCC), until VACUUM finds no one can and reuses the space.",
			count(r.Dead), 100*p))
	}
	switch {
	case r.Vacuumed >= 0:
		say(0, "Last vacuumed "+age(r.Vacuumed)+" ago.")
	case r.Dead >= 0:
		say(0, "Never vacuumed since the statistics were reset: autovacuum starts when dead rows pass a fifth of the table.")
	}
	if r.Analyzed >= 0 {
		say(0, "Statistics gathered "+age(r.Analyzed)+" ago: the planner's row estimates come from them.")
	}
	if r.Free > 1<<20 {
		say(0, fmt.Sprintf("%s allocated but unused: space freed by deletes, which InnoDB reuses for new rows; OPTIMIZE TABLE gives it back to the disk.", format.Bytes(uint64(r.Free))))
	}
	if m.noSessions() {
		body = append(body, "")
		body = append(body, strings.Split(style.S.Muted.Width(inner).Render("SQLite runs inside quarry: there is no server and no other sessions, so this view shows the file's tables and indexes."), "\n")...)
	}
	name := safe.Line(r.Name)
	if r.Schema != "" && r.Schema != "public" && r.Schema != "main" {
		name = safe.Line(r.Schema) + "." + name
	}
	return widget.Card(name, "", body, w, h, false)
}
