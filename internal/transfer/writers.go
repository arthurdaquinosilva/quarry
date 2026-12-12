package transfer

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/arthurdaquinosilva/quarry/internal/safe"
)

// csvWriter writes a header, then one line a row; NULL is an empty field.
type csvWriter struct {
	w    *csv.Writer
	cols []Column
	rec  []string
}

func newCSV(w io.Writer, comma rune) *csvWriter {
	c := csv.NewWriter(w)
	c.Comma = comma
	return &csvWriter{w: c}
}

func (c *csvWriter) Begin(cols []Column) error {
	c.cols, c.rec = cols, make([]string, len(cols))
	for i, col := range cols {
		c.rec[i] = col.Name
	}
	return c.w.Write(c.rec)
}

func (c *csvWriter) Row(vals []any) error {
	for i := range c.rec {
		c.rec[i] = TextOf(vals[i], c.cols[i].Kind)
	}
	return c.w.Write(c.rec)
}

func (c *csvWriter) End() error {
	c.w.Flush()
	return c.w.Error()
}

// jsonWriter writes objects keyed by column, in column order: an array,
// or one object a line.
type jsonWriter struct {
	w     io.Writer
	b     *bufio.Writer
	array bool
	cols  []Column
	keys  []string
	n     int
}

func (j *jsonWriter) Begin(cols []Column) error {
	j.b, j.cols = bufio.NewWriter(j.w), cols
	for _, c := range cols {
		j.keys = append(j.keys, quoteJSON(c.Name))
	}
	if j.array {
		j.b.WriteString("[")
	}
	return nil
}

func quoteJSON(s string) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// jsonValue writes a value as JSON: numbers as numbers (an exact decimal
// too, digit for digit), a json column as the JSON it holds, NaN and
// infinities, which JSON lacks, as strings.
func jsonValue(v any, k Kind) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return quoteJSON(strconv.FormatFloat(x, 'g', -1, 64))
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case time.Time:
		if k == Date {
			return quoteJSON(x.Format("2006-01-02"))
		}
		if x.Location() == time.UTC {
			return quoteJSON(x.Format("2006-01-02T15:04:05.999999999"))
		}
		return quoteJSON(x.Format(time.RFC3339Nano))
	case string:
		if k == Decimal && json.Valid([]byte(x)) && isNumber(x) {
			return x
		}
		if k == JSON && json.Valid([]byte(x)) {
			var b bytes.Buffer
			if json.Compact(&b, []byte(x)) == nil {
				return b.String()
			}
		}
		return quoteJSON(x)
	}
	return quoteJSON(TextOf(v, k))
}

func isNumber(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789+-.eE", r) {
			return false
		}
	}
	return true
}

func (j *jsonWriter) Row(vals []any) error {
	if j.array {
		if j.n > 0 {
			j.b.WriteString(",")
		}
		j.b.WriteString("\n  ")
	}
	j.n++
	j.b.WriteString("{")
	for i, k := range j.keys {
		if i > 0 {
			j.b.WriteString(", ")
		}
		j.b.WriteString(k)
		j.b.WriteString(": ")
		j.b.WriteString(jsonValue(vals[i], j.cols[i].Kind))
	}
	_, err := j.b.WriteString("}")
	if !j.array {
		_, err = j.b.WriteString("\n")
	}
	return err
}

func (j *jsonWriter) End() error {
	if j.array {
		if j.n > 0 {
			j.b.WriteString("\n")
		}
		j.b.WriteString("]\n")
	}
	return j.b.Flush()
}

// sqlWriter writes INSERT statements, a hundred rows each.
type sqlWriter struct {
	w       io.Writer
	b       *bufio.Writer
	table   string
	dialect string
	cols    []Column
	head    string
	n       int
}

// SQLBatch is how many rows one INSERT holds.
const SQLBatch = 100

