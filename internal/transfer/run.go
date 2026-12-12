package transfer

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Querier runs a query: a *sql.DB or a *sql.Conn.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Export runs stmt and writes its rows to w as they arrive, calling
// progress now and then with the rows written. It returns how many.
func Export(ctx context.Context, q Querier, stmt string, w Writer, progress func(int64)) (int64, error) {
	rows, err := q.QueryContext(ctx, stmt)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cts, err := rows.ColumnTypes()
	if err != nil {
		return 0, err
	}
	if len(cts) == 0 {
		return 0, errors.New("the statement returns no rows to export")
	}
	names, types := make([]string, len(cts)), make([]string, len(cts))
	for i, c := range cts {
		names[i], types[i] = c.Name(), c.DatabaseTypeName()
	}
	cols := Columns(names, types)
	if err := w.Begin(cols); err != nil {
		return 0, err
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	norm := make([]any, len(cols))
	var n int64
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return n, err
		}
		for i, v := range vals {
			norm[i] = Value(v, cols[i].Kind)
		}
		if err := w.Row(norm); err != nil {
			return n, err
		}
		n++
		if progress != nil && n%1000 == 0 {
			progress(n)
		}
	}
	if err := rows.Err(); err != nil {
		return n, err
	}
	return n, w.End()
}

// Target is where Import writes.
type Target struct {
	Table   string   // as written in SQL: quoted and qualified as needed
	Columns []string // a table column for each of the file's, "" to skip it
	Types   []string // each table column's type, as Columns: a binary column reads \x hex text as bytes
	Dialect string   // postgres, mysql or sqlite
}

// batchRows is how many rows one INSERT carries: under every database's
// limit on parameters (SQLite's 32766 is the lowest), and at most 500.
func batchRows(cols int) int {
	return max(1, min(500, 30000/max(cols, 1)))
}

// Import reads every row of r into t, all in one transaction: either the
// whole file is in, or (on any error, or ctx cancelled) none of it. It
// returns the rows inserted.
func Import(ctx context.Context, db *sql.DB, t Target, r Reader, progress func(int64)) (int64, error) {
	var use []int
	var names []string
	var binary []bool
	for i, c := range t.Columns {
		if c != "" {
			use = append(use, i)
			names = append(names, QuoteName(c, t.Dialect))
			binary = append(binary, i < len(t.Types) && KindOf(t.Types[i]) == Bytes)
		}
	}
	if len(use) == 0 {
		return 0, errors.New("no column of the file matches a column of the table")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	per := batchRows(len(use))
	head := "INSERT INTO " + t.Table + " (" + strings.Join(names, ", ") + ") VALUES "
	stmts := map[int]*sql.Stmt{}
	var args []any
	rowsIn, n := 0, int64(0)
	flush := func() error {
		if rowsIn == 0 {
			return nil
		}
		st, ok := stmts[rowsIn]
		if !ok {
			var err error
			st, err = tx.PrepareContext(ctx, head+placeholders(rowsIn, len(use), t.Dialect))
			if err != nil {
				return err
			}
			stmts[rowsIn] = st
		}
		if _, err := st.ExecContext(ctx, args...); err != nil {
			return err
		}
		n += int64(rowsIn)
		rowsIn, args = 0, args[:0]
		if progress != nil {
			progress(n)
		}
		return nil
	}
	first := ""
	for {
		row, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		if rowsIn == 0 {
			first = r.Line()
		}
		for j, i := range use {
			v := arg(row[i])
			if binary[j] {
				v = unhex(v)
			}
			args = append(args, v)
		}
		rowsIn++
		if rowsIn == per {
			if err := flush(); err != nil {
				return 0, fmt.Errorf("rows from %s: %w", first, err)
			}
		}
	}
	if err := flush(); err != nil {
		return 0, fmt.Errorf("rows from %s: %w", first, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// arg makes a read value a driver argument.
func arg(v any) any {
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return i
		}
		return string(n)
	}
	return v
}

// unhex reads \x0aff text, as quarry writes bytes into CSV and JSON,
// back into bytes.
func unhex(v any) any {
	s, ok := v.(string)
	if !ok || !strings.HasPrefix(s, `\x`) {
		return v
	}
	b, err := hex.DecodeString(s[2:])
	if err != nil {
		return v
	}
	return b
}

func placeholders(rows, cols int, dialect string) string {
	var b strings.Builder
	p := 0
	for r := range rows {
		if r > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('(')
		for c := range cols {
			if c > 0 {
				b.WriteString(", ")
			}
			p++
			if dialect == "postgres" {
				b.WriteString("$" + strconv.Itoa(p))
			} else {
				b.WriteByte('?')
			}
		}
		b.WriteByte(')')
	}
	return b.String()
}

// Match pairs a file's columns with a table's, ignoring case: it returns
// a table column for each file column ("" for none) and the file columns
// left unmatched.
func Match(file, table []string) (cols []string, unmatched []string) {
	byLower := map[string]string{}
	for _, c := range table {
		byLower[strings.ToLower(c)] = c
	}
	cols = make([]string, len(file))
	used := map[string]bool{}
	for i, f := range file {
		if c, ok := byLower[strings.ToLower(strings.TrimSpace(f))]; ok && !used[c] {
			cols[i], used[c] = c, true
		} else {
			unmatched = append(unmatched, f)
		}
	}
	return cols, unmatched
}
