package db

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/arthurdaquinosilva/quarry/internal/spill"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// TxState is where a session stands with transactions.
type TxState int

const (
	TxNone   TxState = iota // each statement commits on its own
	TxOpen                  // a transaction is open: writes wait for COMMIT
	TxFailed                // PostgreSQL: a statement failed, and only ROLLBACK is taken
)

// TxState says whether the session is in a transaction. PostgreSQL reports it;
// for MySQL and SQLite the session follows the statements it ran.
func (s *Session) TxState() TxState {
	if s.db.Dialect == sqltext.Postgres {
		st := byte('I')
		s.c.Raw(func(dc any) error {
			if c, ok := dc.(*stdlib.Conn); ok {
				st = c.Conn().PgConn().TxStatus()
			}
			return nil
		})
		switch st {
		case 'T':
			return TxOpen
		case 'E':
			return TxFailed
		}
		return TxNone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inTx {
		return TxOpen
	}
	return TxNone
}

// follow notes what a statement that ran did to the transaction, where
// the server does not say (MySQL, SQLite).
func (s *Session) follow(info sqltext.Info, stmt string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch info.Verb {
	case "BEGIN", "START":
		s.inTx = true
	case "COMMIT", "END":
		s.inTx = false
	case "ROLLBACK":
		if !strings.Contains(strings.ToUpper(stmt), " TO ") {
			s.inTx = false
		}
	case "CREATE", "ALTER", "DROP", "TRUNCATE", "RENAME":
		if s.db.Dialect == sqltext.MySQL {
			s.inTx = false // MySQL commits before and after DDL
		}
	}
}

// Begin, Commit and Rollback run the statements, for keys and buttons.
func (s *Session) Begin(ctx context.Context) error    { return s.control(ctx, "BEGIN") }
func (s *Session) Commit(ctx context.Context) error   { return s.control(ctx, "COMMIT") }
func (s *Session) Rollback(ctx context.Context) error { return s.control(ctx, "ROLLBACK") }

func (s *Session) control(ctx context.Context, stmt string) error {
	s.mu.Lock()
	r := s.cur
	s.mu.Unlock()
	if r != nil {
		r.Close()
	}
	if _, err := s.c.ExecContext(ctx, stmt); err != nil {
		return s.db.scrub(err)
	}
	s.follow(sqltext.Classify(stmt, s.db.Dialect), stmt)
	return nil
}

// Preview is what a write would do, found by running it and rolling it
// back.
type Preview struct {
	Verb  string
	Table string // the table it writes, when quarry can tell
	// Affected is how many rows the statement itself wrote; -1 when the
	// database did not say.
	Affected int64
	// Effects are the rows written in every table, cascades and triggers
	// included (PostgreSQL).
	Effects []Effect
	// Cascaded is SQLite's count of rows written by cascades and
	// triggers; -1 when unknown.
	Cascaded int64
	// Columns and After are a sample of the rows as written (for DELETE,
	// as they were); Before is each sampled row as it was, when the table
	// has a primary key to find it by, else nil.
	Columns []string
	After   [][]spill.Cell
	Before  [][]spill.Cell
	More    bool // more rows were written than sampled
	Locks   []string
	Took    time.Duration
}

// Effect is the rows written in one table.
type Effect struct {
	Table                      string
	Inserted, Updated, Deleted int64
}

// SampleRows is how many rows a preview shows.
const SampleRows = 20

// Previewable says whether a statement can be previewed: a write of rows
// (not of the schema, which MySQL commits at once, nor a COPY or a CALL
// whose effects may leave the database).
func Previewable(info sqltext.Info) bool {
	switch info.Verb {
	case "UPDATE", "DELETE", "INSERT", "REPLACE", "MERGE", "UPSERT":
		return true
	}
	return false
}

// Preview runs stmt in a savepoint and rolls it back, noting what it did.
// The session's own transaction, if one is open, is left as it was.
func (s *Session) Preview(ctx context.Context, stmt string) (*Preview, error) {
	info := sqltext.Classify(stmt, s.db.Dialect)
	if !Previewable(info) {
		return nil, fmt.Errorf("%s cannot be previewed: only writes of rows can", info.Verb)
	}
	if s.db.ReadOnly {
		return nil, fmt.Errorf("read-only connection: %s changes the database", info.Verb)
	}
	s.mu.Lock()
	r := s.cur
	s.mu.Unlock()
	if r != nil {
		r.Close()
	}
	state := s.TxState()
	if state == TxFailed {
		return nil, errors.New("the transaction failed: roll it back before running more")
	}
	exec := func(q string) error {
		_, err := s.c.ExecContext(ctx, q)
		return err
	}
	if state == TxNone {
		if err := exec("BEGIN"); err != nil {
			return nil, s.db.scrub(err)
		}
	}
	if err := exec("SAVEPOINT quarry_preview"); err != nil {
		if state == TxNone {
			exec("ROLLBACK")
		}
		return nil, s.db.scrub(err)
	}
	// However it ends, nothing it did stays. A context of its own, so a
	// cancelled preview still rolls back.
	defer func() {
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if state == TxNone {
			s.c.ExecContext(bg, "ROLLBACK")
			return
		}
		s.c.ExecContext(bg, "ROLLBACK TO SAVEPOINT quarry_preview")
		s.c.ExecContext(bg, "RELEASE SAVEPOINT quarry_preview")
	}()

	p := &Preview{Verb: info.Verb, Table: sqltext.Target(stmt, s.db.Dialect), Affected: -1, Cascaded: -1}
	var before map[string]Effect
	var changesBefore int64
	switch s.db.Dialect {
	case sqltext.Postgres:
		before = s.pgEffects(ctx)
	case sqltext.SQLite:
		s.c.QueryRowContext(ctx, "select total_changes()").Scan(&changesBefore)
	}
	start := time.Now()
	if err := s.previewRun(ctx, stmt, info, p); err != nil {
		return nil, s.db.scrub(err)
	}
	p.Took = time.Since(start)
	switch s.db.Dialect {
	case sqltext.Postgres:
		after := s.pgEffects(ctx)
		for t, a := range after {
			b := before[t]
			e := Effect{Table: t, Inserted: a.Inserted - b.Inserted, Updated: a.Updated - b.Updated, Deleted: a.Deleted - b.Deleted}
			if e.Inserted != 0 || e.Updated != 0 || e.Deleted != 0 {
				p.Effects = append(p.Effects, e)
			}
		}
		sort.Slice(p.Effects, func(i, j int) bool { return p.Effects[i].Table < p.Effects[j].Table })
		p.Locks = s.pgLocks(ctx)
	case sqltext.SQLite:
		var total int64
		if s.c.QueryRowContext(ctx, "select total_changes()").Scan(&total) == nil && p.Affected >= 0 {
			p.Cascaded = max(0, total-changesBefore-p.Affected)
		}
	case sqltext.MySQL:
		p.Locks = s.myLocks(ctx)
	}
	// The rows as they were: back to before the write, then read again
	// by primary key.
	if len(p.After) > 0 && p.Verb == "UPDATE" && p.Table != "" {
		if err := exec("ROLLBACK TO SAVEPOINT quarry_preview"); err == nil {
			p.Before = s.rowsBefore(ctx, p)
		}
	}
	return p, nil
}

// previewRun runs the write, sampling the rows it wrote where the
// database can return them.
func (s *Session) previewRun(ctx context.Context, stmt string, info sqltext.Info, p *Preview) error {
	body := strings.TrimRight(strings.TrimSpace(stmt), "; \n\t")
	returning := sqltext.HasWord(body, "RETURNING", s.db.Dialect)
	var q string
	switch {
	case s.db.Dialect == sqltext.Postgres && !returning && info.Verb != "MERGE":
		// A data-modifying WITH runs to the end whatever the LIMIT, and the
		// window counts every row before it.
		q = "WITH quarry_preview AS (" + body + " RETURNING *) SELECT *, count(*) OVER () FROM quarry_preview LIMIT " + fmt.Sprint(SampleRows+1)
	case s.db.Dialect == sqltext.SQLite && !returning && info.Verb != "MERGE":
		q = body + " RETURNING *"
	}
	if q != "" {
		if err := s.sample(ctx, q, p, s.db.Dialect == sqltext.Postgres); err == nil {
			return nil
		}
		// The rewrite was refused (a statement PostgreSQL will not put in a
		// WITH): back to the savepoint, and run it as written.
		if _, err := s.c.ExecContext(ctx, "ROLLBACK TO SAVEPOINT quarry_preview"); err != nil {
			return err
		}
		p.Columns, p.After, p.More = nil, nil, false
	}
	if returning {
		return s.sample(ctx, body, p, false)
	}
	res, err := s.c.ExecContext(ctx, body)
	if err != nil {
		return err
	}
	p.Affected, _ = res.RowsAffected()
	return nil
}

// sample reads up to SampleRows rows of q. counted says its last column
// is the count of every row.
func (s *Session) sample(ctx context.Context, q string, p *Preview, counted bool) error {
	rows, err := s.c.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	if counted {
		cols = cols[:len(cols)-1]
	}
	p.Columns = cols
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var total int64
	if counted {
		ptrs = append(ptrs, &total)
	}
	n := int64(0)
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		n++
		if len(p.After) < SampleRows {
			row := make([]spill.Cell, len(cols))
			for i, v := range vals {
				row[i] = Format(v)
			}
			p.After = append(p.After, row)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	p.Affected = n
	if counted {
		if n == 0 {
			total = 0
		}
		p.Affected = total
	}
	p.More = p.Affected > int64(len(p.After))
	return nil
}

func (s *Session) pgEffects(ctx context.Context) map[string]Effect {
	out := map[string]Effect{}
	rows, err := s.c.QueryContext(ctx, `select relid::regclass::text, n_tup_ins, n_tup_upd, n_tup_del from pg_stat_xact_user_tables`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e Effect
		if rows.Scan(&e.Table, &e.Inserted, &e.Updated, &e.Deleted) == nil {
			out[e.Table] = e
		}
	}
	return out
}

func (s *Session) pgLocks(ctx context.Context) []string {
	rows, err := s.c.QueryContext(ctx, `
		select l.relation::regclass::text, l.mode from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.mode <> 'AccessShareLock'
		  and c.relkind in ('r', 'p') and c.relnamespace <> 'pg_catalog'::regnamespace
		order by 1, 2`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var rel, mode string
		if rows.Scan(&rel, &mode) == nil {
			out = append(out, rel+": "+mode)
		}
	}
	return out
}

func (s *Session) myLocks(ctx context.Context) []string {
	rows, err := s.c.QueryContext(ctx, `
		select object_name, lock_mode, count(*) from performance_schema.data_locks
		where thread_id = ps_current_thread_id() and lock_type = 'RECORD'
		group by object_name, lock_mode order by 1, 2`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var obj, mode string
		var n int64
		if rows.Scan(&obj, &mode, &n) == nil {
			out = append(out, fmt.Sprintf("%s: %d row locks (%s)", obj, n, mode))
		}
	}
	return out
}

// rowsBefore reads the sampled rows as they were, by the table's primary
// key; nil when it has none or a row cannot be found.
func (s *Session) rowsBefore(ctx context.Context, p *Preview) [][]spill.Cell {
	pk := s.primaryKey(ctx, p.Table)
	if len(pk) == 0 {
		return nil
	}
	idx := make([]int, len(pk))
	for i, k := range pk {
		idx[i] = -1
		for j, c := range p.Columns {
			if c == k {
				idx[i] = j
			}
		}
		if idx[i] < 0 {
			return nil
		}
	}
	var where []string
	for i, k := range pk {
		ph := "?"
		if s.db.Dialect == sqltext.Postgres {
			ph = fmt.Sprintf("$%d", i+1)
		}
		where = append(where, QuoteIdent(s.db.Dialect, k)+" = "+ph)
	}
	q := "select * from " + p.Table + " where " + strings.Join(where, " and ")
	out := make([][]spill.Cell, len(p.After))
	for r, row := range p.After {
		args := make([]any, len(pk))
		for i, j := range idx {
			if row[j].Null {
				return nil
			}
			args[i] = row[j].Text
		}
		got, err := s.oneRow(ctx, q, len(p.Columns), args...)
		if err != nil || got == nil {
			return nil
		}
		out[r] = got
	}
	return out
}

func (s *Session) oneRow(ctx context.Context, q string, n int, args ...any) ([]spill.Cell, error) {
	rows, err := s.c.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	if len(cols) != n || !rows.Next() {
		return nil, rows.Err()
	}
	vals := make([]any, n)
	ptrs := make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	row := make([]spill.Cell, n)
	for i, v := range vals {
		row[i] = Format(v)
	}
	return row, nil
}

// primaryKey is the primary key's columns of table, as the statement
// names it.
func (s *Session) primaryKey(ctx context.Context, table string) []string {
	var q string
	var args []any
	switch s.db.Dialect {
	case sqltext.Postgres:
		q = `select a.attname from pg_index i join pg_attribute a on a.attrelid = i.indrelid and a.attnum = any(i.indkey)
			where i.indrelid = $1::regclass and i.indisprimary order by array_position(i.indkey, a.attnum)`
		args = []any{table}
	case sqltext.SQLite:
		q = "select name from pragma_table_info(?) where pk > 0 order by pk"
		args = []any{strings.Trim(table, `"`)}
	default:
		return nil
	}
	rows, err := s.c.QueryContext(ctx, q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if rows.Scan(&c) == nil {
			out = append(out, c)
		}
	}
	return out
}
