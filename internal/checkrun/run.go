package checkrun

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/measure"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Result is what became of a statement: one of Report, Skipped or Err.
type Result struct {
	Item
	Report  *check.Report
	Skipped string // why it was not judged
	Err     error  // why it could not be
	Fails   bool   // risky or slow enough to fail the run
	// Measured is how long it took, when that was asked for; Unmeasured
	// says why it was not run.
	Measured   *measure.Result
	Unmeasured string
	TooSlow    bool // a run usually took longer than Options.MaxTime
}

// Options say how to judge.
type Options struct {
	FailOn  check.Level // Warn or Bad
	Params  map[string]string
	Timeout time.Duration // for each statement; 30 s when zero
	Measure bool          // run the statements that read, for their times
	MaxTime time.Duration // the longest a call may usually take; any when zero
	Bounds  measure.Options
}

// Run judges items. The database only plans each, unless Options.Measure
// asks to run those that read.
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
			var stmt string
			if stmt, r.Err = it.bind(d.Dialect, o.Params); r.Err != nil {
				break
			}
			r.Report, r.Err = one(ctx, s, cat, d.Dialect, stmt, o)
			if r.Err == nil && o.Measure {
				r.time(ctx, s, cat, d.Dialect, stmt, o)
			}
			if db.IsConnLost(r.Err) {
				return out, fmt.Errorf("the connection was lost: %w", r.Err)
			}
		}
		r.Fails = r.Report != nil && (r.Report.Verdict >= o.FailOn || r.TooSlow) && it.Allow == ""
		out = append(out, r)
	}
	return out, nil
}

func one(ctx context.Context, s *db.Session, cat *db.Catalog, d sqltext.Dialect, stmt string, o Options) (*check.Report, error) {
	c, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	r, err := check.Run(c, s, cat, d, stmt)
	if err != nil && errors.Is(c.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("no plan after %s: is another session holding a lock on the table?", o.Timeout)
	}
	return r, err
}

// time runs a statement that reads for its times. One that cannot be
// run is an error only when there is a limit it was to be held to.
func (r *Result) time(ctx context.Context, s *db.Session, cat *db.Catalog, d sqltext.Dialect, stmt string, o Options) {
	if r.Report.Write != "" {
		r.Unmeasured = "it writes"
		return
	}
	m, err := measure.Run(ctx, s, cat, d, stmt, o.Bounds)
	if err != nil {
		r.Unmeasured = err.Error()
		if o.MaxTime > 0 || db.IsConnLost(err) {
			r.Err = fmt.Errorf("not measured: %w", err)
		}
		return
	}
	r.Measured = m
	if w := m.Worst(); o.MaxTime > 0 {
		r.TooSlow = w.TimedOut || w.Median() > o.MaxTime
	}
}

// Count is a run in numbers.
type Count struct {
	Good, Risky, Bad, Slow, Allowed, Skipped, Errors, Fails int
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
		case r.Report.Verdict < check.Warn && r.TooSlow && r.Allow == "":
			c.Slow++
		case r.Report.Verdict < check.Warn && !r.TooSlow:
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
func (c Count) Judged() int { return c.Good + c.Risky + c.Bad + c.Slow + c.Allowed }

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
