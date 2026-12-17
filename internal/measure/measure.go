// Package measure runs a statement that reads for real, a few times with
// a common and a rare value from the data, and says what its time means
// for an app that calls it.
package measure

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Case is the statement with one set of values, and how it ran.
type Case struct {
	Kind     string   // "as written", "common" or "rare"
	Same     string   // for "as written": "common" or "rare" when its values are that too
	Values   []string // of Result.Columns; none when nothing was varied
	Share    float64  // the share of the table's rows with them; -1 when unknown
	Stmt     string
	Took     []time.Duration // in the order they ran
	Rows     int64
	Read     float64 // rows read to answer, where the database says; else -1
	Plan     *plan.Plan
	TimedOut bool

	trip time.Duration
}

// Median is the middle run: what a call usually takes.
func (c Case) Median() time.Duration {
	if len(c.Took) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(c.Took))
	return s[len(s)/2]
}

// Slowest is the longest run.
func (c Case) Slowest() time.Duration {
	if len(c.Took) == 0 {
		return 0
	}
	return slices.Max(c.Took)
}

// noise is the time on the server under which runs cannot be told apart.
const noise = 100 * time.Microsecond

// Server is the part of Median spent on the server: without the trip
// there and back, and never less than noise.
func (c Case) Server() time.Duration { return max(noise, c.Median()-c.trip) }

// PerCore is how many calls a second one processor core can answer, when
// it does nothing else; 0 when not known.
func (c Case) PerCore() float64 {
	if len(c.Took) == 0 {
		return 0
	}
	return float64(time.Second) / float64(c.Server()) / c.processes()
}

// processes is how many processes the plan ran in at once, each keeping
// a core busy (PostgreSQL's parallel workers, and their leader).
func (c Case) processes() float64 {
	n := 1.0
	if c.Plan != nil {
		for _, x := range c.Plan.Nodes {
			if x.Parallel && x.Loops >= 2 && (n == 1 || x.Loops < n) {
				n = x.Loops
			}
		}
	}
	return n
}

// Rate is PerCore to show: "420", or "10,000+" for one too quick to tell.
func (c Case) Rate() string {
	if len(c.Took) == 0 {
		return ""
	}
	s := Number(c.PerCore())
	if c.Server() == noise {
		s += "+"
	}
	return s
}

// Cores is how many cores rate calls a second keep busy.
func (c Case) Cores(rate float64) float64 { return rate * c.Server().Seconds() * c.processes() }

// Name is what the case goes by.
func (c Case) Name() string {
	if c.Same != "" {
		return c.Kind + ", " + c.Same
	}
	return c.Kind
}

// Result is a statement measured.
type Result struct {
	Columns   []string // the columns whose values were varied, as alias.column when joined
	Table     string   // whose they are
	Cases     []Case
	RoundTrip time.Duration
	Limit     time.Duration
	Verdict   check.Level
	Headline  string
	Findings  []check.Finding
	Caveats   []string
}

// Options bound what a measurement spends.
type Options struct {
	Limit  time.Duration // for one run; 10 s when zero
	Budget time.Duration // for a case's runs together, about; 1 s when zero
	Runs   int           // the most runs of a case; 20 when zero
}

// Run measures stmt, whose placeholders already have values, in s. It
// refuses one that may do more than read.
func Run(ctx context.Context, s *db.Session, cat *db.Catalog, d sqltext.Dialect, stmt string, o Options) (*Result, error) {
	if o.Limit == 0 {
		o.Limit = 10 * time.Second
	}
	if o.Budget == 0 {
		o.Budget = time.Second
	}
	if o.Runs == 0 {
		o.Runs = 20
	}
	stmt = strings.TrimRight(strings.TrimSpace(stmt), "; \n\t")
	if err := db.OnlyReads(stmt, d); err != nil {
		return nil, err
	}
	ctx, done := s.Hold(ctx)
	defer done()
	fn, err := s.Effects(ctx, stmt)
	if err != nil {
		return nil, err
	}
	if fn != "" {
		why := "it calls " + fn + "(), which may do more than read, so it is not run just to be timed"
		if d == sqltext.Postgres {
			why += "; if it is yours and only reads, mark it STABLE"
		}
		return nil, fmt.Errorf("%s", why)
	}
	r := &Result{Limit: o.Limit, Cases: []Case{{Kind: "as written", Share: -1, Stmt: stmt}}}
	if err := r.vary(ctx, s, cat, d, stmt, o.Limit); err != nil {
		return nil, err
	}
	if r.RoundTrip, err = s.RoundTrip(ctx); err != nil {
		return nil, err
	}
	for i := range r.Cases {
		c := &r.Cases[i]
		t, err := s.Time(ctx, c.Stmt, db.TimeOptions{Limit: o.Limit, Budget: o.Budget, Runs: o.Runs})
		if err != nil {
			return nil, err
		}
		c.Took, c.Rows, c.Plan, c.TimedOut, c.trip = t.Took, t.Rows, t.Plan, t.TimedOut, r.RoundTrip
		c.Read = rowsRead(t.Plan)
	}
	r.judge(d)
	return r, nil
}

