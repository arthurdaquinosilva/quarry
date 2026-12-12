package transfer

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/format"
)

// Reader reads rows from a file to import.
type Reader interface {
	// Columns are the file's column names, in order.
	Columns() []string
	// Next returns the next row: nil (NULL), string, json.Number, bool,
	// int64, float64, []byte or time.Time; io.EOF after the last.
	Next() ([]any, error)
	// Line says where the last row came from, for errors: "line 12".
	Line() string
	Close() error
}

// MaxFieldBytes is the largest value a reader accepts: a file is hostile
// input, and one 2 GB "field" should fail, not exhaust memory.
const MaxFieldBytes = 64 << 20

// Open opens a file to import, by its extension.
func Open(path string) (Reader, error) {
	f, err := FormatOf(path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	var r Reader
	switch f {
	case CSV:
		r, err = NewCSVReader(file, ',')
	case "tsv":
		r, err = NewCSVReader(file, '\t')
	case JSONArr, JSONL:
		r, err = NewJSONReader(file)
	case Parquet:
		r, err = NewParquetReader(file)
	default:
		err = fmt.Errorf("%s files cannot be imported here: open an .sql file in the editor and run it as a script (alt+r)", f)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return r, nil
}

// csvReader reads a header line, then rows; an empty field is NULL.
type csvReader struct {
	c    *csv.Reader
	f    io.Closer
	cols []string
}

// NewCSVReader reads CSV (or TSV) with a header line.
func NewCSVReader(r io.ReadCloser, comma rune) (Reader, error) {
	br := bufio.NewReader(r)
	// Skip a byte order mark, which spreadsheets like to write.
	if b, _ := br.Peek(3); bytes.Equal(b, []byte{0xef, 0xbb, 0xbf}) {
		br.Discard(3)
	}
	c := csv.NewReader(br)
	c.Comma = comma
	c.ReuseRecord = false
	head, err := c.Read()
	if err == io.EOF {
		return nil, errors.New("the file is empty: it needs a header line naming the columns")
	}
	if err != nil {
		return nil, err
	}
	for i := range head {
		head[i] = strings.TrimSpace(head[i])
	}
	return &csvReader{c: c, f: r, cols: head}, nil
}

func (r *csvReader) Columns() []string { return r.cols }

func (r *csvReader) Next() ([]any, error) {
	rec, err := r.c.Read()
	if err != nil {
		return nil, err
	}
	if len(rec) != len(r.cols) {
		return nil, fmt.Errorf("%s has %d fields, the header %d", r.Line(), len(rec), len(r.cols))
	}
	out := make([]any, len(rec))
	for i, v := range rec {
		if len(v) > MaxFieldBytes {
			return nil, fmt.Errorf("%s: a field over %d MB", r.Line(), MaxFieldBytes>>20)
		}
		if v != "" {
			out[i] = v
		}
	}
	return out, nil
}

func (r *csvReader) Line() string {
	line, _ := r.c.FieldPos(0)
	return fmt.Sprintf("line %d", line)
}

func (r *csvReader) Close() error { return r.f.Close() }

// jsonReader reads an array of objects, or one object a line. Its
// columns are the first object's keys; a later object may leave some out
// (NULL), but not bring new ones.
type jsonReader struct {
	d     *json.Decoder
	f     io.Closer
	array bool
	cols  []string
	at    map[string]int
	first []any
	n     int
}

// NewJSONReader reads JSON objects.
func NewJSONReader(r io.ReadCloser) (Reader, error) {
	br := bufio.NewReader(r)
	d := json.NewDecoder(br)
	d.UseNumber()
	j := &jsonReader{d: d, f: r}
	tok, err := d.Token()
	if err == io.EOF {
		return nil, errors.New("the file is empty")
	}
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('['):
		j.array = true
		if !d.More() {
			return nil, errors.New("the array is empty: there is nothing to import")
		}
		if tok, err = d.Token(); err != nil {
			return nil, err
		}
	}
	if tok != json.Delim('{') {
		return nil, errors.New("expected objects: [{...}, {...}] or one {...} a line")
	}
	keys, vals, err := j.object()
	if err != nil {
		return nil, err
	}
	j.cols, j.at = keys, map[string]int{}
	for i, k := range keys {
		j.at[k] = i
	}
	j.first = vals
	return j, nil
}

// object reads an object's members after its opening brace, in order.
func (j *jsonReader) object() ([]string, []any, error) {
	var keys []string
	var vals []any
	seen := map[string]bool{}
	for j.d.More() {
		tok, err := j.d.Token()
		if err != nil {
			return nil, nil, err
		}
		key, _ := tok.(string)
		var raw json.RawMessage
		if err := j.d.Decode(&raw); err != nil {
			return nil, nil, err
		}
		if len(raw) > MaxFieldBytes {
			return nil, nil, fmt.Errorf("object %d: a value over %d MB", j.n+1, MaxFieldBytes>>20)
		}
		if seen[key] {
			return nil, nil, fmt.Errorf("object %d has %q twice", j.n+1, key)
		}
		seen[key] = true
		keys = append(keys, key)
		vals = append(vals, jsonScalar(raw))
	}
	if _, err := j.d.Token(); err != nil { // the closing brace
		return nil, nil, err
	}
	j.n++
	return keys, vals, nil
}

// jsonScalar reads a member: a nested object or array stays JSON text,
// for a json column.
func jsonScalar(raw json.RawMessage) any {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	switch raw[0] {
	case 'n':
		return nil
	case 't':
		return true
	case 'f':
		return false
	case '"':
		var s string
		json.Unmarshal(raw, &s)
		return s
	case '{', '[':
		return string(raw)
	}
	return json.Number(raw)
}

func (j *jsonReader) Columns() []string { return j.cols }

func (j *jsonReader) Next() ([]any, error) {
	if j.first != nil {
		row := j.first
		j.first = nil
		return row, nil
	}
	if j.array && !j.d.More() {
		return nil, io.EOF
	}
	tok, err := j.d.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('{') {
		return nil, fmt.Errorf("object %d: expected an object, found %v", j.n+1, tok)
	}
	keys, vals, err := j.object()
	if err != nil {
		return nil, err
	}
	row := make([]any, len(j.cols))
	for i, k := range keys {
		at, ok := j.at[k]
		if !ok {
			return nil, fmt.Errorf("object %d has %q, which the first object lacks: the first object names the columns", j.n, k)
		}
		row[at] = vals[i]
	}
	return row, nil
}

func (j *jsonReader) Line() string { return fmt.Sprintf("object %d", j.n) }

func (j *jsonReader) Close() error { return j.f.Close() }

// parquetReader reads a Parquet file's flat columns.
type parquetReader struct {
	f    io.Closer
	r    *parquet.GenericReader[any]
	cols []string
	kind []func(parquet.Value) any
	opt  []bool // optional: a definition level of 0 is NULL
	buf  []parquet.Row
	n    int64
}

// NewParquetReader reads a Parquet file of flat columns.
func NewParquetReader(f *os.File) (Reader, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return newParquetReader(f, f, st.Size())
}

// errBroken is what a panic in the Parquet library becomes: a file is
// hostile input, and a malformed one must fail the import, not quarry.
func broken(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("the Parquet file is malformed: %v", r)
	}
}

