package db

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Explain shows how the database runs stmt, in the session, so that the
// session's search_path, temporary tables and open transaction apply.
//
// A statement that only reads is run, as EXPLAIN ANALYZE, for real times
// and row counts. One that writes is not, since ANALYZE would carry the
// write out: its plan has the planner's estimates only.
func (s *Session) Explain(ctx context.Context, stmt string) (*plan.Plan, error) {
	info := sqltext.Classify(stmt, s.db.Dialect)
	if info.Verb == "EXPLAIN" {
		return nil, errors.New("this is an EXPLAIN already: ctrl+r runs it; alt+e explains the statement itself")
	}
	analyze := !info.Writes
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
	var p *plan.Plan
	var err error
	switch s.db.Dialect {
	case sqltext.Postgres:
		p, err = s.explainPostgres(ctx, stmt, analyze)
	case sqltext.MySQL:
		p, err = s.explainMySQL(ctx, stmt, analyze)
	default:
		p, err = s.explainSQLite(ctx, stmt)
	}
	if err != nil {
		return nil, s.db.scrub(err)
	}
	return p, nil
}

func (s *Session) explainPostgres(ctx context.Context, stmt string, analyze bool) (*plan.Plan, error) {
	q := "explain (format json) " + stmt
	if analyze {
		q = "explain (analyze, buffers, format json) " + stmt
	}
	var out string
	if err := s.c.QueryRowContext(ctx, q).Scan(&out); err != nil {
		return nil, err
	}
	return plan.FromPostgres([]byte(out))
}

func (s *Session) explainMySQL(ctx context.Context, stmt string, analyze bool) (*plan.Plan, error) {
	if !analyze {
		done, err := s.mayPlanWrite(ctx, stmt)
		if err != nil {
			return nil, err
		}
		defer done()
	}
	tree := func(q string) (*plan.Plan, error) {
		rows, err := s.c.QueryContext(ctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var text strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return nil, err
			}
			text.WriteString(line + "\n")
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if strings.Contains(text.String(), "<not executable") { // an UPDATE or DELETE of one table
			return nil, errors.New("the tree format does not show this statement")
		}
		return plan.FromMySQLTree(text.String())
	}
	if analyze {
		p, err := tree("explain analyze " + stmt)
		if err == nil || ctx.Err() != nil {
			return p, err
		}
		// Before 8.0.18, and on MariaDB, there is no EXPLAIN ANALYZE.
	}
	if p, err := tree("explain format=tree " + stmt); err == nil {
		return p, nil
	} else if ctx.Err() != nil {
		return nil, err
	}
	// The tree cannot show some statements (UPDATE, DELETE in 8.4, all of
	// them on MariaDB): the classic table can.
	return s.explainMySQLTable(ctx, stmt)
}

// mayPlanWrite lets a read-only MySQL session plan a statement that writes,
// which the server refuses even to EXPLAIN: in a transaction of its own
// that may write, rolled back by done. Only EXPLAIN may run in it. In the
// user's own transaction, which starting another would commit, it does
// nothing.
func (s *Session) mayPlanWrite(ctx context.Context, stmt string) (done func(), err error) {
	if !s.db.ReadOnly || !sqltext.Classify(stmt, s.db.Dialect).Writes || s.TxState() != TxNone {
		return func() {}, nil
	}
	if _, err := s.c.ExecContext(ctx, "START TRANSACTION READ WRITE"); err != nil {
		return nil, err
	}
	return func() {
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.c.ExecContext(bg, "ROLLBACK")
	}, nil
}

func (s *Session) explainMySQLTable(ctx context.Context, stmt string) (*plan.Plan, error) {
	rows, err := s.c.QueryContext(ctx, "explain "+stmt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var table [][]string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			row[i] = Format(v).Text
			if v == nil {
				row[i] = "NULL"
			}
		}
		table = append(table, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return plan.FromMySQLTable(cols, table)
}

func (s *Session) explainSQLite(ctx context.Context, stmt string) (*plan.Plan, error) {
	rows, err := s.c.QueryContext(ctx, "explain query plan "+stmt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []plan.SQLiteRow
	for rows.Next() {
		var r plan.SQLiteRow
		var notused any
		if err := rows.Scan(&r.ID, &r.Parent, &notused, &r.Detail); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return plan.FromSQLite(out)
}
