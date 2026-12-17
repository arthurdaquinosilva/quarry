package checkrun

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Result is what became of a statement: one of Report, Skipped or Err.
type Result struct {
	Item
	Report  *check.Report
	Skipped string // why it was not judged
	Err     error  // why it could not be
	Fails   bool   // risky enough to fail the run
}

// Options say how to judge.
type Options struct {
	FailOn  check.Level // Warn or Bad
	Params  map[string]string
	Timeout time.Duration // for each statement; 30 s when zero
}

// Run judges items. It runs none of them: the database only plans each.
func Run(ctx context.Context, d *db.DB, items []Item, o Options) ([]Result, error) {
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	cat, err := d.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	s, err := d.Session(ctx)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var out []Result
	for _, it := range items {
		r := Result{Item: it, Err: it.Err}
		info := sqltext.Classify(it.Stmt, d.Dialect)
		switch {
		case r.Err != nil:
		case !db.Checkable(info):
			verb := info.Verb
			if verb == "" {
				verb = "the statement"
			}
			r.Skipped = verb + " has no plan to judge"
		default:
			r.Report, r.Err = one(ctx, s, cat, d.Dialect, it, o)
			if db.IsConnLost(r.Err) {
				return out, fmt.Errorf("the connection was lost: %w", r.Err)
			}
		}
		r.Fails = r.Report != nil && r.Report.Verdict >= o.FailOn && it.Allow == ""
		out = append(out, r)
	}
	return out, nil
}

func one(ctx context.Context, s *db.Session, cat *db.Catalog, d sqltext.Dialect, it Item, o Options) (*check.Report, error) {
	stmt, err := it.bind(d, o.Params)
	if err != nil {
		return nil, err
	}
	c, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	r, err := check.Run(c, s, cat, d, stmt)
	if err != nil && errors.Is(c.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("no plan after %s: is another session holding a lock on the table?", o.Timeout)
	}
	return r, err
}

// Count is a run in numbers.
type Count struct {
	Good, Risky, Bad, Allowed, Skipped, Errors, Fails int
}

// Tally counts results.
func Tally(rs []Result) (c Count) {
	for _, r := range rs {
		switch {
		case r.Err != nil:
			c.Errors++
			continue
		case r.Report == nil:
			c.Skipped++
			continue
		}
		if r.Fails {
			c.Fails++
		}
		switch {
		case r.Report.Verdict < check.Warn:
			c.Good++
		case r.Allow != "":
			c.Allowed++
		case r.Report.Verdict == check.Bad:
			c.Bad++
		default:
			c.Risky++
		}
	}
	return c
}

// Judged is how many statements got a verdict.
func (c Count) Judged() int { return c.Good + c.Risky + c.Bad + c.Allowed }

// Exit codes: a statement that could not be checked is not a pass.
const (
	ExitOK    = 0
	ExitRisky = 1
	ExitError = 2
)

// Exit is the run's exit code.
func (c Count) Exit() int {
	switch {
	case c.Errors > 0 || c.Judged() == 0:
		return ExitError
	case c.Fails > 0:
		return ExitRisky
	}
	return ExitOK
}
