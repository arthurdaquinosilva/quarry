package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/spill"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Session is one connection kept for an editor tab, so that what one
// statement sets up (a transaction, SET search_path, a temporary table)
// is there for the next, as in psql.
type Session struct {
	db   *DB
	c    *sql.Conn
	id   int64 // the server's id for the connection: pg_backend_pid(), CONNECTION_ID()
	mu   sync.Mutex
	stop context.CancelFunc // cancels the running statement's context
	cur  *Result
	inTx bool // MySQL and SQLite: a transaction was begun and not ended
}

// Session opens a session.
func (d *DB) Session(ctx context.Context) (*Session, error) {
	c, err := d.pool.Conn(ctx)
	if err != nil {
		return nil, d.scrub(err)
	}
	s := &Session{db: d, c: c}
	switch d.Dialect {
	case sqltext.Postgres:
		err = c.QueryRowContext(ctx, "select pg_backend_pid()").Scan(&s.id)
	case sqltext.MySQL:
		err = c.QueryRowContext(ctx, "select connection_id()").Scan(&s.id)
	}
	if err != nil {
		c.Close()
		return nil, d.scrub(err)
	}
	return s, nil
}

// ID is the server's id for the session's connection, as the Activity
// view shows it; 0 for SQLite.
func (s *Session) ID() int64 { return s.id }

// Close ends the session, closing any result still open.
func (s *Session) Close() error {
	s.mu.Lock()
	r := s.cur
	s.mu.Unlock()
	if r != nil {
		r.Close()
	}
	return s.c.Close()
}

// Cancel asks the server to stop the statement running in the session,
// as psql's ctrl+c does: pg_cancel_backend in PostgreSQL, KILL QUERY in
// MySQL, from another connection, so the session itself survives. SQLite
// runs in-process and is interrupted directly.
func (s *Session) Cancel(ctx context.Context) error {
	var err error
	switch s.db.Dialect {
	case sqltext.Postgres:
		_, err = s.db.pool.ExecContext(ctx, "select pg_cancel_backend($1)", s.id)
	case sqltext.MySQL:
		_, err = s.db.pool.ExecContext(ctx, fmt.Sprintf("kill query %d", s.id))
	default:
		s.mu.Lock()
		if s.stop != nil {
			s.stop()
		}
		s.mu.Unlock()
	}
	return s.db.scrub(err)
}

// Field is a column of a result.
type Field struct {
	Name    string
	Type    string // the database's name for its type: INT8, VARCHAR…
	Numeric bool   // right-aligned
}

// Result is what a statement gave: rows that arrive as they are asked
// for, or a count of rows changed.
type Result struct {
	Stmt    string
	Info    sqltext.Info
	Columns []Field
	Started time.Time

	sess    *Session
	rows    *sql.Rows
	store   *spill.Store
	changed chan struct{} // gets a value when rows arrive or the result ends

	mu       sync.Mutex
	want     int // rows asked for; the fetcher stops there until asked for more
	wake     chan struct{}
	done     bool
	err      error
	affected int64
	execed   bool // an exec: affected is the result
	took     time.Duration
	first    time.Duration // time to the first row, or to the end
	paused   time.Duration // time to the rows first asked for, when the rest wait
	closed   bool          // Close was called: the rows are freed
	stopping bool          // Stop or Close was called: no more rows will be read
	cut      bool          // stopped before the rows ended: there were more
	exited   chan struct{} // closed when the fetcher has closed the rows and returned
}

// FirstBatch is how many rows a query fetches before it is asked for
// more.
const FirstBatch = 1000

// memBudget is how much of a result stays in memory before it spills.
const memBudget = 16 << 20

// Run runs one statement. A statement that returns rows starts fetching
// them in the background; the caller waits on Changed and reads them with
// Len and Row, and asks for more with Want. Running another statement in
// the session closes this one's result.
func (s *Session) Run(ctx context.Context, stmt string) (*Result, error) {
	s.mu.Lock()
	prev := s.cur
	s.mu.Unlock()
	if prev != nil {
		prev.Close()
	}
	info := sqltext.Classify(stmt, s.db.Dialect)
	if s.db.ReadOnly && info.Writes {
		return nil, fmt.Errorf("read-only connection: %s changes the database", strings.ToUpper(info.Verb))
	}
	ctx, stop := context.WithCancel(ctx)
	r := &Result{Stmt: stmt, Info: info, Started: time.Now(), sess: s, changed: make(chan struct{}, 1),
		wake: make(chan struct{}, 1), want: FirstBatch}
	s.mu.Lock()
	s.stop, s.cur = stop, r
	s.mu.Unlock()

	if !info.Returns {
		res, err := s.c.ExecContext(ctx, stmt)
		stop()
		r.took = time.Since(r.Started)
		r.first, r.done, r.execed = r.took, true, true
		if err != nil {
			return nil, s.db.scrub(err)
		}
		s.follow(info, stmt)
		r.affected, _ = res.RowsAffected()
		return r, nil
	}
	rows, err := s.c.QueryContext(ctx, stmt)
	if err != nil {
		stop()
		return nil, s.db.scrub(err)
	}
	r.first = time.Since(r.Started)
	types, err := rows.ColumnTypes()
	if err != nil {
		rows.Close()
		stop()
		return nil, s.db.scrub(err)
	}
	for _, t := range types {
		r.Columns = append(r.Columns, Field{Name: t.Name(), Type: t.DatabaseTypeName(), Numeric: numeric(t)})
	}
	r.rows = rows
	r.exited = make(chan struct{})
	r.store = spill.New(memBudget, s.db.tempDir)
	go r.fetch(stop)
	return r, nil
}

