package ui

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/edit"
	"github.com/arthurdaquinosilva/quarry/internal/editor"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/transfer"
	"github.com/arthurdaquinosilva/tuikit/style"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// edits are the changes queued on a tab's result, applied together in one
// transaction.
type edits struct {
	table   edit.Table
	keyCols []int // the result's columns holding the key, in key order
	rows    map[int]*rowEdit
	undo    []undoStep
	review  bool  // the statements show, waiting for y
	err     error // why the last apply failed
}

// rowEdit is one row's queued change.
type rowEdit struct {
	key    []any           // the key's values, as the database gave them
	old    map[int]any     // values of edited columns when edited, by result column
	set    map[int]*string // new values by result column; nil is NULL
	delete bool
}

// undoStep restores one cell, or a row's deletion, as it was.
type undoStep struct {
	row, col int // col -1: the row's deletion
	had      bool
	val      *string
	deleted  bool
}

func (e *edits) count() int {
	n := 0
	for _, r := range e.rows {
		if r.delete || len(r.set) > 0 {
			n++
		}
	}
	return n
}

// unapplied reports whether q has changes not applied yet.
func (q *queryTab) unapplied() bool { return q.edits != nil && q.edits.count() > 0 }

// editable finds what q's result can be changed through: one table, with
// a primary key whose columns are all in the result. It says why not
// otherwise.
func (m Model) editable(q *queryTab) (*edits, error) {
	if q.edits != nil {
		return q.edits, nil
	}
	if m.db.ReadOnly {
		return nil, fmt.Errorf("read-only connection: nothing can be changed")
	}
	if !wrappable(q.res) {
		return nil, fmt.Errorf("only the rows of a SELECT can be changed")
	}
	parts := fromTableParts(q.base, m.db.Dialect)
	if len(parts) == 0 || m.cat == nil {
		return nil, fmt.Errorf("rows can be changed when they come from one table: select … from orders, with no join")
	}
	var t *db.Table
	if len(parts) == 1 {
		t = m.cat.Table("", parts[0])
	} else {
		t = m.cat.Table(parts[len(parts)-2], parts[len(parts)-1])
	}
	if t == nil {
		return nil, fmt.Errorf("%s is not in the catalog: R in the Schema view reads it again", strings.Join(parts, "."))
	}
	if t.Kind != "table" && t.Kind != "partitioned table" {
		return nil, fmt.Errorf("%s is a %s: rows are changed in a table", t.Name, t.Kind)
	}
	e := &edits{table: edit.Table{SQL: m.sqlName(t), Name: t.Name, Dialect: dialectName(m.db.Dialect)}, rows: map[int]*rowEdit{}}
	for _, c := range t.Columns {
		if !c.PK {
			continue
		}
		at := -1
		for i, f := range q.res.Columns {
			if f.Name == c.Name {
				if at >= 0 {
					return nil, fmt.Errorf("the result has %s twice", c.Name)
				}
				at = i
			}
		}
		if at < 0 {
			return nil, fmt.Errorf("rows are found by their primary key, and the result lacks %s: select it too", c.Name)
		}
		e.table.Key = append(e.table.Key, c.Name)
		e.table.KeyType = append(e.table.KeyType, c.Type)
		e.keyCols = append(e.keyCols, at)
	}
	if len(e.keyCols) == 0 {
		return nil, fmt.Errorf("%s has no primary key, so a row cannot be told apart from its twins: quarry changes rows only by their key", t.Name)
	}
	return e, nil
}

// column is the table's column a result column shows, if it is one.
func (m Model) column(q *queryTab, e *edits, c int) *db.Column {
	if c >= len(q.res.Columns) || m.cat == nil {
		return nil
	}
	parts := fromTableParts(q.base, m.db.Dialect)
	var t *db.Table
	if len(parts) == 1 {
		t = m.cat.Table("", parts[0])
	} else if len(parts) > 1 {
		t = m.cat.Table(parts[len(parts)-2], parts[len(parts)-1])
	}
	if t == nil {
		return nil
	}
	return t.Column(q.res.Columns[c].Name)
}

