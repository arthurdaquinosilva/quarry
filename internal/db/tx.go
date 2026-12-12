package db

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Tx runs fn in a transaction and commits it, or rolls it back when fn
// fails. In SQLite it runs on the session's own connection: a result the
// tab is still reading holds a read lock that would lock a second
// connection's writes out, but not its own. Elsewhere it takes a
// connection of its own, so the tab's session (and any transaction the
// user opened in it) is left alone.
func (s *Session) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	var tx *sql.Tx
	var err error
	if s.db.Dialect == sqltext.SQLite {
		tx, err = s.c.BeginTx(ctx, nil)
	} else {
		tx, err = s.db.pool.BeginTx(ctx, nil)
	}
	if err != nil {
		return s.db.scrub(err)
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return s.db.scrub(err)
	}
	return s.db.scrub(tx.Commit())
}

// Row reads one row: query must match exactly one, or it says how many
// did. Values are as the driver gives them.
func (d *DB) Row(ctx context.Context, query string, args ...any) ([]any, error) {
	rows, err := d.pool.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, d.scrub(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	n := 0
	var out []any
	for rows.Next() {
		n++
		if n == 1 {
			if err := rows.Scan(ptrs...); err != nil {
				return nil, err
			}
			out = append([]any(nil), vals...)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, d.scrub(err)
	}
	if n != 1 {
		return nil, fmt.Errorf("%d rows match", n)
	}
	return out, nil
}
