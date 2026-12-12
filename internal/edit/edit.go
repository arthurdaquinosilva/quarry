// Package edit turns changes made in the result grid into statements, and
// applies them in one transaction.
//
// A row is found by its primary key, never by its position or its other
// values. Before a row is changed it is read again and locked (FOR UPDATE
// in PostgreSQL and MySQL; SQLite's write transaction locks the whole
// database), and every value about to be replaced is compared with the
// value it had when it was edited: if someone changed it in between, the
// whole transaction is rolled back rather than overwrite their change (a
// "lost update").
package edit

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/transfer"
)

// Table is the table changed.
type Table struct {
	SQL     string   // its name as written in SQL: quoted and qualified as needed
	Name    string   // its name, for messages
	Key     []string // the primary key's columns
	KeyType []string // their types
	Dialect string   // postgres, mysql or sqlite
}

// Change is what happens to one row: some of its columns set, or the
// row deleted.
type Change struct {
	Key    []any     // the key's values, as the database gave them
	Delete bool      // delete the row; Cols are ignored
	Cols   []string  // the columns set, in order
	Types  []string  // their types
	New    []*string // their new values as typed; nil is NULL
	Old    []any     // their values when edited, as the database gave them
}

// Stmt is a statement to run, with its arguments, and the same statement
// with the values written in, to show before it runs.
type Stmt struct {
	SQL  string
	Args []any
	Show string
}

func (t Table) quote(name string) string { return transfer.QuoteName(name, t.Dialect) }

// Param is the i-th placeholder, from 1.
func (t Table) Param(i int) string {
	if t.Dialect == "postgres" {
		return "$" + strconv.Itoa(i)
	}
	return "?"
}

// where matches the row by its key, placeholders from n+1.
func (t Table) where(c Change, n int) (sql, show string, args []any) {
	var parts, shown []string
	for i, k := range t.Key {
		parts = append(parts, t.quote(k)+" = "+t.Param(n+i+1))
		typ := ""
		if i < len(t.KeyType) {
			typ = t.KeyType[i]
		}
		kind := transfer.KindOf(typ)
		shown = append(shown, t.quote(k)+" = "+transfer.Literal(transfer.Value(c.Key[i], kind), kind, t.Dialect))
		args = append(args, c.Key[i])
	}
	return " WHERE " + strings.Join(parts, " AND "), " WHERE " + strings.Join(shown, " AND "), args
}

// Show writes a typed value as a literal of its column's type.
func Show(v *string, typ, dialect string) string {
	if v == nil {
		return "NULL"
	}
	kind := transfer.KindOf(typ)
	switch kind {
	case transfer.Int, transfer.Float, transfer.Decimal:
		if _, err := strconv.ParseFloat(strings.TrimSpace(*v), 64); err == nil {
			return strings.TrimSpace(*v)
		}
	case transfer.Bool:
		switch strings.ToLower(strings.TrimSpace(*v)) {
		case "true", "t", "1", "yes", "on":
			return transfer.Literal(true, kind, dialect)
		case "false", "f", "0", "no", "off":
			return transfer.Literal(false, kind, dialect)
		}
	}
	return transfer.Literal(*v, transfer.Text, dialect)
}

// Write is the statement that makes the change.
func (t Table) Write(c Change) Stmt {
	if c.Delete {
		w, ws, args := t.where(c, 0)
		head := "DELETE FROM " + t.SQL
		return Stmt{SQL: head + w, Args: args, Show: head + ws}
	}
	var sets, shown []string
	var args []any
	for i, col := range c.Cols {
		sets = append(sets, t.quote(col)+" = "+t.Param(i+1))
		shown = append(shown, t.quote(col)+" = "+Show(c.New[i], c.Types[i], t.Dialect))
		if c.New[i] == nil {
			args = append(args, nil)
		} else {
			args = append(args, arg(*c.New[i], c.Types[i]))
		}
	}
	w, ws, wargs := t.where(c, len(c.Cols))
	head := "UPDATE " + t.SQL + " SET "
	return Stmt{SQL: head + strings.Join(sets, ", ") + w, Args: append(args, wargs...),
		Show: head + strings.Join(shown, ", ") + ws}
}

