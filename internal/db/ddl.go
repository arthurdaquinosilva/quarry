package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// DDL returns the statements that would create t: the server's own words
// where it keeps them (SQLite's schema, MySQL's SHOW CREATE), and for
// PostgreSQL, which keeps none, statements built from the catalog with
// pg_get_constraintdef and pg_get_indexdef. The text is safe to draw.
func (d *DB) DDL(ctx context.Context, t *Table) (string, error) {
	var out string
	var err error
	switch d.Dialect {
	case sqltext.SQLite:
		out, err = d.liteDDL(ctx, t)
	case sqltext.MySQL:
		out, err = d.myDDL(ctx, t)
	default:
		out, err = d.pgDDL(ctx, t)
	}
	if err != nil {
		return "", d.scrub(err)
	}
	return safe.Text(out), nil
}

func (d *DB) liteDDL(ctx context.Context, t *Table) (string, error) {
	var parts []string
	var s string
	err := each(ctx, d.pool, `select sql from sqlite_schema where tbl_name = ? and sql is not null
		order by type = 'table' desc, type = 'view' desc, name`, []any{t.Name},
		func() error { parts = append(parts, strings.TrimSpace(s)+";"); return nil }, &s)
	return strings.Join(parts, "\n\n"), err
}

func (d *DB) myDDL(ctx context.Context, t *Table) (string, error) {
	what := "table"
	if t.IsView() {
		what = "view"
	}
	rows, err := d.pool.QueryContext(ctx, fmt.Sprintf("show create %s %s.%s", what, d.Quote(t.Schema), d.Quote(t.Name)))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	if !rows.Next() {
		return "", fmt.Errorf("no definition for %s", t.Name)
	}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return "", err
	}
	return vals[1].String + ";", rows.Err()
}

func (d *DB) pgDDL(ctx context.Context, t *Table) (string, error) {
	name := d.Quote(t.Schema) + "." + d.Quote(t.Name)
	oid := `(select c.oid from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = $1 and c.relname = $2)`
	if t.Kind == "view" || t.Kind == "materialized view" {
		var def string
		if err := d.pool.QueryRowContext(ctx, `select pg_get_viewdef(`+oid+`, true)`, t.Schema, t.Name).Scan(&def); err != nil {
			return "", err
		}
		return fmt.Sprintf("create %s %s as\n%s", t.Kind, name, strings.TrimRight(def, "\n")), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "create table %s (\n", name)
	var lines []string
	for _, c := range t.Columns {
		l := "    " + d.Quote(c.Name) + " " + c.Type
		if !c.Nullable {
			l += " not null"
		}
		if c.Default != "" {
			l += " default " + c.Default
		}
		lines = append(lines, l)
	}
	var cname, cdef string
	err := each(ctx, d.pool, `select conname, pg_get_constraintdef(oid, true) from pg_constraint where conrelid = `+oid+`
		order by case contype when 'p' then 0 when 'u' then 1 when 'f' then 2 else 3 end, conname`, []any{t.Schema, t.Name},
		func() error { lines = append(lines, "    constraint "+d.Quote(cname)+" "+cdef); return nil }, &cname, &cdef)
	if err != nil {
		return "", err
	}
	b.WriteString(strings.Join(lines, ",\n"))
	b.WriteString("\n);")
	err = each(ctx, d.pool, `select pg_get_indexdef(i.indexrelid) from pg_index i
		where i.indrelid = `+oid+` and not exists (select 1 from pg_constraint c where c.conindid = i.indexrelid)
		order by 1`, []any{t.Schema, t.Name},
		func() error { b.WriteString("\n\n" + cdef + ";"); return nil }, &cdef)
	if err != nil {
		return "", err
	}
	if t.Comment != "" {
		fmt.Fprintf(&b, "\n\ncomment on table %s is '%s';", name, strings.ReplaceAll(t.Comment, "'", "''"))
	}
	return b.String(), nil
}