// QuoteName quotes an identifier for a dialect.
func QuoteName(name, dialect string) string {
	if dialect == "mysql" {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// QuoteTable quotes a table name that may be schema-qualified, as
// schema.table (a dot inside a quoted name is kept).
func QuoteTable(name, dialect string) string {
	parts := splitQualified(name)
	for i, p := range parts {
		parts[i] = QuoteName(p, dialect)
	}
	return strings.Join(parts, ".")
}

// splitQualified splits schema.table, keeping a quoted part whole.
func splitQualified(s string) []string {
	var parts []string
	var cur strings.Builder
	quote := rune(0)
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '`'):
			quote = r
		case quote == 0 && r == '.':
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(parts, cur.String())
}

// Literal writes a value as a SQL literal for a dialect.
func Literal(v any, k Kind, dialect string) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			if dialect == "postgres" {
				return "'" + strconv.FormatFloat(x, 'g', -1, 64) + "'"
			}
			return "NULL"
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if dialect == "sqlite" {
			if x {
				return "1"
			}
			return "0"
		}
		return strings.ToUpper(strconv.FormatBool(x))
	case []byte:
		if dialect == "postgres" {
			return `'\x` + hex.EncodeToString(x) + "'"
		}
		return "X'" + hex.EncodeToString(x) + "'"
	case string:
		if k == Decimal && isNumber(x) {
			if _, err := strconv.ParseFloat(x, 64); err == nil {
				return x
			}
		}
		return quoteString(x, dialect)
	}
	return quoteString(TextOf(v, k), dialect)
}

func quoteString(s, dialect string) string {
	s = strings.ReplaceAll(s, "'", "''")
	if dialect == "mysql" {
		// MySQL reads a backslash as an escape unless told otherwise.
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, "\x00", `\0`)
	}
	return "'" + s + "'"
}

func (s *sqlWriter) Begin(cols []Column) error {
	s.b, s.cols = bufio.NewWriter(s.w), cols
	if s.table == "" {
		s.table = "result"
	}
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = QuoteName(c.Name, s.dialect)
	}
	s.head = "INSERT INTO " + QuoteTable(s.table, s.dialect) + " (" + strings.Join(names, ", ") + ") VALUES\n"
	return nil
}

func (s *sqlWriter) Row(vals []any) error {
	if s.n%SQLBatch == 0 {
		if s.n > 0 {
			s.b.WriteString(";\n")
		}
		s.b.WriteString(s.head)
	} else {
		s.b.WriteString(",\n")
	}
	s.n++
	s.b.WriteString("  (")
	for i, v := range vals {
		if i > 0 {
			s.b.WriteString(", ")
		}
		s.b.WriteString(Literal(v, s.cols[i].Kind, s.dialect))
	}
	_, err := s.b.WriteString(")")
	return err
}

func (s *sqlWriter) End() error {
	if s.n > 0 {
		s.b.WriteString(";\n")
	}
	return s.b.Flush()
}

// mdWriter writes a Markdown table, for pasting into notes and issues.
type mdWriter struct {
	b    *bufio.Writer
	w    io.Writer
	cols []Column
}