// editThen continues an edit once the row's values are known: row and
// col are the cell the edit began on, wherever the cursor is now.
type editThen func(m Model, q *queryTab, row, col int, r *rowEdit, old any) (Model, tea.Cmd)

// editRowMsg brings a row read again by its key, to edit.
type editRowMsg struct {
	tab, row, col int
	key           []any
	val           any
	err           error
	then          editThen
}

// editTarget checks that the result can be changed, and column col with
// it when needCol.
func (m Model) editTarget(q *queryTab, col int, needCol bool) (*edits, *db.Column, error) {
	e, err := m.editable(q)
	if err != nil {
		return nil, nil, err
	}
	if !needCol {
		return e, nil, nil
	}
	c := m.column(q, e, col)
	if c == nil {
		return nil, nil, fmt.Errorf("%s is not a column of %s: only the table's own columns can be changed", q.res.Columns[col].Name, e.table.Name)
	}
	if transfer.KindOf(c.Type) == transfer.Bytes {
		return nil, nil, fmt.Errorf("binary values are not edited here: write an UPDATE")
	}
	return e, c, nil
}

// startEdit edits the selected cell: see startEditAt.
func (m Model) startEdit(then editThen, needCol bool) (Model, tea.Cmd) {
	q := m.q()
	return m.startEditAt(q, q.row.Pos, q.col, then, needCol)
}

// startEditAt reads row again by its key (the grid holds display text,
// cut and cleaned; a change needs the values themselves), then calls then
// with it. A row already read is not read again.
func (m Model) startEditAt(q *queryTab, row, col int, then editThen, needCol bool) (Model, tea.Cmd) {
	e, c, err := m.editTarget(q, col, needCol)
	if err != nil {
		m.note, m.noteErr = err.Error(), true
		return m, nil
	}
	if q.running || q.res == nil || row >= q.res.Len() {
		return m, nil
	}
	q.edits = e
	if r, ok := e.rows[row]; ok {
		if _, known := r.old[col]; known || !needCol {
			return then(m, q, row, col, r, r.old[col])
		}
	}
	cells, err := q.res.Row(row)
	if err != nil {
		m.note, m.noteErr = err.Error(), true
		return m, nil
	}
	var where []string
	var args []any
	for i, kc := range e.keyCols {
		cell := cells[kc]
		if cell.Null {
			m.note, m.noteErr = "this row's key is NULL: it cannot be found again", true
			return m, nil
		}
		where = append(where, transfer.QuoteName(e.table.Key[i], e.table.Dialect)+" = "+e.table.Param(i+1))
		args = append(args, cell.Text)
	}
	var sel []string
	for _, k := range e.table.Key {
		sel = append(sel, transfer.QuoteName(k, e.table.Dialect))
	}
	if needCol {
		sel = append(sel, transfer.QuoteName(c.Name, e.table.Dialect))
	}
	query := "select " + strings.Join(sel, ", ") + " from " + e.table.SQL + " where " + strings.Join(where, " and ")
	d, tab, nkey := m.db, q.id, len(e.keyCols)
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		vals, err := d.Row(ctx, query, args...)
		msg := editRowMsg{tab: tab, row: row, col: col, err: err, then: then}
		if err == nil {
			msg.key = vals[:nkey]
			if needCol {
				msg.val = vals[len(vals)-1]
			}
		}
		return msg
	}
}

func (m Model) updateEditRow(msg editRowMsg) (Model, tea.Cmd) {
	q := m.find(msg.tab)
	if q == nil || q.edits == nil {
		return m, nil
	}
	if msg.err != nil {
		m.note, m.noteErr = "this row cannot be found again by its key ("+safe.Line(msg.err.Error())+"): run the statement again", true
		return m, nil
	}
	r := q.edits.rows[msg.row]
	if r == nil {
		r = &rowEdit{key: msg.key, old: map[int]any{}, set: map[int]*string{}}
		q.edits.rows[msg.row] = r
	}
	if _, ok := r.old[msg.col]; !ok {
		r.old[msg.col] = msg.val
	}
	return msg.then(m, q, msg.row, msg.col, r, r.old[msg.col])
}