// vary adds a case for a common and a rare value, where the statement
// compares columns with values.
func (r *Result) vary(ctx context.Context, s *db.Session, cat *db.Catalog, d sqltext.Dialect, stmt string, limit time.Duration) error {
	all := spots(cat, d, stmt)
	var at []spot
	uniq := ""
	tried := map[string]bool{}
	for _, first := range all {
		if tried[first.alias] {
			continue
		}
		tried[first.alias] = true
		var same []spot
		var cols []string
		for _, sp := range all {
			if sp.alias == first.alias {
				same, cols = append(same, sp), append(cols, sp.column)
			}
		}
		if unique(first.table, cols) {
			uniq = first.table.Name
			continue
		}
		if at == nil {
			at = same
		} else {
			r.Caveats = append(r.Caveats, "The values compared with "+first.table.Name+"'s columns stayed as written.")
		}
	}
	if at == nil {
		if uniq != "" {
			r.Caveats = append(r.Caveats, "Its values find at most one row of "+uniq+", by a unique key, so a common or a rare one makes no difference.")
		} else {
			r.Caveats = append(r.Caveats, "It compares no column with a plain value (column = value), so there were no common and rare values to try: it was only run as written.")
		}
		return nil
	}
	var cols []string
	for _, sp := range at {
		cols = append(cols, sp.column)
		r.Cases[0].Values = append(r.Cases[0].Values, sp.given)
	}
	r.Columns, r.Table = cols, at[0].table.Name
	found, err := s.Extremes(ctx, at[0].table, cols, limit)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		r.Caveats = append(r.Caveats, "No common and rare values were found to try: "+err.Error())
		return nil
	}
	common, rare := found.Common, found.Rare
	if common == nil {
		r.Caveats = append(r.Caveats, r.Table+" holds no values to try, so these times say little: measure it on a database with data like production's.")
		return nil
	}
	add := func(kind string, g *db.Group) {
		if slices.Equal(g.Texts, r.Cases[0].Values) {
			r.Cases[0].Same, r.Cases[0].Share = kind, float64(g.N)/float64(found.Of)
			return
		}
		r.Cases = append(r.Cases, Case{Kind: kind, Values: g.Texts, Share: float64(g.N) / float64(found.Of), Stmt: put(stmt, at, g.Literals)})
	}
	add("common", common)
	switch {
	case rare == nil || slices.Equal(rare.Texts, common.Texts):
	case common.N < 2*rare.N:
		r.Caveats = append(r.Caveats, "Every value of "+strings.Join(cols, " and ")+" is about as common as the next, so no rare one was tried.")
	default:
		add("rare", rare)
	}
	if found.Sampled {
		r.Caveats = append(r.Caveats, fmt.Sprintf("%s is too big to count, so common and rare come from a sample of %s of its rows, and a rarer value may be slower. If you know one, write it in the statement and measure that.",
			r.Table, plan.Rows(float64(found.Of))))
	}
	return nil
}

// rowsRead is how many rows p read from tables and indexes, those its
// filters dropped included; -1 when it has no real counts.
func rowsRead(p *plan.Plan) float64 {
	if p == nil || !p.Analyzed {
		return -1
	}
	n, any := 0.0, false
	for _, node := range p.Nodes {
		if node.Relation == "" || node.Never() {
			continue
		}
		any = true
		loops := max(1, node.Loops)
		n += node.Rows*loops + max(0, node.Removed)*loops
	}
	if !any {
		return -1
	}
	return n
}