func mdCell(s string) string {
	s = strings.NewReplacer("\r\n", "<br>", "\n", "<br>", `\`, `\\`, "|", `\|`).Replace(s)
	return safe.Line(s)
}

func (m *mdWriter) Begin(cols []Column) error {
	m.b, m.cols = bufio.NewWriter(m.w), cols
	m.b.WriteString("|")
	for _, c := range cols {
		m.b.WriteString(" " + mdCell(c.Name) + " |")
	}
	m.b.WriteString("\n|")
	for _, c := range cols {
		if c.Kind == Int || c.Kind == Float || c.Kind == Decimal {
			m.b.WriteString(" ---: |")
		} else {
			m.b.WriteString(" --- |")
		}
	}
	_, err := m.b.WriteString("\n")
	return err
}

func (m *mdWriter) Row(vals []any) error {
	m.b.WriteString("|")
	for i, v := range vals {
		text := TextOf(v, m.cols[i].Kind)
		if v == nil {
			text = "NULL"
		}
		m.b.WriteString(" " + mdCell(text) + " |")
	}
	_, err := m.b.WriteString("\n")
	return err
}

func (m *mdWriter) End() error { return m.b.Flush() }

// parquetWriter writes a Parquet file, every column optional, compressed
// with zstd: integers as INT64, floats as DOUBLE, times as microsecond
// timestamps, dates as DATE, bytes as BYTE_ARRAY, the rest (exact
// decimals included) as UTF-8 strings.
type parquetWriter struct {
	w    io.Writer
	pw   *parquet.GenericWriter[any]
	cols []Column
	leaf []int // the schema's leaf index for each column: a Group orders by name
	row  parquet.Row
}

func parquetNode(k Kind) parquet.Node {
	switch k {
	case Int:
		return parquet.Int(64)
	case Float:
		return parquet.Leaf(parquet.DoubleType)
	case Bool:
		return parquet.Leaf(parquet.BooleanType)
	case Time:
		return parquet.Timestamp(parquet.Microsecond)
	case Date:
		return parquet.Date()
	case Bytes:
		return parquet.Leaf(parquet.ByteArrayType)
	case JSON:
		return parquet.JSON()
	}
	return parquet.String()
}

func (p *parquetWriter) Begin(cols []Column) error {
	p.cols = cols
	group := orderedGroup{Group: parquet.Group{}}
	for _, c := range cols {
		group.Group[c.Name] = parquet.Optional(parquetNode(c.Kind))
		group.order = append(group.order, c.Name)
	}
	schema := parquet.NewSchema("result", group)
	at := map[string]int{}
	for i, f := range schema.Fields() {
		at[f.Name()] = i
	}
	p.leaf = make([]int, len(cols))
	for i, c := range cols {
		p.leaf[i] = at[c.Name]
	}
	p.pw = parquet.NewGenericWriter[any](p.w, schema, parquet.Compression(&parquet.Zstd))
	p.row = make(parquet.Row, len(cols))
	return nil
}

// orderedGroup is a Parquet group that keeps its columns in the result's
// order: the library's Group is a map, and sorts them by name.
type orderedGroup struct {
	parquet.Group
	order []string
}

func (g orderedGroup) Fields() []parquet.Field {
	out := make([]parquet.Field, len(g.order))
	for i, name := range g.order {
		out[i] = &namedField{Node: g.Group[name], name: name}
	}
	return out
}

func (g orderedGroup) String() string { return "result" }

type namedField struct {
	parquet.Node
	name string
}

func (f *namedField) Name() string { return f.name }

func (f *namedField) Value(base reflect.Value) reflect.Value {
	return base.MapIndex(reflect.ValueOf(f.name))
}

// epochDay is 1970-01-01, from which DATE counts days.
var epochDay = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)

func (p *parquetWriter) value(v any, c Column) (parquet.Value, error) {
	bad := func() (parquet.Value, error) {
		return parquet.Value{}, fmt.Errorf("column %s (%s): %q does not fit its Parquet type", c.Name, c.Type, TextOf(v, c.Kind))
	}
	if v == nil {
		return parquet.NullValue(), nil
	}
	switch c.Kind {
	case Int:
		if x, ok := v.(int64); ok {
			return parquet.Int64Value(x), nil
		}
		return bad()
	case Float:
		switch x := v.(type) {
		case float64:
			return parquet.DoubleValue(x), nil
		case int64:
			return parquet.DoubleValue(float64(x)), nil
		}
		return bad()
	case Bool:
		if x, ok := v.(bool); ok {
			return parquet.BooleanValue(x), nil
		}
		return bad()
	case Time:
		if x, ok := v.(time.Time); ok {
			return parquet.Int64Value(x.UnixMicro()), nil
		}
		return bad()
	case Date:
		if x, ok := v.(time.Time); ok {
			d := time.Date(x.Year(), x.Month(), x.Day(), 0, 0, 0, 0, time.UTC)
			return parquet.Int32Value(int32(d.Sub(epochDay).Hours() / 24)), nil
		}
		return bad()
	case Bytes:
		if x, ok := v.([]byte); ok {
			return byteArray(x), nil
		}
	}
	return byteArray([]byte(TextOf(v, c.Kind))), nil
}

// byteArray makes a byte array value; an empty one points somewhere, as
// the library takes a nil pointer for NULL.
func byteArray(b []byte) parquet.Value {
	if len(b) == 0 {
		b = make([]byte, 0, 1)
	}
	return parquet.ByteArrayValue(b)
}

func (p *parquetWriter) Row(vals []any) error {
	row := make(parquet.Row, len(vals))
	for i, v := range vals {
		pv, err := p.value(v, p.cols[i])
		if err != nil {
			return err
		}
		def := 1
		if v == nil {
			def = 0
		}
		row[p.leaf[i]] = pv.Level(0, def, p.leaf[i])
	}
	_, err := p.pw.WriteRows([]parquet.Row{row})
	return err
}

func (p *parquetWriter) End() error { return p.pw.Close() }