// changeCell asks for the selected cell's new value. The prompt opens at
// once with the value the grid shows, so that nothing typed meanwhile
// reaches the grid; the value itself, read again in the background,
// replaces it unless typing has begun.
func (m Model) changeCell() (Model, tea.Cmd) {
	q := m.q()
	if q.running || q.res == nil || q.row.Pos >= q.res.Len() {
		return m, nil
	}
	row, col := q.row.Pos, q.col
	e, c, err := m.editTarget(q, col, true)
	if err != nil {
		m.note, m.noteErr = err.Error(), true
		return m, nil
	}
	q.edits = e
	kind := transfer.KindOf(c.Type)
	r := e.rows[row]
	if r != nil && r.delete {
		m.note, m.noteErr = "this row is to be deleted: u undoes that", true
		return m, nil
	}
	cur, known := "", false
	if r != nil {
		if v, ok := r.set[col]; ok {
			known = true
			if v != nil {
				cur = *v
			}
		} else if old, ok := r.old[col]; ok {
			cur, known = transfer.TextOf(transfer.Value(old, kind), kind), true
		}
	}
	if !known {
		if cells, err := q.res.Row(row); err == nil && col < len(cells) && !cells[col].Null {
			cur = cells[col].Text
		}
	}
	const several = "this value has several lines: change it with an UPDATE in the editor"
	if known && strings.ContainsAny(cur, "\n\r") {
		m.note, m.noteErr = several, true
		return m, nil
	}
	in := newInput()
	in.Prompt = ""
	in.SetValue(cur)
	in.CursorEnd()
	in.Focus()
	in.CharLimit = 0
	tag := new(int)
	tab := q.id
	m.prompt = &prompt{label: fmt.Sprintf("%s (%s)", safe.Line(c.Name), strings.ToLower(c.Type)), in: in, tag: tag,
		done: func(m Model, v string) (Model, tea.Cmd) {
			q := m.find(tab)
			if q == nil || q.edits == nil {
				return m, nil
			}
			return m.startEditAt(q, row, col, func(m Model, q *queryTab, row, col int, _ *rowEdit, _ any) (Model, tea.Cmd) {
				m.setCell(q, row, col, &v)
				return m, nil
			}, true)
		}}
	if known {
		return m, nil
	}
	return m.startEditAt(q, row, col, func(m Model, q *queryTab, row, col int, _ *rowEdit, old any) (Model, tea.Cmd) {
		p := m.prompt
		if p == nil || p.tag != tag {
			return m, nil
		}
		raw := transfer.TextOf(transfer.Value(old, kind), kind)
		if strings.ContainsAny(raw, "\n\r") {
			m.prompt = nil
			m.note, m.noteErr = several, true
			return m, nil
		}
		if p.in.Value() == cur && raw != cur {
			p.in.SetValue(raw)
			p.in.CursorEnd()
		}
		return m, nil
	}, true)
}

// setCell queues a cell's new value; one equal to the value it had
// drops the change.
func (m *Model) setCell(q *queryTab, row, col int, v *string) {
	e := q.edits
	r := e.rows[row]
	prev, had := r.set[col]
	e.undo = append(e.undo, undoStep{row: row, col: col, had: had, val: prev})
	c := m.column(q, e, col)
	kind := transfer.KindOf(c.Type)
	old := transfer.Value(r.old[col], kind)
	unchanged := (v == nil && old == nil) || (v != nil && old != nil && *v == transfer.TextOf(old, kind))
	if unchanged {
		delete(r.set, col)
	} else {
		r.set[col] = v
	}
	m.note, m.noteErr = m.pendingNote(q), false
}

