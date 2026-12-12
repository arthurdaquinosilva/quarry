package db

import (
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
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
	if err != nil && strings.Contains(err.Error(), "SQLITE_BUSY") {
		return "Another connection holds a lock on the file: a result still being read in another tab (ctrl+c " +
			"there stops it), an open transaction, or another program. In SQLite's default rollback-journal mode an " +
			"unfinished read blocks writers; in WAL mode (pragma journal_mode = wal) readers and a writer proceed together."
	}
	return ""
}

// IsConnLost reports whether err means the connection itself is gone (the
// server ended it, the network dropped it), rather than the statement
// failing: the session must be opened again, and whatever transaction it
// held is lost.
func IsConnLost(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, mysql.ErrInvalidConn) || errors.Is(err, net.ErrClosed) || errors.Is(err, sql.ErrConnDone) {
		return true
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		// 57P01 admin_shutdown (pg_terminate_backend), 57P02 crash, 57P03
		// cannot connect now, and class 08: connection exceptions.
		return pe.Code == "57P01" || pe.Code == "57P02" || pe.Code == "57P03" || strings.HasPrefix(pe.Code, "08")
	}
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return me.Number == 1053 || me.Number == 2006 || me.Number == 2013 // shutdown, gone away, lost
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"conn closed", "connection reset", "broken pipe", "unexpected eof", "bad connection", "invalid connection"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// IsAuthError reports whether err means the server refused the user or
// password, so asking for the password again may help.
func IsAuthError(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code == "28P01" || pe.Code == "28000"
	}
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return me.Number == 1045
	}
	msg := strings.ToLower(fmt.Sprint(err))
	return strings.Contains(msg, "password authentication failed") || strings.Contains(msg, "access denied") ||
		strings.Contains(msg, "no password supplied") || strings.Contains(msg, "using password: no")
}