// fetch reads rows into the store until it has as many as were asked for,
// then waits to be asked for more, until the rows end or the result is
// closed. It alone touches rows, and closes them before the statement's
// context is cancelled: cancelling it first would make pgx drop the
// connection, and with it the session.
func (r *Result) fetch(stop context.CancelFunc) {
	defer close(r.exited)
	defer stop()
	n := len(r.Columns)
	vals := make([]any, n)
	ptrs := make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	end := func(err error) {
		r.rows.Close()
		r.finish(err)
	}
	lastNote := time.Now()
	for {
		r.mu.Lock()
		for !r.stopping && r.store.Len() >= r.want && r.want >= 0 {
			if r.paused == 0 {
				r.paused = time.Since(r.Started)
			}
			r.mu.Unlock()
			r.notify()
			<-r.wake
			r.mu.Lock()
		}
		stopping := r.stopping
		r.mu.Unlock()
		if stopping {
			r.mu.Lock()
			r.cut = true
			r.mu.Unlock()
			end(nil)
			return
		}
		if !r.rows.Next() {
			end(r.rows.Err())
			return
		}
		if err := r.rows.Scan(ptrs...); err != nil {
			end(err)
			return
		}
		row := make([]spill.Cell, n)
		for i, v := range vals {
			row[i] = Format(v)
		}
		if err := r.store.Append(row); err != nil {
			end(err)
			return
		}
		if time.Since(lastNote) > 100*time.Millisecond {
			lastNote = time.Now()
			r.notify()
		}
	}
}

func (r *Result) finish(err error) {
	r.mu.Lock()
	r.done, r.took = true, time.Since(r.Started)
	if err != nil && r.stopping {
		r.cut = true // the cancel Stop sent, not a failure
	} else if err != nil {
		r.err = r.sess.db.scrub(err)
		if errors.Is(err, context.Canceled) {
			r.err = errors.New("cancelled")
		}
	}
	r.mu.Unlock()
	r.notify()
}

func (r *Result) notify() {
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

// Changed gets a value when rows have arrived or the result has ended
// since it was last read.
func (r *Result) Changed() <-chan struct{} { return r.changed }

// Ended is closed once no more rows will come: all arrived, the
// statement failed, or the result was closed. It is nil for an exec.
func (r *Result) Ended() <-chan struct{} { return r.exited }

// Want asks for at least n rows to be fetched; -1 asks for all of them.
func (r *Result) Want(n int) {
	r.mu.Lock()
	grow := r.want >= 0 && (n < 0 || n > r.want)
	if grow {
		r.want = n
	}
	r.mu.Unlock()
	if grow {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

// Len is the number of rows fetched so far.
func (r *Result) Len() int {
	if r.store == nil {
		return 0
	}
	return r.store.Len()
}

// Row returns row i, which must be below Len.
func (r *Result) Row(i int) ([]spill.Cell, error) { return r.store.Row(i) }

// Done reports whether every row has arrived (or the statement failed).
func (r *Result) Done() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.done
}

// Fetching reports whether rows are being read now, rather than waiting
// to be asked for more.
func (r *Result) Fetching() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.done && !r.stopping && (r.want < 0 || r.store.Len() < r.want)
}

// Err is why the statement failed while its rows were read, if it did.
func (r *Result) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// Affected is how many rows an exec changed, and whether the statement
// was an exec at all.
func (r *Result) Affected() (int64, bool) { return r.affected, r.execed }

// Took is how long the statement ran in all when done; while rows wait
// to be asked for, how long the ones asked for first took; before then,
// how long it has run.
func (r *Result) Took() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.done:
		return r.took
	case r.paused > 0:
		// The rows asked for came, and the rest wait: the clock would
		// otherwise count the time spent reading them.
		return r.paused
	}
	return time.Since(r.Started)
}

// Spilled is how many bytes of rows went to the temporary file.
func (r *Result) Spilled() int64 {
	if r.store == nil {
		return 0
	}
	return r.store.Spilled()
}

// Stopped reports whether the result was stopped before its rows ended:
// there were more than Len.
func (r *Result) Stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cut
}

// Stop ends fetching and keeps the rows that came. When rows remain on
// the server it cancels the statement first, as closing them would
// otherwise read every remaining one to drain the connection.
func (r *Result) Stop() {
	r.mu.Lock()
	first := !r.stopping
	r.stopping = true
	pending := first && !r.done && r.rows != nil
	r.mu.Unlock()
	if pending {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = r.sess.Cancel(ctx)
		cancel()
	}
	if r.exited != nil {
		select {
		case r.wake <- struct{}{}:
		default:
		}
		<-r.exited
	}
}

// Close stops fetching and frees the rows.
func (r *Result) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.mu.Unlock()
	r.Stop()
	if r.store != nil {
		r.store.Close()
	}
	r.sess.mu.Lock()
	if r.sess.cur == r {
		r.sess.cur = nil
	}
	r.sess.mu.Unlock()
}

func numeric(t *sql.ColumnType) bool {
	switch n := strings.ToUpper(t.DatabaseTypeName()); {
	case strings.Contains(n, "INT"), strings.Contains(n, "NUMERIC"), strings.Contains(n, "DECIMAL"),
		strings.Contains(n, "FLOAT"), strings.Contains(n, "DOUBLE"), strings.Contains(n, "REAL"),
		n == "MONEY", n == "OID":
		return !strings.Contains(n, "INTERVAL") && !strings.Contains(n, "POINT")
	}
	return false
}