// setNull queues NULL for the selected cell.
func (m Model) setNull() (Model, tea.Cmd) {
	return m.startEdit(func(m Model, q *queryTab, row, col int, r *rowEdit, _ any) (Model, tea.Cmd) {
		if r.delete {
			m.note, m.noteErr = "this row is to be deleted: u undoes that", true
			return m, nil
		}
		if c := m.column(q, q.edits, col); !c.Nullable {
			m.note, m.noteErr = c.Name+" is NOT NULL", true
			return m, nil
		}
		m.setCell(q, row, col, nil)
		return m, nil
	}, true)
}

// toggleDelete marks the selected row to be deleted, or not.
func (m Model) toggleDelete() (Model, tea.Cmd) {
	return m.startEdit(func(m Model, q *queryTab, row, _ int, r *rowEdit, _ any) (Model, tea.Cmd) {
		q.edits.undo = append(q.edits.undo, undoStep{row: row, col: -1, deleted: r.delete})
		r.delete = !r.delete
		m.note, m.noteErr = m.pendingNote(q), false
		return m, nil
	}, false)
}

// undoEdit takes back the last change.
func (m Model) undoEdit() (Model, tea.Cmd) {
	q := m.q()
	if q.edits == nil || len(q.edits.undo) == 0 {
		m.note = "nothing to undo"
		return m, nil
	}
	e := q.edits
	s := e.undo[len(e.undo)-1]
	e.undo = e.undo[:len(e.undo)-1]
	r := e.rows[s.row]
	switch {
	case s.col < 0:
		r.delete = s.deleted
	case s.had:
		r.set[s.col] = s.val
	default:
		delete(r.set, s.col)
	}
	q.row.Pos = s.row
	if s.col >= 0 {
		q.col = s.col
	}
	q.row.Scroll(q.res.Len(), m.gridRows())
	m.showCol(q)
	m.note, m.noteErr = "undone · "+m.pendingNote(q), false
	return m, nil
}

func (m Model) pendingNote(q *queryTab) string {
	n := q.edits.count()
	if n == 0 {
		return "no changes pending"
	}
	return fmt.Sprintf("%s to change · w reviews and applies them", plural(n, "row"))
}

// changes lists the queued changes, by row.
func (m Model) changes(q *queryTab) []edit.Change {
	e := q.edits
	var rows []int
	for i, r := range e.rows {
		if r.delete || len(r.set) > 0 {
			rows = append(rows, i)
		}
	}
	sort.Ints(rows)
	var out []edit.Change
	for _, i := range rows {
		r := e.rows[i]
		c := edit.Change{Key: r.key, Delete: r.delete}
		if !r.delete {
			var cols []int
			for col := range r.set {
				cols = append(cols, col)
			}
			sort.Ints(cols)
			for _, col := range cols {
				tc := m.column(q, e, col)
				c.Cols = append(c.Cols, tc.Name)
				c.Types = append(c.Types, tc.Type)
				c.New = append(c.New, r.set[col])
				c.Old = append(c.Old, r.old[col])
			}
		}
		out = append(out, c)
	}
	return out
}

// review shows the statements the changes make, and asks to apply them.
func (m Model) review() (Model, tea.Cmd) {
	q := m.q()
	if !q.unapplied() {
		m.note = "no changes pending: c changes a value, N sets NULL, D deletes a row"
		return m, nil
	}
	e := q.edits
	e.review, e.err = true, nil
	n := e.count()
	ask := fmt.Sprintf("Apply %s to %s in one transaction?", plural(n, "change"), safe.Line(e.table.Name))
	if m.prof.Env == profile.Production {
		ask = fmt.Sprintf("PRODUCTION (%s): %s", safe.Line(m.prof.Label()), ask)
	}
	m.question = &question{msg: ask, yes: func(m Model) (Model, tea.Cmd) {
		return m.applyEdits()
	}, no: func(m Model) (Model, tea.Cmd) {
		if q := m.q(); q.edits != nil {
			q.edits.review = false
		}
		m.note, m.noteErr = "not applied: the changes stay queued", false
		return m, nil
	}}
	return m, nil
}