func newParquetReader(f io.ReaderAt, c io.Closer, size int64) (_ Reader, err error) {
	defer broken(&err)
	pf, err := parquet.OpenFile(f, size)
	if err != nil {
		return nil, fmt.Errorf("not a Parquet file: %w", err)
	}
	p := &parquetReader{f: c, r: parquet.NewGenericReader[any](pf), buf: make([]parquet.Row, 1)}
	for _, fld := range pf.Schema().Fields() {
		if !fld.Leaf() || fld.Repeated() {
			return nil, fmt.Errorf("column %s is nested or repeated: only flat columns can be imported", fld.Name())
		}
		p.cols = append(p.cols, fld.Name())
		p.kind = append(p.kind, parquetValue(fld.Type()))
		p.opt = append(p.opt, fld.Optional())
	}
	return p, nil
}

// parquetValue reads a leaf's values by its physical and logical type.
func parquetValue(t parquet.Type) func(parquet.Value) any {
	var logical any
	if lt := t.LogicalType(); lt != nil {
		logical = lt.Value
	}
	switch t.Kind() {
	case parquet.Boolean:
		return func(v parquet.Value) any { return v.Boolean() }
	case parquet.Int32:
		if _, ok := logical.(*format.DateType); ok {
			return func(v parquet.Value) any { return epochDay.AddDate(0, 0, int(v.Int32())) }
		}
		return func(v parquet.Value) any { return int64(v.Int32()) }
	case parquet.Int64:
		if ts, ok := logical.(*format.TimestampType); ok {
			unit := time.Microsecond
			if d, ok := ts.Unit.Value.(interface{ Duration() time.Duration }); ok {
				unit = d.Duration()
			}
			return func(v parquet.Value) any {
				return time.Unix(0, 0).Add(time.Duration(v.Int64()) * unit).UTC()
			}
		}
		return func(v parquet.Value) any { return v.Int64() }
	case parquet.Float:
		return func(v parquet.Value) any { return float64(v.Float()) }
	case parquet.Double:
		return func(v parquet.Value) any { return v.Double() }
	case parquet.ByteArray, parquet.FixedLenByteArray:
		switch logical.(type) {
		case *format.StringType, *format.JsonType, *format.EnumType:
			return func(v parquet.Value) any { return string(v.ByteArray()) }
		}
		return func(v parquet.Value) any { return append([]byte{}, v.ByteArray()...) }
	}
	return func(v parquet.Value) any { return v.String() }
}

func (p *parquetReader) Columns() []string { return p.cols }

func (p *parquetReader) Next() (_ []any, err error) {
	defer broken(&err)
	p.buf[0] = p.buf[0][:0]
	n, err := p.r.ReadRows(p.buf)
	if n == 0 {
		if err == nil {
			err = io.EOF
		}
		return nil, err
	}
	p.n++
	out := make([]any, len(p.cols))
	for _, v := range p.buf[0] {
		c := v.Column()
		// The definition level says NULL: IsNull also holds for an empty
		// byte array, which is a value.
		if c < 0 || c >= len(out) || (p.opt[c] && v.DefinitionLevel() == 0) {
			continue
		}
		out[c] = p.kind[c](v)
	}
	return out, nil
}

func (p *parquetReader) Line() string { return fmt.Sprintf("row %d", p.n) }

func (p *parquetReader) Close() error { return p.f.Close() }