// arg is a typed value as an argument: a boolean column takes the words
// people type for one, which not every database reads from text.
func arg(v, typ string) any {
	if transfer.KindOf(typ) == transfer.Bool {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "t", "1", "yes", "on":
			return true
		case "false", "f", "0", "no", "off":
			return false
		}
	}
	return v
}

// Lock is the statement that reads the row again, locked until the
// transaction ends: its key columns, then the columns about to change.
func (t Table) Lock(c Change) Stmt {
	var cols []string
	for _, k := range t.Key {
		cols = append(cols, t.quote(k))
	}
	if !c.Delete {
		for _, col := range c.Cols {
			cols = append(cols, t.quote(col))
		}
	}
	w, ws, args := t.where(c, 0)
	head := "SELECT " + strings.Join(cols, ", ") + " FROM " + t.SQL
	tail := ""
	if t.Dialect != "sqlite" {
		tail = " FOR UPDATE"
	}
	return Stmt{SQL: head + w + tail, Args: args, Show: head + ws + tail}
}

// rowName names a row by its key, for messages: orders id=42.
func (t Table) rowName(c Change) string {
	var parts []string
	for i, k := range t.Key {
		typ := ""
		if i < len(t.KeyType) {
			typ = t.KeyType[i]
		}
		kind := transfer.KindOf(typ)
		parts = append(parts, k+"="+transfer.TextOf(transfer.Value(c.Key[i], kind), kind))
	}
	return t.Name + " " + strings.Join(parts, ", ")
}

// same reports whether two values a database gave for a column are equal,
// compared as text after normalizing them by the column's type.
func same(a, b any, typ string) bool {
	kind := transfer.KindOf(typ)
	va, vb := transfer.Value(a, kind), transfer.Value(b, kind)
	if (va == nil) != (vb == nil) {
		return false
	}
	return transfer.TextOf(va, kind) == transfer.TextOf(vb, kind)
}

// Apply makes every change in tx, checking each row first: it must still
// exist, once, with the values it had when edited. The first change that
// fails returns its error; the caller rolls tx back.
func Apply(ctx context.Context, tx *sql.Tx, t Table, changes []Change) error {
	for _, c := range changes {
		if err := t.apply(ctx, tx, c); err != nil {
			return err
		}
	}
	return nil
}

func (t Table) apply(ctx context.Context, tx *sql.Tx, c Change) error {
	lock := t.Lock(c)
	rows, err := tx.QueryContext(ctx, lock.SQL, lock.Args...)
	if err != nil {
		return fmt.Errorf("%s: %w", t.rowName(c), err)
	}
	n := len(t.Key)
	if !c.Delete {
		n += len(c.Cols)
	}
	vals, ptrs := make([]any, n), make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	found := 0
	for rows.Next() {
		found++
		if err := rows.Scan(ptrs...); err != nil {
			rows.Close()
			return err
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	switch {
	case found == 0:
		return fmt.Errorf("%s is gone: someone deleted it or changed its key since you edited it", t.rowName(c))
	case found > 1:
		return fmt.Errorf("%s matches %d rows: its key is not unique", t.rowName(c), found)
	}
	if !c.Delete {
		for i, col := range c.Cols {
			now := vals[len(t.Key)+i]
			if !same(now, c.Old[i], c.Types[i]) {
				kind := transfer.KindOf(c.Types[i])
				return fmt.Errorf("%s: %s changed since you edited it (it was %s, it is now %s); nothing was applied, so their change is kept",
					t.rowName(c), col, shown(c.Old[i], kind), shown(now, kind))
			}
		}
	}
	w := t.Write(c)
	res, err := tx.ExecContext(ctx, w.SQL, w.Args...)
	if err != nil {
		return fmt.Errorf("%s: %w", t.rowName(c), err)
	}
	// MySQL counts rows changed, not found: setting a value to what it is
	// counts 0. The row was found and locked above either way.
	if affected, err := res.RowsAffected(); err == nil && affected > 1 {
		return fmt.Errorf("%s: %d rows changed, not one", t.rowName(c), affected)
	}
	return nil
}

func shown(v any, kind transfer.Kind) string {
	v = transfer.Value(v, kind)
	if v == nil {
		return "NULL"
	}
	s := transfer.TextOf(v, kind)
	if len(s) > 40 {
		s = s[:40] + "…"
	}
	return strconv.Quote(s)
}