// shape is the steps of a plan, to tell two apart.
func shape(p *plan.Plan) string {
	if p == nil {
		return ""
	}
	var b strings.Builder
	for _, n := range p.Nodes {
		fmt.Fprintf(&b, "%d %s %s %s\n", n.Depth, n.Op, n.Relation, n.Index)
	}
	return b.String()
}

// how names the step that reads most of p, and what it reads.
func how(p *plan.Plan) string {
	var best *plan.Node
	for _, n := range p.Nodes {
		if n.Relation != "" && (best == nil || n.Self > best.Self) {
			best = n
		}
	}
	if best == nil {
		return "another plan"
	}
	return strings.TrimSpace(best.Op + " on " + best.On)
}

// Where a call's time stops being fine for a request, which makes several.
const (
	warnTime = 100 * time.Millisecond
	badTime  = time.Second
)

// Ms writes a duration as the plans do.
func Ms(d time.Duration) string {
	v := float64(d) / float64(time.Millisecond)
	switch {
	case v >= 1000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v/1000), ".0") + " s"
	case v >= 10:
		return fmt.Sprintf("%.0f ms", v)
	case v >= 1:
		return fmt.Sprintf("%.1f ms", v)
	case v < 0.01:
		return "<0.01 ms"
	}
	return fmt.Sprintf("%.2f ms", v)
}

