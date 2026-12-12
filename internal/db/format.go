package db

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/spill"
)

// Format turns a value from a driver into the text quarry shows, made
// safe to draw: newlines become ↵ and control characters stand-ins.
func Format(v any) spill.Cell {
	switch v := v.(type) {
	case nil:
		return spill.Cell{Null: true}
	case []byte:
		if utf8.Valid(v) {
			return spill.Cell{Text: safe.Line(string(v))}
		}
		return spill.Cell{Text: Hex(v)}
	case string:
		return spill.Cell{Text: safe.Line(v)}
	case int64:
		return spill.Cell{Text: strconv.FormatInt(v, 10)}
	case float64:
		return spill.Cell{Text: strconv.FormatFloat(v, 'g', -1, 64)}
	case float32:
		return spill.Cell{Text: strconv.FormatFloat(float64(v), 'g', -1, 32)}
	case bool:
		return spill.Cell{Text: strconv.FormatBool(v)}
	case time.Time:
		return spill.Cell{Text: Time(v)}
	}
	return spill.Cell{Text: safe.Line(fmt.Sprint(v))}
}

// Hex shows binary data as PostgreSQL does, \x0a1b…, cut after 64 bytes.
func Hex(b []byte) string {
	const max = 64
	if len(b) <= max {
		return `\x` + hex.EncodeToString(b)
	}
	return fmt.Sprintf(`\x%s… (%d bytes)`, hex.EncodeToString(b[:max]), len(b))
}

// Time shows a date as a date, and a time without the parts it lacks.
func Time(t time.Time) string {
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0 && t.Location() == time.UTC {
		return t.Format("2006-01-02")
	}
	s := t.Format("2006-01-02 15:04:05.999999")
	if t.Location() != time.UTC { // a time with a zone: timestamptz
		s += t.Format(" -07:00")
	}
	return s
}

// ErrorPosition is where in the statement PostgreSQL says an error is, in
// characters counted from 1, or 0 when it does not say.
func ErrorPosition(err error) int {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return int(pe.Position)
	}
	return 0
}

// ErrorHint is the hint or detail a server gave with an error, or "".
func ErrorHint(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return safe.Line(strings.TrimSpace(pe.Hint + " " + pe.Detail))
	}
	return ""
}
