package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Timing is how long a statement took, run several times over.
type Timing struct {
	Took     []time.Duration // each run, every row fetched, in order
	Rows     int64           // what it returned
	Plan     *plan.Plan      // how it ran, with real row counts; nil where the database cannot say
	TimedOut bool            // a run was stopped at the limit
}

// TimeOptions bound what Time spends.
type TimeOptions struct {
	Limit  time.Duration // for one run
	Budget time.Duration // once the runs take this long together, no more are started
	Runs   int           // the most runs
}

// Hold readies the session for several calls in a row, so that Cancel
// stops them: it closes the result shown, and done lets the session go.
func (s *Session) Hold(ctx context.Context) (held context.Context, done func()) {
	s.mu.Lock()
	prev := s.cur
	s.mu.Unlock()
	if prev != nil {
		prev.Close()
	}
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.stop = cancel
	s.mu.Unlock()
	return ctx, func() {
		cancel()
		s.mu.Lock()
		s.stop = nil
		s.mu.Unlock()
	}
}

// readOnly calls fn in a read-only transaction that is rolled back, where
// the server stops any statement after limit. In the user's own open
// transaction it uses a savepoint (PostgreSQL), or runs as part of it.
func (s *Session) readOnly(ctx context.Context, limit time.Duration, fn func(context.Context) error) error {
	ms := max(1, limit.Milliseconds())
	state := s.TxState()
	if state == TxFailed {
		return errors.New("the transaction failed: roll it back before running more")
	}
	exec := func(ctx context.Context, qs ...string) error {
		for _, q := range qs {
			if _, err := s.c.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}
	after := func(qs ...string) {
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, q := range qs {
			s.c.ExecContext(bg, q)
		}
	}
	switch s.db.Dialect {
	case sqltext.Postgres:
		open, undo := "BEGIN", []string{"ROLLBACK"}
		if state == TxOpen {
			open, undo = "SAVEPOINT quarry_measure", []string{"ROLLBACK TO SAVEPOINT quarry_measure", "RELEASE SAVEPOINT quarry_measure"}
		}
		if err := exec(ctx, open); err != nil {
			return err
		}
		defer after(undo...)
		if err := exec(ctx, "SET LOCAL transaction_read_only = on", fmt.Sprintf("SET LOCAL statement_timeout = %d", ms)); err != nil {
			return err
		}
	case sqltext.MySQL:
		// MySQL counts milliseconds, MariaDB seconds under another name.
		name, value := "max_execution_time", fmt.Sprint(ms)
		var was string
		if s.c.QueryRowContext(ctx, "select @@session.max_execution_time").Scan(&was) != nil {
			name, value = "max_statement_time", fmt.Sprintf("%.3f", limit.Seconds())
			if err := s.c.QueryRowContext(ctx, "select @@session.max_statement_time").Scan(&was); err != nil {
				return fmt.Errorf("the server has no time limit to set, so it is not safe to measure on: %w", err)
			}
		}
		if err := exec(ctx, "SET SESSION "+name+" = "+value); err != nil {
			return err
		}
		defer after("SET SESSION " + name + " = " + was)
		if state == TxNone {
			if err := exec(ctx, "START TRANSACTION READ ONLY"); err != nil {
				return err
			}
			defer after("ROLLBACK")
		}
	}
	return fn(ctx)
}

// limited is a statement's own context: SQLite has no limit of its own.
func (s *Session) limited(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if s.db.Dialect == sqltext.SQLite {
		return context.WithTimeout(ctx, limit)
	}
	return ctx, func() {}
}

// timedOut tells a run stopped at the limit from one the user cancelled.
func timedOut(parent, ctx context.Context, err error) bool {
	if err == nil || parent.Err() != nil {
		return false
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "statement timeout") || strings.Contains(low, "maximum statement execution time exceeded") ||
		strings.Contains(low, "max_statement_time exceeded")
}

// Time runs stmt again and again, fetching every row, then once more for
// its plan. stmt must only read.
func (s *Session) Time(ctx context.Context, stmt string, o TimeOptions) (*Timing, error) {
	if err := OnlyReads(stmt, s.db.Dialect); err != nil {
		return nil, err
	}
	t := &Timing{}
	err := s.readOnly(ctx, o.Limit, func(ctx context.Context) error {
		var spent time.Duration
		for len(t.Took) < o.Runs {
			if n := len(t.Took); spent >= o.Budget && n >= 3 || spent >= 3*o.Budget {
				break
			}
			c, cancel := s.limited(ctx, o.Limit)
			start := time.Now()
			rows, err := s.c.QueryContext(c, stmt)
			var n int64
			if err == nil {
				for rows.Next() {
					n++
				}
				err = rows.Err()
				rows.Close()
			}
			took := time.Since(start)
			t.TimedOut = timedOut(ctx, c, err)
			cancel()
			if t.TimedOut {
				return nil
			}
			if err != nil {
				return err
			}
			t.Took, t.Rows, spent = append(t.Took, took), n, spent+took
		}
		// Best effort: without it there is no count of the rows read.
		switch s.db.Dialect {
		case sqltext.Postgres:
			t.Plan, _ = s.explainPostgres(ctx, stmt, true)
		case sqltext.MySQL:
			t.Plan, _ = s.explainMySQL(ctx, stmt, true)
		default:
			t.Plan, _ = s.explainSQLite(ctx, stmt)
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, s.db.scrub(err)
	}
	return t, nil
}

// RoundTrip is how long the smallest statement takes to go and come back.
func (s *Session) RoundTrip(ctx context.Context) (time.Duration, error) {
	var took []time.Duration
	for range 5 {
		start := time.Now()
		var one int
		if err := s.c.QueryRowContext(ctx, "select 1").Scan(&one); err != nil {
			return 0, s.db.scrub(err)
		}
		took = append(took, time.Since(start))
	}
	slices.Sort(took)
	return took[len(took)/2], nil
}

// OnlyReads says why stmt is not one to run just to time it.
func OnlyReads(stmt string, d sqltext.Dialect) error {
	info := sqltext.Classify(stmt, d)
	if info.Writes || Previewable(info) {
		return fmt.Errorf("%s writes: only a statement that reads is run to be measured", info.Verb)
	}
	if !Checkable(info) {
		return fmt.Errorf("%s cannot be measured: only a SELECT can", info.Verb)
	}
	if len(sqltext.Split(stmt, d)) != 1 {
		return errors.New("one statement at a time can be measured")
	}
	var prev sqltext.Token
	for _, t := range sqltext.Lex(stmt, d) {
		if t.Kind == sqltext.Space || t.Kind == sqltext.Comment {
			continue
		}
		if d != sqltext.SQLite && (prev.Is("FOR") && (t.Is("UPDATE") || t.Is("SHARE") || t.Is("NO") || t.Is("KEY")) || prev.Is("LOCK") && t.Is("IN")) {
			return errors.New("it locks the rows it reads, which others would wait for: measure it without the FOR UPDATE")
		}
		if d == sqltext.MySQL && t.Is("INTO") {
			return errors.New("SELECT … INTO keeps what it reads: measure it without the INTO")
		}
		prev = t
	}
	return nil
}

// harmless are PostgreSQL's functions that are volatile only because
// their answer changes.
var harmless = map[string]bool{"random": true, "gen_random_uuid": true, "uuidv4": true, "uuidv7": true, "clock_timestamp": true, "timeofday": true}

// effects are built-in functions of MySQL and SQLite that do more than
// read, or take time on purpose.
var effects = map[string]bool{"sleep": true, "benchmark": true, "get_lock": true, "release_lock": true, "release_all_locks": true,
	"load_file": true, "last_insert_id": true, "load_extension": true, "master_pos_wait": true, "source_pos_wait": true,
	"wait_for_executed_gtid_set": true, "nextval": true, "setval": true, "writefile": true}

// Effects names a function stmt calls that may do more than read; "" when
// there is none. A read-only transaction does not stop them all.
func (s *Session) Effects(ctx context.Context, stmt string) (string, error) {
	var names []string
	var toks []sqltext.Token
	for _, t := range sqltext.Lex(stmt, s.db.Dialect) {
		if t.Kind != sqltext.Space && t.Kind != sqltext.Comment {
			toks = append(toks, t)
		}
	}
	for i := 0; i+1 < len(toks); i++ {
		if (toks[i].Kind == sqltext.Word || toks[i].Kind == sqltext.Quoted) && toks[i+1].Text == "(" {
			if n := strings.ToLower(sqltext.Ident(toks[i])); !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	if len(names) == 0 {
		return "", nil
	}
	found := ""
	var name string
	note := func() error {
		if found == "" && !harmless[name] {
			found = name
		}
		return nil
	}
	if s.db.Dialect != sqltext.Postgres {
		for _, n := range names {
			if effects[n] {
				return n, nil
			}
		}
	}
	marks := make([]string, len(names))
	args := make([]any, len(names))
	for i, n := range names {
		marks[i], args[i] = "?", n
		if s.db.Dialect == sqltext.Postgres {
			marks[i] = fmt.Sprintf("$%d", i+1)
		}
	}
	in := strings.Join(marks, ", ")
	var err error
	switch s.db.Dialect {
	case sqltext.Postgres:
		err = each(ctx, s.db.pool, "select distinct proname::text from pg_proc where provolatile = 'v' and lower(proname::text) in ("+in+") order by 1", args, note, &name)
	case sqltext.MySQL:
		err = each(ctx, s.db.pool, "select routine_name from information_schema.routines where routine_type = 'FUNCTION' and lower(routine_name) in ("+in+") order by 1", args, note, &name)
	}
	return found, s.db.scrub(err)
}

// Group is a value, or one for each of several columns, that a table
// holds, and how often.
type Group struct {
	Literals []string // as SQL
	Texts    []string // to show
	N        int64    // the rows of the sample with it
}

// Extremes are the most common and the rarest values of some columns,
// taken together. Both are nil for an empty table.
type Extremes struct {
	Common, Rare *Group
	Of           int64 // the rows looked at
	Sampled      bool  // they are some of the table's, so a rarer value may have been missed
}

// sampleRows is how many rows are looked at in a table too big to count
// whole: one over countRows, or whose count takes longer than countTime.
const (
	sampleRows = 100_000
	countRows  = 50_000_000
	countTime  = 2 * time.Second
)

// Extremes finds the most common and the rarest values of cols in t. It
// reads the whole table where that is quick, as a value rare enough to
// matter is one a sample misses.
func (s *Session) Extremes(ctx context.Context, t *Table, cols []string, limit time.Duration) (*Extremes, error) {
	if t.Rows <= countRows {
		e, err := s.extremes(ctx, t, cols, min(limit, countTime), false)
		if err == nil || ctx.Err() != nil {
			return e, err
		}
	}
	return s.extremes(ctx, t, cols, limit, true)
}

func (s *Session) extremes(ctx context.Context, t *Table, cols []string, limit time.Duration, sample bool) (*Extremes, error) {
	out := &Extremes{Sampled: sample}
	var exprs, names, notNull []string
	for i, c := range cols {
		q := s.db.Quote(c)
		e := q + "::text"
		switch s.db.Dialect {
		case sqltext.MySQL:
			e = "cast(" + q + " as char)"
		case sqltext.SQLite:
			e = "quote(" + q + ")"
		}
		exprs = append(exprs, fmt.Sprintf("%s as v%d", e, i))
		names = append(names, fmt.Sprintf("v%d", i))
		notNull = append(notNull, q+" is not null")
	}
	err := s.readOnly(ctx, limit, func(ctx context.Context) error {
		c, cancel := s.limited(ctx, limit)
		defer cancel()
		from := s.tableName(t)
		if sample {
			from = s.sampleOf(c, t, cols)
		}
		groups := fmt.Sprintf("(select %s, count(*) as n from %s quarry_s where %s group by %s) quarry_g",
			strings.Join(exprs, ", "), from, strings.Join(notNull, " and "), strings.Join(numbers(len(cols)), ", "))
		if err := s.c.QueryRowContext(c, "select count(*) from "+from+" quarry_s").Scan(&out.Of); err != nil {
			return err
		}
		pick := func(dir string) (*Group, error) {
			g := &Group{Texts: make([]string, len(cols))}
			into := []any{&g.N}
			for i := range g.Texts {
				into = append(into, &g.Texts[i])
			}
			rows, err := s.c.QueryContext(c, fmt.Sprintf("select n, %s from %s order by n %s, %s limit 1", strings.Join(names, ", "), groups, dir, strings.Join(names, ", ")))
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			if !rows.Next() {
				return nil, rows.Err()
			}
			if err := rows.Scan(into...); err != nil {
				return nil, err
			}
			for i, v := range g.Texts {
				if len(v) > 1000 {
					return nil, errors.New("the values are too long to try")
				}
				if s.db.Dialect == sqltext.SQLite { // quote() wrote it as SQL
					g.Literals = append(g.Literals, v)
					if strings.HasPrefix(v, "'") {
						g.Texts[i] = strings.ReplaceAll(strings.Trim(v, "'"), "''", "'")
					}
					continue
				}
				if s.db.Dialect == sqltext.MySQL {
					v = strings.ReplaceAll(v, `\`, `\\`)
				}
				g.Literals = append(g.Literals, "'"+strings.ReplaceAll(v, "'", "''")+"'")
			}
			return g, nil
		}
		var err error
		if out.Common, err = pick("desc"); err != nil || out.Common == nil {
			return err
		}
		out.Rare, err = pick("asc")
		return err
	})
	if err != nil {
		return nil, s.db.scrub(err)
	}
	return out, nil
}

func (s *Session) tableName(t *Table) string {
	if t.Schema != "" && s.db.Dialect != sqltext.SQLite {
		return s.db.Quote(t.Schema) + "." + s.db.Quote(t.Name)
	}
	return s.db.Quote(t.Name)
}

func numbers(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprint(i + 1)
	}
	return out
}

// sampleOf is a subquery of some of t's rows: all of a small table, pages
// taken at random from a big one in PostgreSQL, and elsewhere runs of rows
// from all along its key, since the first rows of a table are often its
// oldest and alike.
func (s *Session) sampleOf(ctx context.Context, t *Table, cols []string) string {
	name := s.tableName(t)
	var list []string
	for _, c := range cols {
		list = append(list, s.db.Quote(c))
	}
	sel := "select " + strings.Join(list, ", ") + " from " + name
	first := fmt.Sprintf("(%s limit %d)", sel, sampleRows)
	if t.Rows >= 0 && t.Rows <= sampleRows && s.db.Dialect != sqltext.SQLite {
		return first
	}
	if s.db.Dialect == sqltext.Postgres {
		if t.Rows > sampleRows && (t.Kind == "table" || t.Kind == "materialized view" || t.Kind == "partitioned table") {
			return fmt.Sprintf("(%s tablesample system (%.6f) repeatable (1) limit %d)", sel, 100*float64(sampleRows)/float64(t.Rows), sampleRows)
		}
		return first
	}
	key := ""
	for _, c := range t.Columns {
		if c.PK {
			if key != "" || !strings.Contains(strings.ToLower(c.Type), "int") {
				return first
			}
			key = s.db.Quote(c.Name)
		}
	}
	if key == "" {
		return first
	}
	var lo, hi int64
	if s.c.QueryRowContext(ctx, fmt.Sprintf("select min(%s), max(%s) from %s", key, key, name)).Scan(&lo, &hi) != nil || hi-lo <= sampleRows || hi < lo {
		return first
	}
	const parts = 20
	var from []string
	step := (hi - lo) / parts
	for i := range int64(parts) {
		at := lo + i*step
		from = append(from, fmt.Sprintf("select * from (%s where %s >= %d and %s < %d order by %s limit %d) quarry_p%d",
			sel, key, at, key, at+step, key, sampleRows/parts, i))
	}
	return "(" + strings.Join(from, " union all ") + ")"
}
