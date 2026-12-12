// Package transfer writes query results to files, and reads files to
// import: CSV, JSON (an array, or one object a line), SQL INSERT
// statements, Markdown tables and Parquet.
//
// Writers take the values database/sql returns, as raw as the driver
// gives them, never the grid's display text: nothing is cut, and control
// characters are kept (escaped as each format requires). Rows stream
// through: a writer never holds more than a batch.
package transfer

import (
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind is what a column holds, across the databases' type names.
type Kind int

const (
	Text Kind = iota
	Int
	Float
	Decimal // exact: kept as text so no digit is lost
	Bool
	Time
	Date
	Bytes
	JSON
)

// Column is a result column.
type Column struct {
	Name string
	Type string // the database's type name: INT8, VARCHAR, NUMERIC
	Kind Kind
}

// KindOf reads a database type name.
func KindOf(typ string) Kind {
	t := strings.ToUpper(strings.TrimSpace(typ))
	t = strings.TrimPrefix(t, "UNSIGNED ")
	if i := strings.IndexAny(t, "( "); i > 0 {
		t = t[:i]
	}
	switch t {
	case "INT2", "INT4", "INT8", "SMALLINT", "INTEGER", "INT", "BIGINT", "TINYINT", "MEDIUMINT", "SERIAL", "BIGSERIAL", "YEAR":
		return Int
	case "FLOAT4", "FLOAT8", "REAL", "FLOAT", "DOUBLE":
		return Float
	case "NUMERIC", "DECIMAL", "MONEY":
		return Decimal
	case "BOOL", "BOOLEAN":
		return Bool
	case "TIMESTAMP", "TIMESTAMPTZ", "DATETIME":
		return Time
	case "DATE":
		return Date
	case "BYTEA", "BLOB", "TINYBLOB", "MEDIUMBLOB", "LONGBLOB", "BINARY", "VARBINARY", "BIT", "GEOMETRY":
		return Bytes
	case "JSON", "JSONB":
		return JSON
	}
	return Text
}

// Columns makes columns from names and type names, renaming repeats
// (id, id_2) so each is a distinct key in JSON, SQL and Parquet.
func Columns(names, types []string) []Column {
	out := make([]Column, len(names))
	seen := map[string]int{}
	for i, n := range names {
		if n == "" {
			n = fmt.Sprintf("column_%d", i+1)
		}
		key := strings.ToLower(n)
		if c := seen[key]; c > 0 {
			seen[key] = c + 1
			n = fmt.Sprintf("%s_%d", n, c+1)
		} else {
			seen[key] = 1
		}
		t := ""
		if i < len(types) {
			t = types[i]
		}
		out[i] = Column{Name: n, Type: t, Kind: KindOf(t)}
	}
	return out
}

// Value normalizes what a driver returned for a column of kind k into
// one of: nil, int64, float64, bool, string, []byte, time.Time. MySQL's
// text protocol returns most values as bytes; this reads them back.
func Value(v any, k Kind) any {
	switch x := v.(type) {
	case nil:
		return nil
	case []byte:
		if k == Bytes {
			return x
		}
		if !utf8.Valid(x) {
			return x
		}
		return Value(string(x), k)
	case string:
		switch k {
		case Int:
			if n, err := strconv.ParseInt(x, 10, 64); err == nil {
				return n
			}
		case Float:
			if f, err := strconv.ParseFloat(x, 64); err == nil {
				return f
			}
		case Bool:
			switch strings.ToLower(x) {
			case "1", "t", "true":
				return true
			case "0", "f", "false":
				return false
			}
		case Time, Date:
			for _, layout := range []string{"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999-07:00", "2006-01-02"} {
				if t, err := time.Parse(layout, x); err == nil {
					return t
				}
			}
		}
		return x
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case int16:
		return int64(x)
	case int8:
		return int64(x)
	case uint64:
		if x <= 1<<63-1 {
			return int64(x)
		}
		return strconv.FormatUint(x, 10)
	case uint32:
		return int64(x)
	case float32:
		return float64(x)
	case int64, float64, bool, time.Time:
		return x
	}
	return fmt.Sprint(v)
}

// Writer writes a result to a file, a row at a time.
type Writer interface {
	Begin(cols []Column) error
	Row(vals []any) error // normalized values, as Value returns them
	End() error
}

// Format is a file format, chosen by extension.
type Format string

const (
	CSV      Format = "csv"
	JSONArr  Format = "json"
	JSONL    Format = "jsonl"
	SQL      Format = "sql"
	Markdown Format = "md"
	Parquet  Format = "parquet"
)

// FormatOf reads a file name's extension.
func FormatOf(path string) (Format, error) {
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(path), ".")) {
	case "csv":
		return CSV, nil
	case "tsv":
		return "tsv", nil
	case "json":
		return JSONArr, nil
	case "jsonl", "ndjson":
		return JSONL, nil
	case "sql":
		return SQL, nil
	case "md", "markdown":
		return Markdown, nil
	case "parquet":
		return Parquet, nil
	}
	return "", fmt.Errorf("%s: name the file .csv, .tsv, .json, .jsonl, .sql, .md or .parquet", filepath.Base(path))
}

// Options shape a writer.
type Options struct {
	Table   string // the table SQL inserts go into
	Dialect string // postgres, mysql or sqlite: how SQL quotes names and values
}

// New makes the writer for format f, writing to w.
func New(f Format, w io.Writer, o Options) (Writer, error) {
	switch f {
	case CSV:
		return newCSV(w, ','), nil
	case "tsv":
		return newCSV(w, '\t'), nil
	case JSONArr:
		return &jsonWriter{w: w, array: true}, nil
	case JSONL:
		return &jsonWriter{w: w}, nil
	case SQL:
		return &sqlWriter{w: w, table: o.Table, dialect: o.Dialect}, nil
	case Markdown:
		return &mdWriter{w: w}, nil
	case Parquet:
		return &parquetWriter{w: w}, nil
	}
	return nil, fmt.Errorf("no writer for %s", f)
}

// TextOf writes a normalized value as text: what CSV and Markdown hold.
func TextOf(v any, k Kind) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return `\x` + fmt.Sprintf("%x", x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case time.Time:
		if k == Date {
			return x.Format("2006-01-02")
		}
		// A time without a zone (timestamp, DATETIME) comes back in UTC;
		// one with a zone (timestamptz) in the session's.
		if x.Location() == time.UTC {
			return x.Format("2006-01-02 15:04:05.999999")
		}
		return x.Format("2006-01-02 15:04:05.999999-07:00")
	}
	return fmt.Sprint(v)
}
