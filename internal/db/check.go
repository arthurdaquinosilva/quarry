package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// CheckFacts is what the database says about a statement that has not
// run: package check judges it.
type CheckFacts struct {
	Plan *plan.Plan // the plan it would use now, estimates only
	// Alt answers "could an index serve it?". For PostgreSQL it is the
	// plan with sequential scans discouraged, so a table too small today
	// for the planner to bother with an index still shows whether one
	// fits. For MySQL it is the classic EXPLAIN, whose possible_keys say
	// the same. Nil when the database cannot tell.
	Alt *plan.Plan
	// Rows is how many rows each table holds: the catalog's estimate, or
	// a count, up to CountLimit, where that is small or unknown.
	Rows map[*Table]int64
	// Unanalyzed are the tables PostgreSQL has no statistics for: its
	// estimates about them are guesses.
	Unanalyzed []*Table
	Triggers   []string // the target's triggers that the write fires
}

// CountLimit is where counting a table's rows stops.
const CountLimit = 1_000_000

// Checkable says whether a statement can be checked: one whose plan
// EXPLAIN shows.
func Checkable(info sqltext.Info) bool {
	switch info.Verb {
	case "SELECT", "WITH", "VALUES", "TABLE":
		return true
	}
	return Previewable(info)
}

// CheckFacts asks the database how it would run stmt, without running it.
// tables are those it names, and target the one it writes, if any.
func (s *Session) CheckFacts(ctx context.Context, stmt string, tables []*Table, target *Table) (*CheckFacts, error) {
	info := sqltext.Classify(stmt, s.db.Dialect)
	if !Checkable(info) {
		return nil, fmt.Errorf("%s cannot be checked: only SELECT, INSERT, UPDATE, DELETE and MERGE have a plan to judge", info.Verb)
	}
	s.mu.Lock()
	prev := s.cur
	s.mu.Unlock()
	if prev != nil {
		prev.Close()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.stop = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.stop = nil
		s.mu.Unlock()
	}()
	f := &CheckFacts{Rows: map[*Table]int64{}}
	var err error
	switch s.db.Dialect {
	case sqltext.Postgres:
		err = s.pgCheckPlans(ctx, stmt, f)
	case sqltext.MySQL:
		if f.Plan, err = s.explainMySQL(ctx, stmt, false); err == nil {
			// Best effort: without it, the report only knows less.
			if done, err := s.mayPlanWrite(ctx, stmt); err == nil {
				f.Alt, _ = s.explainMySQLTable(ctx, stmt)
				done()
			}
		}
	default:
		if f.Plan, err = s.explainSQLite(ctx, stmt); errors.Is(err, plan.ErrNoSteps) {
			f.Plan, err = &plan.Plan{Source: "SQLite EXPLAIN QUERY PLAN"}, nil
		}
	}
	if err != nil {
		return nil, s.db.scrub(err)
	}
	if target != nil && !containsTable(tables, target) {
		tables = append(append([]*Table(nil), tables...), target)
	}
	for _, t := range tables {
		if _, done := f.Rows[t]; done || t.IsView() {
			continue
		}
		f.Rows[t] = t.Rows
		if t.Rows < 1000 {
			if n, ok := s.db.countUpTo(ctx, t); ok {
				f.Rows[t] = n
			}
		}
		// Never analyzed: -1, or before PostgreSQL 14, 0 though it has rows.
		if s.db.Dialect == sqltext.Postgres && (t.Kind == "table" || t.Kind == "materialized view") && (t.Rows < 0 || t.Rows == 0 && f.Rows[t] > 0) {
			f.Unanalyzed = append(f.Unanalyzed, t)
		}
	}
	if target != nil {
		f.Triggers = s.db.triggersOn(ctx, target, sqltext.WriteVerb(stmt, s.db.Dialect))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f, nil
}

func containsTable(ts []*Table, t *Table) bool {
	for _, x := range ts {
		if x == t {
			return true
		}
	}
	return false
}

// pgCheckPlans plans stmt twice, as it is and with sequential scans
// discouraged, in a transaction (or savepoint) rolled back, so the setting
// does not outlive it and an error does not spoil the user's transaction.
func (s *Session) pgCheckPlans(ctx context.Context, stmt string, f *CheckFacts) error {
	state := s.TxState()
	if state == TxFailed {
		return errors.New("the transaction failed: roll it back before running more")
	}
	open, undo := "BEGIN", []string{"ROLLBACK"}
	if state == TxOpen {
		open, undo = "SAVEPOINT quarry_check", []string{"ROLLBACK TO SAVEPOINT quarry_check", "RELEASE SAVEPOINT quarry_check"}
	}
	if _, err := s.c.ExecContext(ctx, open); err != nil {
		return err
	}
	defer func() {
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, q := range undo {
			s.c.ExecContext(bg, q)
		}
	}()
	explain := func() (*plan.Plan, error) {
		var out string
		if err := s.c.QueryRowContext(ctx, "explain (verbose, format json) "+stmt).Scan(&out); err != nil {
			return nil, err
		}
		return plan.FromPostgres([]byte(out))
	}
	var err error
	if f.Plan, err = explain(); err != nil {
		return err
	}
	if _, err := s.c.ExecContext(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
		return err
	}
	f.Alt, err = explain()
	return err
}

// countUpTo counts t's rows, stopping at CountLimit, or after two seconds.
func (d *DB) countUpTo(ctx context.Context, t *Table) (int64, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	name := d.Quote(t.Name)
	if t.Schema != "" && d.Dialect != sqltext.SQLite {
		name = d.Quote(t.Schema) + "." + name
	}
	var n int64
	err := d.pool.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM (SELECT 1 AS one FROM %s LIMIT %d) quarry_count", name, CountLimit)).Scan(&n)
	return n, err == nil
}

// triggersOn names t's triggers that verb fires; none when they cannot be
// read.
func (d *DB) triggersOn(ctx context.Context, t *Table, verb string) []string {
	var out []string
	var name string
	add := func() error { out = append(out, name); return nil }
	switch d.Dialect {
	case sqltext.Postgres:
		bit := map[string]int{"INSERT": 4, "DELETE": 8, "UPDATE": 16, "MERGE": 4 | 8 | 16}[verb]
		each(ctx, d.pool, `select t.tgname from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace
			where not t.tgisinternal and t.tgenabled <> 'D' and n.nspname = $1 and c.relname = $2 and t.tgtype & $3 <> 0 order by 1`,
			[]any{t.Schema, t.Name, bit}, add, &name)
	case sqltext.MySQL:
		each(ctx, d.pool, `select trigger_name from information_schema.triggers
			where event_object_schema = ? and event_object_table = ? and (event_manipulation = ? or ? = 'REPLACE' and event_manipulation in ('INSERT', 'DELETE')) order by 1`,
			[]any{t.Schema, t.Name, verb, verb}, add, &name)
	default:
		var def string
		each(ctx, d.pool, `select name, coalesce(sql, '') from sqlite_master where type = 'trigger' and tbl_name = ? collate nocase order by 1`, []any{t.Name},
			func() error {
				if i := strings.Index(strings.ToUpper(def), " BEGIN"); i > 0 {
					def = def[:i]
				}
				if sqltext.HasWord(def, verb, d.Dialect) {
					out = append(out, name)
				}
				return nil
			}, &name, &def)
	}
	return out
}
