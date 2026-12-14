package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// ColumnValues lists values a column holds, to complete a string with:
// PostgreSQL's enum labels in their order, else the most common values
// from its statistics, else the most common among the rows, counted in at
// most a second so a big table cannot hold the editor up. prefix narrows
// them; nothing comes back when nothing is cheap to find.
func (d *DB) ColumnValues(ctx context.Context, t *Table, column, prefix string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if d.Dialect == sqltext.Postgres {
		if vs, err := d.pgValues(ctx, t, column); err == nil && len(vs) > 0 {
			return vs, nil
		}
	}
	name := d.Quote(t.Name)
	if t.Schema != "" && d.Dialect != sqltext.SQLite {
		name = d.Quote(t.Schema) + "." + name
	}
	c := d.Quote(column)
	hint := ""
	if d.Dialect == sqltext.MySQL {
		hint = "/*+ MAX_EXECUTION_TIME(1000) */ "
	}
	q := fmt.Sprintf("SELECT %s%s FROM %s WHERE %s IS NOT NULL", hint, c, name, c)
	args := []any{}
	if prefix != "" {
		q += fmt.Sprintf(" AND %s LIKE %s", c, d.placeholder(1))
		args = append(args, escapeLike(prefix)+"%")
	}
	q += fmt.Sprintf(" GROUP BY %s ORDER BY count(*) DESC LIMIT 30", c)
	rows, err := d.pool.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, d.scrub(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			return nil, d.scrub(err)
		}
		out = append(out, v.String)
	}
	return out, d.scrub(rows.Err())
}

func (d *DB) pgValues(ctx context.Context, t *Table, column string) ([]string, error) {
	rel := d.Quote(t.Schema) + "." + d.Quote(t.Name)
	rows, err := d.pool.QueryContext(ctx, `SELECT e.enumlabel FROM pg_attribute a JOIN pg_enum e ON e.enumtypid = a.atttypid
		WHERE a.attrelid = $1::regclass AND a.attname = $2 ORDER BY e.enumsortorder`, rel, column)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var v string
		if rows.Scan(&v) == nil {
			out = append(out, v)
		}
	}
	rows.Close()
	if len(out) > 0 {
		return out, nil
	}
	var mcv sql.NullString
	err = d.pool.QueryRowContext(ctx, `SELECT most_common_vals::text FROM pg_stats
		WHERE schemaname = $1 AND tablename = $2 AND attname = $3`, t.Schema, t.Name, column).Scan(&mcv)
	if err != nil || !mcv.Valid {
		return nil, err
	}
	return pgArray(mcv.String), nil
}

// pgArray reads a text array's literal: {a,"b c","d\"e"}.
func pgArray(s string) []string {
	s = strings.TrimSuffix(strings.TrimPrefix(s, "{"), "}")
	var out []string
	var cur strings.Builder
	quoted, esc, started := false, false, false
	for _, r := range s {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && quoted:
			esc = true
		case r == '"':
			quoted, started = !quoted, true
		case r == ',' && !quoted:
			out = append(out, cur.String())
			cur.Reset()
			started = false
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if started || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func (d *DB) placeholder(n int) string {
	if d.Dialect == sqltext.Postgres {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}
