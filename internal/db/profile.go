package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// ColumnProfile describes the values of one column of a query's result.
type ColumnProfile struct {
	Rows, Nulls int64
	Distinct    int64  // -1 when the type cannot be compared (json)
	Min, Max    string // "" when the type has no order (json)
	Common      []Count
	Lengths     *[3]int64 // shortest, average and longest text, for text columns
}

// Count is a value and how many rows hold it.
type Count struct {
	Value string
	Null  bool
	N     int64
}

// ProfileColumn reads what column of query's result holds, from the whole
// result, in a read-only transaction of its own: query must only read.
func (d *DB) ProfileColumn(ctx context.Context, query, column string) (*ColumnProfile, error) {
	query = strings.TrimRight(strings.TrimSpace(query), ";")
	if info := sqltext.Classify(query, d.Dialect); info.Writes || info.Verb == "" {
		return nil, fmt.Errorf("only a statement that reads can be profiled: %s would run again", info.Verb)
	}
	opts := &sql.TxOptions{ReadOnly: d.Dialect != sqltext.SQLite}
	tx, err := d.pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, d.scrub(err)
	}
	defer tx.Rollback()
	c, from := d.Quote(column), "("+query+") quarry_profile"
	p := &ColumnProfile{Distinct: -1}
	if err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*), count(%s) FROM %s", c, from)).
		Scan(&p.Rows, &p.Nulls); err != nil {
		return nil, d.scrub(err)
	}
	p.Nulls = p.Rows - p.Nulls // count(c) counted the values
	// Each of the rest may not apply to the column's type: json has no
	// order, and a savepoint keeps PostgreSQL's transaction usable.
	try := func(q string, scan func(*sql.Rows) error) {
		if _, err := tx.ExecContext(ctx, "SAVEPOINT quarry_profile"); err != nil {
			return
		}
		rows, err := tx.QueryContext(ctx, q)
		if err == nil {
			for rows.Next() {
				if scan(rows) != nil {
					break
				}
			}
			err = rows.Err()
			rows.Close()
		}
		if err != nil {
			tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT quarry_profile")
		}
		tx.ExecContext(ctx, "RELEASE SAVEPOINT quarry_profile")
	}
	try(fmt.Sprintf("SELECT count(DISTINCT %s) FROM %s", c, from), func(r *sql.Rows) error { return r.Scan(&p.Distinct) })
	try(fmt.Sprintf("SELECT min(%s), max(%s) FROM %s", c, c, from), func(r *sql.Rows) error {
		var lo, hi sql.NullString
		err := r.Scan(&lo, &hi)
		p.Min, p.Max = lo.String, hi.String
		return err
	})
	try(fmt.Sprintf("SELECT %s, count(*) FROM %s GROUP BY %s ORDER BY 2 DESC LIMIT 8", c, from, c), func(r *sql.Rows) error {
		var v sql.NullString
		var n int64
		if err := r.Scan(&v, &n); err != nil {
			return err
		}
		p.Common = append(p.Common, Count{Value: v.String, Null: !v.Valid, N: n})
		return nil
	})
	length := "length"
	if d.Dialect == sqltext.MySQL {
		length = "char_length"
	}
	try(fmt.Sprintf("SELECT min(%[1]s(%[2]s)), avg(%[1]s(%[2]s)), max(%[1]s(%[2]s)) FROM %[3]s", length, c, from), func(r *sql.Rows) error {
		var lo, hi sql.NullInt64
		var avg sql.NullFloat64
		if err := r.Scan(&lo, &avg, &hi); err != nil {
			return err
		}
		if lo.Valid {
			p.Lengths = &[3]int64{lo.Int64, int64(avg.Float64 + 0.5), hi.Int64}
		}
		return nil
	})
	return p, nil
}