type editsDoneMsg struct {
	tab int
	n   int
	err error
}

// applyEdits runs the changes in one transaction, then the statement
// again to show the rows as they are now.
func (m Model) applyEdits() (Model, tea.Cmd) {
	q := m.q()
	e := q.edits
	if q.sess == nil {
		m.note, m.noteErr = "the tab's session is not open", true
		return m, nil
	}
	changes := m.changes(q)
	sess, table, tab := q.sess, e.table, q.id
	return m.startJob("applying", fmt.Sprintf("%s to %s", plural(len(changes), "change"), table.Name), func(ctx context.Context, _ *atomic.Int64) jobDoneMsg {
		err := sess.Tx(ctx, func(tx *sql.Tx) error { return edit.Apply(ctx, tx, table, changes) })
		return jobDoneMsg{edits: &editsDoneMsg{tab: tab, n: len(changes), err: err}, keepErr: true}
	})
}

func (m Model) updateEditsDone(msg editsDoneMsg) (Model, tea.Cmd) {
	q := m.find(msg.tab)
	if q == nil || q.edits == nil {
		return m, nil
	}
	if msg.err != nil {
		q.edits.err = msg.err
		q.edits.review = true
		m.note, m.noteErr = "nothing was applied: the transaction was rolled back", true
		return m, nil
	}
	name := q.edits.table.Name
	q.edits = nil
	m, cmd := m.rerun(q)
	m.note, m.noteErr = fmt.Sprintf("applied %s to %s in one transaction", plural(msg.n, "change"), name), false
	return m, cmd
}

// discardEdits drops every queued change, after asking.
func (m Model) discardEdits(then func(Model) (Model, tea.Cmd)) (Model, tea.Cmd) {
	q := m.q()
	n := q.edits.count()
	m.question = &question{msg: fmt.Sprintf("Discard %s not applied to %s?", plural(n, "change"), safe.Line(q.edits.table.Name)), yes: func(m Model) (Model, tea.Cmd) {
		m.q().edits = nil
		if then != nil {
			return then(m)
		}
		m.note, m.noteErr = "changes discarded", false
		return m, nil
	}}
	return m, nil
}

// editsCard shows the statements the queued changes make, and why the
// last attempt failed.
func (m Model) editsCard(q *queryTab, w, h int) string {
	e := q.edits
	inner := widget.CardInner(w)
	var body []string
	if e.err != nil {
		body = append(body, strings.Split(style.FG(colBad()).Width(inner).Render(safe.Line(e.err.Error())), "\n")...)
		if hint := db.ErrorHint(e.err); hint != "" {
			body = append(body, strings.Split(style.S.Subtle.Width(inner).Render(hint), "\n")...)
		}
		body = append(body, "")
	}
	var lines []string
	for _, c := range m.changes(q) {
		lines = append(lines, safe.Line(e.table.Write(c).Show)+";")
	}
	text := strings.Join(lines, "\n")
	for _, l := range editor.Highlight(text, m.db.Dialect) {
		body = append(body, strings.Split(style.S.Text.Width(inner).Render(l), "\n")...)
	}
	body = append(body, "")
	body = append(body, strings.Split(style.S.Muted.Width(inner).Render(
		"Each row is read again and locked first, and the values you changed must still be what you saw: if someone changed one meanwhile, nothing is applied and their change is kept."), "\n")...)
	info := style.S.Muted.Render(plural(e.count(), "row") + " · one transaction")
	return widget.Card("Changes to "+safe.Line(e.table.Name), info, body, w, h, true)
}

// editedCell is a queued value for a cell, if there is one.
func (q *queryTab) editedCell(row, col int) (val *string, edited, deleted bool) {
	if q.edits == nil {
		return nil, false, false
	}
	r, ok := q.edits.rows[row]
	if !ok {
		return nil, false, false
	}
	if r.delete {
		return nil, false, true
	}
	v, ok := r.set[col]
	return v, ok, false
}