// Number writes a rate or a count of cores with two digits that matter.
func Number(v float64) string {
	if v >= 10 {
		mag := math.Pow(10, math.Floor(math.Log10(v))-1)
		return plan.Rows(math.Round(v/mag) * mag)
	}
	if v >= 1 {
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.2g", v)
}

// Worst is the slowest case, by what a call usually takes; one that hit
// the limit is slowest of all.
func (r *Result) Worst() Case {
	w := r.Cases[0]
	for _, c := range r.Cases[1:] {
		if c.TimedOut && !w.TimedOut || c.TimedOut == w.TimedOut && c.Median() > w.Median() {
			w = c
		}
	}
	return w
}

func (r *Result) best() Case {
	b := r.Cases[0]
	for _, c := range r.Cases[1:] {
		if b.TimedOut && !c.TimedOut || c.TimedOut == b.TimedOut && c.Median() < b.Median() {
			b = c
		}
	}
	return b
}

func with(c Case) string {
	if c.Kind == "as written" {
		return "as written"
	}
	return "with a " + c.Kind + " value"
}

func (r *Result) judge(d sqltext.Dialect) {
	w, b := r.Worst(), r.best()
	add := func(f check.Finding) {
		r.Findings = append(r.Findings, f)
		r.Verdict = max(r.Verdict, f.Level)
	}
	ratio := 1.0
	if b.Median() > 0 {
		ratio = float64(w.Median()) / float64(b.Median())
	}
	spread := !w.TimedOut && ratio >= 5 && w.Median()-b.Median() >= time.Millisecond
	switch {
	case w.TimedOut:
		r.Headline = fmt.Sprintf("Stopped after %s %s.", Ms(r.Limit), with(w))
		add(check.Finding{Level: check.Bad, Topic: "time", Title: fmt.Sprintf("It did not finish in %s %s", Ms(r.Limit), with(w)),
			Text: []string{"The run was cancelled there. The check says what it reads; with an index that serves it, measure it again."}})
	case spread:
		r.Headline = fmt.Sprintf("Takes %s %s, and %s %s.", Ms(b.Median()), with(b), Ms(w.Median()), with(w))
	default:
		r.Headline = fmt.Sprintf("Takes %s.", Ms(w.Median()))
		if len(r.Cases) > 1 {
			r.Headline = fmt.Sprintf("Takes %s or less, whatever the value.", Ms(w.Median()))
		}
	}
	if !w.TimedOut {
		f := check.Finding{Topic: "time", Level: check.Good, Title: "A call takes " + Ms(w.Median())}
		if len(r.Cases) > 1 {
			f.Title = fmt.Sprintf("A call takes %s or less, whatever the value", Ms(w.Median()))
			if spread {
				f.Title = fmt.Sprintf("At worst, a call takes %s: %s", Ms(w.Median()), with(w))
			}
		}
		switch {
		case w.Median() >= badTime:
			f.Level = check.Bad
			f.Text = append(f.Text, "That is too long for a request someone waits for. Run it in the background, or make it read less: the check says what would help.")
		case w.Median() >= warnTime:
			f.Level = check.Warn
			f.Text = append(f.Text, "A person notices a page that takes a few tenths of a second, and a page makes several calls.")
		default:
			f.Text = append(f.Text, "Quick enough for a request someone waits for.")
		}
		if r.RoundTrip >= time.Millisecond {
			f.Text = append(f.Text, fmt.Sprintf("%s of it is the trip to the server and back. An app next to the database pays less of that, and a query in a loop pays it every time.", Ms(min(r.RoundTrip, w.Median()))))
		}
		add(f)
	}
	if spread {
		f := check.Finding{Level: check.Info, Topic: "values", Title: fmt.Sprintf("The value decides: %s times slower %s", Number(ratio), with(w))}
		if w.Median() >= 20*time.Millisecond {
			f.Level = check.Warn
		}
		f.Text = append(f.Text, "Test it with the slow value: a quick try with the other one hides the problem until a real user meets it.")
		if x, _ := r.plans(); x == nil && w.Kind == "rare" {
			f.Text = append(f.Text, "A rare value is often slow when a LIMIT walks rows in order until enough match: few do, so it walks far.")
		}
		add(f)
	}
	if x, y := r.plans(); x != nil {
		add(check.Finding{Level: check.Info, Topic: "plan", Title: "The database changes its plan with the value",
			Text: []string{
				fmt.Sprintf("%s: %s.", capital(x.Name()), how(x.Plan)), fmt.Sprintf("%s: %s.", capital(y.Name()), how(y.Plan)),
				"It expects a different number of rows for each. An app that uses prepared statements may get one plan for every value."}})
	}
	if c := w; len(c.Took) >= 3 && c.Took[0] >= 5*time.Millisecond && c.Took[0] > 3*c.Median() {
		add(check.Finding{Level: check.Info, Topic: "first run", Title: fmt.Sprintf("The first run took %s", Ms(c.Took[0])),
			Text: []string{"It read pages from disk, which the later ones found in memory. Calls for data nobody asked for lately are more like the first."}})
	}
	if !w.TimedOut {
		r.load(w, d, add)
	}
	if r.Verdict < check.Warn {
		r.Verdict = check.Good
	}
	slices.SortStableFunc(r.Findings, func(a, b check.Finding) int {
		// What is fine matters more than what is only told.
		rank := map[check.Level]int{check.Bad: 0, check.Warn: 1, check.Good: 2, check.Info: 3}
		return rank[a.Level] - rank[b.Level]
	})
	r.Caveats = append(r.Caveats, "The runs went one at a time, with their data in memory after the first. Many at once wait for each other, and for other work on the server.")
}

// load says what the slowest case costs when an app calls it often.
func (r *Result) load(w Case, d sqltext.Dialect, add func(check.Finding)) {
	f := check.Finding{Level: check.Info, Topic: "load", Title: fmt.Sprintf("One core answers about %s calls a second", w.Rate())}
	if w.Server() == noise {
		f.Title = "One core answers more than " + Number(w.PerCore()) + " calls a second"
		f.Text = append(f.Text, "It is too quick to time more closely than that. Even 1,000 calls a second keep less than a tenth of a core busy: the load will not come from this statement.")
		add(f)
		return
	}
	if d == sqltext.SQLite {
		f.Text = append(f.Text, "SQLite runs inside your app, so these are your app's cores.")
	}
	var at []string
	for _, rate := range []float64{10, 100, 1000} {
		at = append(at, fmt.Sprintf("%s calls a second keep %s cores busy", plan.Rows(rate), Number(w.Cores(rate))))
	}
	f.Text = append(f.Text, strings.Join(at, "\n"), "Compare that with the cores the server has and what else it does. Past about two thirds busy, calls start to queue and every one gets slower.")
	if n := w.processes(); n > 1 {
		f.Text = append(f.Text, fmt.Sprintf("It ran in %.0f processes at once, each on a core of its own, which is counted here.", n))
	}
	add(f)
}

// plans finds two cases that ran differently.
func (r *Result) plans() (a, b *Case) {
	for i := range r.Cases {
		for j := i + 1; j < len(r.Cases); j++ {
			x, y := &r.Cases[i], &r.Cases[j]
			if x.Plan != nil && y.Plan != nil && x.Plan.Analyzed && y.Plan.Analyzed && shape(x.Plan) != shape(y.Plan) {
				return x, y
			}
		}
	}
	return nil, nil
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
