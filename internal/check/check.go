// Package check judges a statement before it runs: from the plan the
// database would use, the tables' sizes and their indexes, it says what
// the statement reads to answer, whether that grows with the data, what a
// write locks, and what would make it cheaper.
//
// It never runs the statement. What it knows are the planner's estimates,
// so it gives rows, not times, and says where they are guesses.
package check

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/complete"
	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Level grades a finding, and the whole statement.
type Level int

const (
	Good Level = iota // cheap, and stays cheap
	Info              // worth knowing
	Warn              // risky: slow now, or will be as the data grows
	Bad               // slow on every call
)

// Rows read, or written, from which a statement is risky or bad. A
// hundred thousand rows take PostgreSQL some ten milliseconds from memory:
// fine once, not on every request.
const (
	smallTable = 1_000
	warnRows   = 10_000
	badRows    = 500_000
)

func grade(rows float64) Level {
	switch {
	case rows >= badRows:
		return Bad
	case rows >= warnRows:
		return Warn
	}
	return Info
}

// Finding is one thing the report says.
type Finding struct {
	Level  Level
	Topic  string // what it is about: a table, "result", "locks"
	Title  string
	Growth string // how its cost grows: "stays flat", "with the table"…
	lead   bool   // the first to say among its equals
	Text   []string
	Fix    string // SQL that would help, when there is some
}

// Growths.
const (
	Flat      = "stays flat"
	matches   = "with the matches"
	wholeSize = "with the table"
	product   = "table × table"
	pages     = "with the page"
)

// Report is the judgement of a statement.
type Report struct {
	Verdict  Level // Good, Warn or Bad
	Headline string
	Reads    float64 // rows read from tables and indexes; -1 when unknown
	Returns  float64 // rows returned; -1 when unknown
	Write    string  // INSERT, UPDATE… when it writes
	Findings []Finding
	Caveats  []string // what the report cannot be sure of
	Small    bool     // every table read is small: judged by the indexes, not the sizes
	Plan     *plan.Plan
}

// Run asks the database how it would run stmt, without running it, and
// judges that.
func Run(ctx context.Context, s *db.Session, cat *db.Catalog, d sqltext.Dialect, stmt string) (*Report, error) {
	stmt = strings.TrimRight(strings.TrimSpace(stmt), "; \n\t")
	var tables []*db.Table
	for _, r := range complete.Refs(cat, d, stmt) {
		tables = append(tables, r.Table)
	}
	target := targetTable(cat, d, stmt)
	if target != nil {
		for _, fk := range target.Refs {
			if t := cat.Table(fk.Schema, fk.Table); t != nil {
				tables = append(tables, t)
			}
		}
	}
	f, err := s.CheckFacts(ctx, stmt, tables, target)
	if err != nil {
		return nil, err
	}
	return Judge(cat, d, stmt, f), nil
}

func targetTable(cat *db.Catalog, d sqltext.Dialect, stmt string) *db.Table {
	if sqltext.WriteVerb(stmt, d) == "" {
		return nil
	}
	var parts []string
	for _, t := range sqltext.Lex(sqltext.Target(stmt, d), d) {
		if t.Kind == sqltext.Word || t.Kind == sqltext.Quoted {
			parts = append(parts, sqltext.Ident(t))
		}
	}
	switch len(parts) {
	case 1:
		for _, r := range complete.Refs(cat, d, stmt) { // MySQL: DELETE o FROM orders o
			if strings.EqualFold(r.Alias, parts[0]) {
				return r.Table
			}
		}
		return cat.Table("", parts[0])
	case 2:
		return cat.Table(parts[0], parts[1])
	}
	return nil
}

// access is one step that reads a table.
type access struct {
	n        *plan.Node
	t        *db.Table
	alias    string
	rows     float64 // the table's rows; -1 when unknown
	times    float64 // how many times the step runs
	wanted   float64 // rows the steps above take before stopping; +Inf for all
	nested   bool    // it runs once per row of another step
	joinCond string  // the condition of the join above it
	other    float64 // the rows of that join's other input; -1 when unknown
	read     float64 // rows read, over every run
}

type judge struct {
	cat   *db.Catalog
	d     sqltext.Dialect
	stmt  string
	f     *db.CheckFacts
	refs  []complete.Ref
	words clauses
	rep   *Report
	acc   []*access
	outer map[string]bool // the aliases in the outer FROM, once only has read them
}

// Judge writes the report from the facts.
func Judge(cat *db.Catalog, d sqltext.Dialect, stmt string, f *db.CheckFacts) *Report {
	j := &judge{cat: cat, d: d, stmt: stmt, f: f, refs: complete.Refs(cat, d, stmt), words: readClauses(stmt, d),
		rep: &Report{Plan: f.Plan, Reads: -1, Returns: -1, Write: sqltext.WriteVerb(stmt, d)}}
	if f.Plan != nil && f.Plan.Root != nil {
		j.collect()
		if len(j.acc) == 0 && len(j.refs) > 0 && d == sqltext.MySQL && f.Alt != nil && f.Alt.Root != nil {
			// The tree leaves out a row found while planning and a bare
			// count(*); the classic table names them.
			f.Plan, j.rep.Plan = f.Alt, f.Alt
			j.collect()
		}
		for _, a := range j.acc {
			j.access(a)
		}
		j.sorts()
		j.cross()
	}
	j.result()
	j.offset()
	j.write()
	j.caveats()
	j.finish()
	return j.rep
}

func (j *judge) add(f Finding) { j.rep.Findings = append(j.rep.Findings, f) }

// table finds the table a step reads, and the name it goes by.
func (j *judge) table(n *plan.Node) (*db.Table, string) {
	alias := n.Alias
	if alias == "" {
		alias = n.Relation
	}
	if n.Schema != "" {
		return j.cat.Table(n.Schema, n.Relation), alias
	}
	for _, r := range j.refs {
		if strings.EqualFold(r.Alias, alias) {
			return r.Table, alias
		}
	}
	return j.cat.Table("", n.Relation), alias
}

func (j *judge) size(t *db.Table) float64 {
	if t == nil {
		return -1
	}
	if n, ok := j.f.Rows[t]; ok {
		return float64(n)
	}
	return float64(t.Rows)
}

// collect walks the plan and lists the tables read, with how often each
// step runs and how many of its rows are wanted.
func (j *judge) collect() {
	j.acc, j.rep.Reads = nil, -1
	inf := math.Inf(1)
	wanted := inf
	if j.d == sqltext.SQLite && j.words.limit > 0 && !j.sqliteSorts() {
		wanted = j.words.limit + max(0, j.words.offset) // its plans show no LIMIT
	}
	var walk func(n *plan.Node, up walkUp)
	walk = func(n *plan.Node, up walkUp) {
		if reads(n) && !(j.rep.Write == "INSERT" && n.EstRows < 0 && j.d == sqltext.MySQL) { // the classic table lists the table inserted into
			a := &access{n: n, times: up.times, wanted: up.wanted, nested: up.nested, joinCond: up.joinCond, other: up.other}
			a.t, a.alias = j.table(n)
			if !j.skip(a) {
				a.rows = j.size(a.t)
				if a.rows < 0 && n.EstRows >= 0 {
					a.rows = n.EstRows
				}
				a.read = j.rowsRead(a)
				j.acc = append(j.acc, a)
			}
		}
		down := up
		down.joinCond, down.other = "", -1
		low := strings.ToLower(n.Op)
		switch n.Kind {
		case plan.Limit:
			if j.words.limit > 0 {
				down.wanted = min(up.wanted, j.words.limit+max(0, j.words.offset))
			} else if n.EstRows > 0 {
				down.wanted = min(up.wanted, n.EstRows)
			}
		case plan.Sort, plan.Hash, plan.TempTable:
			if low != "incremental sort" {
				down.wanted = inf
			}
			down.joinCond, down.other = up.joinCond, up.other
		case plan.Aggregate:
			if !strings.Contains(low, "sorted") && !strings.Contains(low, "group") {
				down.wanted = inf
			}
		}
		for i, c := range n.Children {
			d := down
			if n.Kind != plan.Limit && n.EstRows > 0 && c.EstRows > 0 && !math.IsInf(d.wanted, 1) {
				d.wanted *= max(1, c.EstRows/n.EstRows)
			}
			switch {
			case c.Role == "InitPlan":
				d = walkUp{times: 1, wanted: inf, other: -1}
			case c.Role == "SubPlan":
				// Once, when it was hashed; else for every row of this step.
				d = walkUp{times: up.times, wanted: inf, other: -1}
				filter := n.Get("filter")
				if c.Subplan == "" || !strings.Contains(filter+n.Get("output"), "hashed "+c.Subplan) {
					per := n.EstRows
					if c.Subplan != "" && strings.Contains(filter, c.Subplan) && n.Relation != "" {
						_, size := j.sized(n)
						per = max(per, size)
					} else if up.wanted < per {
						per = up.wanted
					}
					d.times, d.nested = up.times*max(1, per), true
				}
			case j.d == sqltext.MySQL && c.Kind == plan.TempTable && !strings.Contains(c.Op+c.On, "invalidate"):
				d = walkUp{times: 1, wanted: inf, other: -1} // filled once, whatever looks it up
			case i > 0 && strings.Contains(c.Op+c.On, "dependent"): // MySQL: run per row
				d = walkUp{times: up.times * max(1, n.Children[0].EstRows), wanted: inf, nested: true, other: -1}
			case j.d == sqltext.SQLite && (strings.Contains(c.Op, " SUBQUERY") || strings.HasPrefix(c.Op, "MATERIALIZE") || strings.HasPrefix(c.Op, "CO-ROUTINE")) && !strings.HasPrefix(c.Op, "CORRELATED"):
				d = walkUp{times: 1, wanted: inf, other: -1}
			case strings.HasPrefix(c.Op, "CORRELATED"): // SQLite
				d = walkUp{times: up.times, wanted: inf, nested: true, other: -1}
			case n.Kind == plan.NestedLoop || n.Kind == plan.HashJoin || n.Kind == plan.MergeJoin:
				d.joinCond = strings.TrimSpace(n.Get("join filter"))
				for _, k := range []string{"hash condition", "merge condition"} {
					if v := n.Get(k); v != "" {
						d.joinCond = v
					}
				}
				if n.Kind == plan.HashJoin && d.joinCond == "" {
					if o, c, ok := strings.Cut(n.Op, "("); ok && strings.Contains(strings.ToLower(o), "hash join") { // MySQL: Inner hash join (a.x = b.y)
						d.joinCond = strings.TrimSuffix(strings.TrimSpace(c), ")")
					}
				}
				if len(n.Children) == 2 {
					d.other = n.Children[1-i].EstRows
				}
				if n.Kind == plan.NestedLoop && i == 1 {
					d.wanted = inf
					if c.Kind != plan.TempTable { // a Materialize reads its input once
						outer := n.Children[0].EstRows
						if !math.IsInf(down.wanted, 1) && n.EstRows > 0 {
							outer = min(outer, down.wanted*max(1, outer/n.EstRows))
						}
						d.times, d.nested = up.times*max(1, outer), true
					}
				}
			}
			walk(c, d)
			// SQLite lists the tables of a join side by side, each read once
			// per row of those before it.
			if j.d == sqltext.SQLite && reads(c) {
				down.nested, down.wanted = true, inf
			}
			// So does MySQL's classic table.
			if n.Op == "Plan" && strings.HasPrefix(j.f.Plan.Source, "MySQL EXPLAIN") && reads(c) && n.EstRows < 0 {
				down.nested, down.times = true, down.times*max(1, c.EstRows)
			}
		}
	}
	walk(j.f.Plan.Root, walkUp{times: 1, wanted: wanted, other: -1})
	total := 0.0
	for _, a := range j.acc {
		if a.read < 0 {
			return
		}
		total += a.read
	}
	j.rep.Reads = total
}

// skip says a's step is not a table the statement reads: a subquery's or
// CTE's rows, whose own steps are in the plan too, or the foreign keys'
// tables SQLite adds to a write's plan, which foreignKeys judges.
func (j *judge) skip(a *access) bool {
	if a.t != nil && a.t.IsView() {
		return true // SQLite names the view above the tables in it
	}
	if j.d == sqltext.Postgres {
		return false
	}
	name := strings.ToLower(a.alias)
	named := false
	for _, r := range j.refs {
		named = named || strings.EqualFold(r.Alias, name)
	}
	if named {
		return false
	}
	if strings.HasPrefix(name, "(") || name == "constant" || a.t == nil && j.words.made[name] {
		return true
	}
	if t := targetTable(j.cat, j.d, j.stmt); j.d == sqltext.SQLite && t != nil && a.t != nil {
		for _, fk := range t.Refs {
			if strings.EqualFold(fk.Table, a.t.Name) {
				return true
			}
		}
		for _, fk := range t.FKs {
			if strings.EqualFold(fk.RefTable, a.t.Name) {
				return true
			}
		}
	}
	return false
}

type walkUp struct {
	times, wanted float64
	nested        bool
	joinCond      string
	other         float64
}

func (j *judge) sized(n *plan.Node) (*db.Table, float64) {
	t, _ := j.table(n)
	return t, j.size(t)
}

// sqliteSorts says whether SQLite sorts the rows itself, so a LIMIT saves
// no reading.
func (j *judge) sqliteSorts() bool {
	for _, n := range j.f.Plan.Nodes {
		if strings.HasPrefix(n.Op, "USE TEMP B-TREE") {
			return true
		}
	}
	return false
}

// reads says whether n reads a table's rows itself.
func reads(n *plan.Node) bool {
	if n.Relation == "" || strings.HasPrefix(n.Relation, "<") {
		return false
	}
	switch n.Kind {
	case plan.SeqScan, plan.IndexScan, plan.IndexOnly, plan.BitmapScan, plan.Lookup:
		return true
	}
	return false
}

// condition is what n looks up in an index; "" when it reads all of it.
func condition(n *plan.Node) string {
	if c := n.Get("index condition") + n.Get("recheck"); c != "" {
		return c
	}
	low := strings.ToLower(n.Op)
	if n.Kind == plan.Lookup || strings.Contains(low, "lookup") || strings.Contains(low, "range scan") {
		return strings.TrimSpace(n.Op + " " + n.On)
	}
	return ""
}

// indexName is the index n reads, or "its key".
func indexName(n *plan.Node) string {
	if n.Index != "" {
		return n.Index
	}
	if n.Kind == plan.BitmapScan {
		var names []string
		var walk func(*plan.Node)
		walk = func(c *plan.Node) {
			if c.Index != "" {
				names = append(names, c.Index)
			}
			for _, k := range c.Children {
				walk(k)
			}
		}
		walk(n)
		if len(names) > 0 {
			return strings.Join(names, " and ")
		}
	}
	if v := n.Get("index"); v != "" {
		return v
	}
	if u := n.Get("using"); u != "" { // SQLite: INDEX orders_customer, INTEGER PRIMARY KEY
		if i := strings.LastIndex(u, "INDEX "); i >= 0 {
			return u[i+len("INDEX "):]
		}
		return "its primary key"
	}
	if _, after, ok := strings.Cut(n.On, " using "); ok { // MySQL: o using customer_id
		f := strings.Fields(after)
		if len(f) > 0 {
			return f[0]
		}
	}
	return "its key"
}

// rowsRead estimates the rows a reads over all its runs; -1 when the
// database gives no estimates.
func (j *judge) rowsRead(a *access) float64 {
	whole := condition(a.n) == ""
	if whole {
		if a.rows < 0 {
			return -1
		}
		read := a.rows
		if !math.IsInf(a.wanted, 1) {
			keeps := j.keeps(a)
			if j.filter(a) == "" {
				keeps = a.rows
			}
			if keeps > 0 {
				read = min(read, math.Ceil(a.rows*a.wanted/keeps))
			}
		}
		return read * a.times
	}
	if j.one(a) {
		return a.times
	}
	if a.n.EstRows < 0 {
		return -1
	}
	est := a.n.EstRows
	for _, c := range a.n.Children { // a bitmap's index step says what was read before the filter
		if a.n.Kind == plan.BitmapScan && c.EstRows > est {
			est = c.EstRows
		}
	}
	return min(est, max(1, a.wanted)) * a.times
}

// keeps estimates the rows a whole read keeps, a run; -1 when unknown.
func (j *judge) keeps(a *access) float64 {
	est := a.n.EstRows
	if j.d != sqltext.MySQL || j.filter(a) == "" || a.rows <= 0 {
		return est
	}
	// The tree repeats the rows read where MySQL made no estimate; the
	// classic table's "filtered" says what it assumes.
	if j.f.Alt != nil {
		for _, n := range j.f.Alt.Nodes {
			var pct float64
			if strings.EqualFold(n.Relation, a.alias) {
				if _, err := fmt.Sscanf(n.Get("rows kept"), "%f%%", &pct); err == nil {
					return a.rows * pct / 100
				}
			}
		}
	}
	if est >= 0.99*a.rows {
		return -1
	}
	return est
}

// one says whether a finds one row at most each time.
func (j *judge) one(a *access) bool {
	if j.d != sqltext.SQLite {
		return a.n.Kind == plan.Lookup || j.unique(a)
	}
	for _, sc := range j.words.scopes { // the plan shows id = ? for id IN (…) too
		if !sc.names[strings.ToLower(a.alias)] {
			continue
		}
		cs, _ := tokenConds(sc.where, a.t, a.alias, 0)
		for _, c := range cs {
			if c.many {
				return false
			}
		}
	}
	return strings.Contains(a.n.Get("using"), "INTEGER PRIMARY KEY") && condition(a.n) == "rowid=?" || j.unique(a)
}

// unique says whether a looks its rows up by every column of a unique
// index, so gets one at most.
func (j *judge) unique(a *access) bool {
	if a.t == nil || a.n.EstRows > 1.5 {
		return false
	}
	cs, _ := conds(condition(a.n), j.d, a.t, a.alias)
	if len(cs) == 0 && j.d != sqltext.Postgres { // MySQL's classic table names the index, not the columns
		cs, _ = tokenConds(j.words.where, a.t, a.alias, 0)
	}
	eq := map[string]bool{}
	for _, c := range cs {
		if c.kind == equal {
			eq[strings.ToLower(c.col)] = true
		}
	}
	for _, ix := range a.t.Indexes {
		if !ix.Unique || len(ix.Columns) == 0 || !strings.EqualFold(ix.Name, indexName(a.n)) {
			continue
		}
		all := true
		for _, c := range ix.Columns {
			all = all && eq[strings.ToLower(c)]
		}
		return all
	}
	return false
}

// filter is the condition a's step checks on each row it reads: the
// plan's, or the statement's own on that table when the plan shows none
// (SQLite, and MySQL's classic table).
func (j *judge) filter(a *access) string {
	if f := a.n.Get("filter"); f != "" {
		return f
	}
	src := j.f.Plan.Source
	if j.d != sqltext.SQLite && src != "MySQL EXPLAIN" || a.t == nil {
		return ""
	}
	for _, sc := range j.words.scopes {
		if !sc.names[strings.ToLower(a.alias)] {
			continue
		}
		cs, or := tokenConds(sc.where, a.t, a.alias, 0)
		for _, c := range cs {
			if !c.join || a.nested {
				return join(sc.where)
			}
		}
		if or && len(j.refs) <= 1 {
			return join(sc.where)
		}
	}
	return ""
}

// altIndex is the index that could serve the conditions cs on a's table,
// though the plan does not use one; "" when there is none or the database
// cannot tell.
func (j *judge) altIndex(a *access, cs []cond) string {
	var fit []string
	for _, name := range strings.FieldsFunc(j.offered(a), func(r rune) bool { return r == ',' || r == ' ' }) {
		if a.t == nil {
			break
		}
		for _, ix := range a.t.Indexes {
			if !strings.EqualFold(ix.Name, name) || len(ix.Columns) == 0 {
				continue
			}
			// An index offered for the join does not serve the filter.
			first := strings.ToLower(ix.Columns[0])
			for _, c := range cs {
				if strings.Trim(first, "`\"") == strings.ToLower(c.col) || c.kind == inside && strings.Contains(first, strings.ToLower(c.col)) {
					fit = append(fit, ix.Name)
					break
				}
			}
		}
	}
	return strings.Join(fit, " and ")
}

// offered is the index, or indexes, the database could use on a's table.
func (j *judge) offered(a *access) string {
	if j.f.Alt == nil {
		return ""
	}
	for _, n := range j.f.Alt.Nodes {
		alias := n.Alias
		if alias == "" {
			alias = n.Relation
		}
		if !strings.EqualFold(alias, a.alias) || !reads(n) {
			continue
		}
		if j.d == sqltext.MySQL {
			return n.Get("could use")
		}
		if n.Kind != plan.SeqScan && condition(n) != "" {
			return indexName(n)
		}
	}
	return ""
}

// minor says a's table is small beside the biggest one read: a list of
// countries or categories, not the data that grows.
func (j *judge) minor(a *access) bool {
	if a.rows < 0 || a.rows >= smallTable {
		return false
	}
	for _, b := range j.acc {
		if b.t != a.t && b.rows >= 10*max(1, a.rows) {
			return true
		}
	}
	return false
}

func (j *judge) name(a *access) string {
	if a.t != nil {
		return a.t.Name
	}
	return a.alias
}

func (j *judge) allOf(a *access) string {
	if a.rows < 0 {
		return "Reads all of " + j.name(a)
	}
	if a.rows == 0 {
		return fmt.Sprintf("Reads all of %s, which is empty now", j.name(a))
	}
	return fmt.Sprintf("Reads all %s %s of %s", about(a.rows), rowsWord(a.rows), j.name(a))
}

func about(v float64) string {
	switch {
	case v < 0:
		return "an unknown number of"
	case v >= db.CountLimit*0.999 && v <= db.CountLimit*1.001:
		return "a million"
	}
	return plan.Rows(math.Round(v))
}

func rowsWord(v float64) string {
	if math.Round(v) == 1 {
		return "row"
	}
	return "rows"
}

// access judges how one table is read.
func (j *judge) access(a *access) {
	name := j.name(a)
	f := Finding{Topic: name}
	filter := j.filter(a)
	if condition(a.n) != "" {
		j.indexed(a, f, filter)
		return
	}
	cs, or := conds(filter, j.d, a.t, a.alias)
	if a.n.Kind != plan.SeqScan && !math.IsInf(a.wanted, 1) && (filter != "" || j.words.order != "") {
		// Walking an index for its order, stopping at the LIMIT.
		f.Level, f.Growth = Good, Flat
		f.Title = fmt.Sprintf("Reads %s in the order of %s and stops early", name, indexName(a.n))
		f.Text = append(f.Text, "The index gives the rows in the order asked for, so the LIMIT stops the reading after the first ones.")
		if filter != "" {
			f.Level, f.Growth = Info, matches
			f.Text = append(f.Text, "It checks the filter on each row as it goes: when few rows match, it reads far into the table before it has enough.")
			if a.read >= warnRows {
				f.Level = grade(a.read)
			}
			f.Fix = j.index(a, cs)
		}
		j.add(f)
		return
	}
	joined := cs
	if jc, _ := conds(a.joinCond, j.d, a.t, a.alias); len(jc) > 0 {
		joined = append(append([]cond(nil), cs...), jc...)
	}
	alt := j.altIndex(a, cs)
	if a.nested || filter == "" {
		alt = j.altIndex(a, joined)
	}
	if a.nested && !j.smallInner(a) {
		j.nestedScan(a, f, filter, alt)
		return
	}
	stops := !math.IsInf(a.wanted, 1)
	if filter == "" {
		j.unfiltered(a, f, alt, stops)
		return
	}
	keeps, kept := j.keeps(a), -1.0
	if keeps >= 0 && a.rows > 0 {
		kept = min(1, keeps/a.rows)
	}
	f.Growth = wholeSize
	f.Title = j.allOf(a)
	if keeps >= 0 && keeps <= a.rows && a.rows > 0 {
		f.Title += fmt.Sprintf(" to keep about %s", about(keeps))
	}
	if stops && a.read < a.rows {
		f.Title = fmt.Sprintf("Reads %s row by row until it has enough", name)
		f.Text = append(f.Text, fmt.Sprintf("The LIMIT stops it after about %s of %s rows, if matching rows are spread evenly. When few rows match, it reads the whole table looking for them.",
			about(a.read), about(a.rows)))
	}
	if alt != "" {
		switch {
		case kept >= 0 && kept < 0.1 && a.rows < warnRows, a.rows < 100: // a share of so few rows says nothing
			f.Level, f.Growth = Good, matches
			f.Title = fmt.Sprintf("Reads all of %s while it is small; %s can take over", name, alt)
			f.Text = append(f.Text, fmt.Sprintf("The table has %s rows, so reading it whole is cheaper than walking an index. %s fits the condition, and the planner can switch to it as the table grows.", about(a.rows), alt))
		default:
			f.Level = grade(a.read)
			f.Text = append(f.Text, fmt.Sprintf("%s could serve the condition, but the planner expects %s of the rows to match. With that many, reading the table in order is cheaper than jumping around it from an index.", alt, percent(kept)))
			f.Text = append(f.Text, "A tighter condition, or a LIMIT with an index in the ORDER BY's order, would read less.")
		}
		j.add(f)
		return
	}
	f.Level = max(Warn, grade(a.read))
	if j.minor(a) {
		f.Level = Info
		f.Text = append(f.Text, "The table is small beside the others this reads: harmless unless it grows.")
	} else if a.rows == 0 {
		f.Text = append(f.Text, "No index serves the condition: every row the table gains is read on every call.")
	} else if a.rows >= 0 && a.rows < warnRows {
		f.Text = append(f.Text, fmt.Sprintf("Quick at %s rows, but no index serves the condition: every row the table gains is read on every call.", about(a.rows)))
	} else {
		f.Text = append(f.Text, "No index serves the condition, so every row is read and checked, on every call.")
	}
	why, fix := j.whyNot(a, cs, or)
	f.Text = append(f.Text, why...)
	f.Fix = fix
	if fix != "" && kept > 0.3 && a.rows >= smallTable {
		f.Fix = ""
		f.Text = append(f.Text, fmt.Sprintf("About %s of the rows match: an index would not help much, since most of the table is wanted.", percent(kept)))
	}
	j.add(f)
}

func percent(f float64) string {
	switch {
	case f < 0:
		return "many"
	case f > 0 && f < 0.01:
		return "under 1%"
	}
	return fmt.Sprintf("%.0f%%", 100*f)
}

// smallInner says a nested read is of a table so small that repeating it
// costs little.
func (j *judge) smallInner(a *access) bool {
	return a.read >= 0 && j.minor(a) && a.read < warnRows && a.times > 1
}

// nestedScan judges a whole table read once per row of another.
func (j *judge) nestedScan(a *access, f Finding, filter, alt string) {
	name := j.name(a)
	f.Growth = product
	f.Title = fmt.Sprintf("Reads all of %s again for each row before it", name)
	if a.read >= 0 && a.times > 1 {
		f.Title = fmt.Sprintf("Reads all of %s about %s times", name, about(a.times))
	}
	if a.read >= 0 {
		f.Text = append(f.Text, fmt.Sprintf("Once for each row of the other side of the join or the outer query: about %s rows read in all.", about(a.read)))
	}
	if alt != "" && a.rows < warnRows {
		f.Level, f.Growth = Good, matches
		f.Title = fmt.Sprintf("Reads all of %s while it is small; %s can take over", name, alt)
		f.Text = []string{fmt.Sprintf("%s fits the join, and the planner can switch to it as the table grows.", alt)}
		j.add(f)
		return
	}
	f.Level = max(Warn, grade(a.read))
	f.Text = append(f.Text, "Both tables growing multiplies the work: twice the rows in each is four times the reading.")
	cs, _ := conds(filter, j.d, a.t, a.alias)
	if jc, _ := conds(a.joinCond, j.d, a.t, a.alias); len(jc) > 0 {
		cs = append(cs, jc...)
	}
	if fix := j.index(a, cs); fix != "" {
		f.Fix = fix
		f.Text = append(f.Text, "An index on the columns compared turns each of those reads into a lookup.")
	}
	j.add(f)
}

// unfiltered judges a table read with no condition on it.
func (j *judge) unfiltered(a *access, f Finding, alt string, stops bool) {
	name := j.name(a)
	if stops {
		f.Level, f.Growth = Good, Flat
		f.Title = fmt.Sprintf("Reads %s until the LIMIT is met", name)
		f.Text = append(f.Text, "Nothing filters or sorts the rows first, so it stops after the first ones.")
		if j.words.order == "" && j.words.limit >= 0 {
			f.Text = append(f.Text, "Without an ORDER BY, which rows those are is up to the database, and can change between calls.")
		}
		if a.read >= warnRows {
			f.Level, f.Growth = grade(a.read), pages
		}
		j.add(f)
		return
	}
	f.Growth = wholeSize
	f.Title = j.allOf(a)
	if a.n.Kind != plan.SeqScan && a.rows >= 0 {
		f.Title = fmt.Sprintf("Reads all of %s, %s rows", indexName(a.n), about(a.rows))
	}
	f.Level = grade(a.read)
	switch {
	case j.minor(a):
		f.Level = Info
		f.Text = append(f.Text, "The table is small beside the others this reads: harmless unless it grows.")
		j.add(f)
		return
	case a.joinCond != "" && a.other >= 0 && a.other*10 < a.rows:
		// A few rows joined to a whole table: the join column wants an index.
		cs, _ := conds(a.joinCond, j.d, a.t, a.alias)
		f.Text = append(f.Text, fmt.Sprintf("The other side of the join has only about %s %s, so most of what is read here is thrown away.", about(a.other), rowsWord(a.other)))
		if alt != "" && a.rows < warnRows {
			f.Level, f.Growth = Good, matches
			f.Title = fmt.Sprintf("Reads all of %s while it is small; %s can take over", name, alt)
			f.Text = []string{fmt.Sprintf("%s fits the join, and the planner can switch to it as the table grows.", alt)}
		} else if alt == "" {
			f.Level = max(f.Level, Warn)
			f.Fix = j.index(a, cs)
			if f.Fix != "" {
				f.Text = append(f.Text, "With an index on the join column it would look up only the rows it needs.")
			}
		}
		j.add(f)
		return
	}
	f.Text = append(f.Text, "Nothing narrows it, so no index can make it read less, and the cost follows the table's size.")
	f.Level = max(f.Level, Warn)
	if j.words.total {
		f.Text = append(f.Text, "To answer a total on every request, keep it ready: a summary table, a materialized view refreshed now and then, or a cache in the app.")
	}
	j.add(f)
}

// indexed judges a table read through an index.
func (j *judge) indexed(a *access, f Finding, filter string) {
	name, ix := j.name(a), indexName(a.n)
	one := j.one(a)
	if strings.Contains(strings.ToUpper(a.n.Get("using")), "AUTOMATIC") {
		f.Level, f.Growth = Warn, wholeSize
		f.Title = fmt.Sprintf("Builds an index on %s for this call, then drops it", name)
		f.Text = append(f.Text, "SQLite found no index for the join, so it reads the whole table to make one, every time the query runs.")
		cs, _ := tokenConds(j.words.where, a.t, a.alias, 0)
		f.Fix = j.index(a, cs)
		j.add(f)
		return
	}
	f.Level, f.Growth = Good, matches
	switch {
	case one && a.times <= 1 && !a.nested:
		f.Growth = Flat
		f.Title = fmt.Sprintf("Finds one row of %s by %s", name, ix)
		f.Text = append(f.Text, "One walk down the index: as quick with a thousand times the rows.")
	case one:
		f.Title = fmt.Sprintf("Looks up %s by %s for each row joined", name, ix)
		f.Text = append(f.Text, "One row each time. What grows is how many rows drive it.")
	default:
		f.Title = fmt.Sprintf("Finds rows of %s by %s", name, ix)
		if a.read >= 0 {
			f.Title = fmt.Sprintf("Finds about %s %s of %s by %s", about(a.read), rowsWord(a.read), name, ix)
		}
		f.Text = append(f.Text, "It reads only the rows that match, so it grows with them, not with the table.")
		if a.read < 0 {
			f.Text = append(f.Text, "The plan does not say how many that is: a wide range can be most of the table.")
		}
	}
	if g := grade(a.read); g >= Warn {
		f.Level = g
		f.Text = append(f.Text, fmt.Sprintf("That is about %s rows on every call: an index makes finding them quick, but each still has to be read.", about(a.read)))
	}
	if filter != "" && a.n.Get("filter") != "" {
		f.Text = append(f.Text, "It also checks a condition the index does not hold, on every row found: "+a.n.Get("filter"))
	}
	j.add(f)
}

// whyNot says why no index serves the conditions, and the one that would.
func (j *judge) whyNot(a *access, cs []cond, or bool) (why []string, fix string) {
	if or {
		return []string{"The condition has an OR: one index cannot serve both sides. Each side needs its own, or a UNION of two queries."}, ""
	}
	fix = j.index(a, cs)
	for _, c := range cs {
		switch c.kind {
		case inside:
			if c.wrong != "" {
				why = append(why, fmt.Sprintf("%s is cast to %s before it is compared, so an index on it does not apply. Pass a value of the column's own type instead.", c.col, c.wrong))
				continue
			}
			why = append(why, fmt.Sprintf("%s is inside %s, so a plain index on it does not apply.", c.col, c.expr))
			if c.fn == "lower" || c.fn == "upper" {
				if fix == "" {
					e := c.fn + "(" + db.QuoteIfNeeded(j.d, c.col) + ")"
					if j.d == sqltext.MySQL {
						e = "(" + e + ")"
					}
					fix = j.createIndex(a.t, []string{c.fn, c.col}, []string{e})
				}
				why = append(why, "An index on the expression itself does.")
			} else {
				why = append(why, "Compare the bare column with a range instead: for a date, col >= the start AND col < the end.")
			}
		case suffix:
			text := fmt.Sprintf("The pattern on %s can match anywhere in the text, and a B-tree only finds how a value starts.", c.col)
			if j.d == sqltext.Postgres {
				text += " A trigram index can: CREATE EXTENSION pg_trgm, then CREATE INDEX … USING gin (" + db.QuoteIfNeeded(j.d, c.col) + " gin_trgm_ops)."
			} else if j.d == sqltext.MySQL {
				text += " For words, a FULLTEXT index with MATCH … AGAINST can."
			}
			why = append(why, text)
		case unequal:
			why = append(why, fmt.Sprintf("The condition on %s says what not to match: that usually leaves most rows, which no index narrows.", c.col))
		}
	}
	return why, fix
}

// index is the CREATE INDEX for conditions: those compared for equality
// first, then one range. "" when none can lead it, or one exists already.
func (j *judge) index(a *access, cs []cond) string {
	cols, exprs := j.indexColumns(a, cs)
	eq := 0
	for _, c := range cols {
		for _, x := range cs {
			if x.col == c && x.kind == equal {
				eq++
				break
			}
		}
	}
	if len(cols) == 0 || a.t == nil || leads(a.t, cols, eq) {
		return ""
	}
	return j.createIndex(a.t, cols, exprs)
}

func (j *judge) indexColumns(a *access, cs []cond) (cols, exprs []string) {
	seen := map[string]bool{}
	for _, want := range []condKind{equal, between} {
		for _, c := range cs {
			if c.kind != want || seen[c.col] || len(cols) >= 3 || c.join && !a.nested && a.joinCond == "" {
				continue
			}
			seen[c.col] = true
			e := db.QuoteIfNeeded(j.d, c.col)
			if c.like && j.d == sqltext.Postgres {
				e += " text_pattern_ops" // else only the C collation serves LIKE
			}
			cols, exprs = append(cols, c.col), append(exprs, e)
			if want == between {
				break
			}
		}
	}
	return cols, exprs
}

// leads says whether an index of t starts with cols: the first eq of them
// in any order, the rest as given.
func leads(t *db.Table, cols []string, eq int) bool {
	for _, ix := range t.Indexes {
		if len(ix.Columns) < len(cols) || ix.Partial {
			continue
		}
		at := make([]string, len(cols))
		have := map[string]bool{}
		for i := range cols {
			at[i] = strings.ToLower(strings.Trim(ix.Columns[i], "`\""))
			have[at[i]] = have[at[i]] || i < eq
		}
		all := true
		for i, c := range cols {
			c = strings.ToLower(c)
			all = all && (i < eq && have[c] || i >= eq && at[i] == c)
		}
		if all {
			return true
		}
	}
	return false
}

// createIndex writes the statement; MySQL and SQLite need a name for it.
func (j *judge) createIndex(t *db.Table, cols, exprs []string) string {
	if t == nil {
		return ""
	}
	table := db.QuoteIfNeeded(j.d, t.Name)
	if t.Schema != "" && t.Schema != j.cat.Current && j.d != sqltext.SQLite {
		table = db.QuoteIfNeeded(j.d, t.Schema) + "." + table
	}
	name := ""
	if j.d != sqltext.Postgres {
		n := strings.ToLower(t.Name + "_" + strings.Join(cols, "_"))
		if r := []rune(n); len(r) > 60 {
			n = string(r[:60])
		}
		name = db.QuoteIfNeeded(j.d, n) + " "
	}
	return "CREATE INDEX " + name + "ON " + table + " (" + strings.Join(exprs, ", ") + ");"
}

// sorts judges the sorting of rows of which only the first are wanted.
func (j *judge) sorts() {
	if j.words.limit < 0 || j.rep.Write != "" {
		return
	}
	for _, n := range j.f.Plan.Nodes {
		temp := strings.HasPrefix(n.Op, "USE TEMP B-TREE FOR ORDER BY") || strings.HasPrefix(n.Op, "USE TEMP B-TREE FOR LAST")
		if n.Kind != plan.Sort && !temp || strings.HasPrefix(n.Op, "Incremental") {
			continue
		}
		rows := -1.0
		if len(n.Children) > 0 {
			rows = n.Children[0].EstRows
		}
		// Only a sort of one table's rows can be saved by an index.
		var a *access
		if len(j.acc) == 1 {
			a = j.acc[0]
			if condition(a.n) == "" && j.filter(a) != "" {
				rows = j.keeps(a)
			}
		}
		keys := n.Get("sort key")
		if v := n.Get("sort"); v != "" {
			keys, _, _ = strings.Cut(v, ", limit input")
		}
		if temp {
			keys = j.words.order
		}
		f := Finding{Topic: "sort", Level: Info, Growth: matches}
		f.Title = "Sorts every matching row to return the first ones"
		if rows >= 0 {
			f.Title = fmt.Sprintf("Sorts about %s %s to return the first %s", about(rows), rowsWord(rows), about(max(1, j.words.limit)))
			f.Level = grade(rows)
		}
		if a != nil && a.t != nil {
			if cols, desc := sortKeys(keys, j.d, a.t, a.alias); len(cols) > 0 {
				j.sortIndex(a, &f, cols, desc)
			}
		}
		j.add(f)
		return
	}
}

// sortIndex offers one index for the filter and the order, in place of one
// for the filter alone.
func (j *judge) sortIndex(a *access, f *Finding, cols []string, desc []bool) {
	if j.f.Alt != nil && j.d == sqltext.Postgres {
		sorts := false
		for _, n := range j.f.Alt.Nodes {
			sorts = sorts || n.Kind == plan.Sort
		}
		if !sorts {
			f.Level = Good
			f.Text = append(f.Text, "An index gives this order, and the planner can switch to it as the table grows.")
			return
		}
	}
	src := j.filter(a)
	if src == "" {
		src = condition(a.n)
	}
	if bar := condition(a.n); bar != "" && a.n.Get("filter") != "" {
		src = "(" + a.n.Get("filter") + ") AND (" + bar + ")"
	}
	cs, or := conds(src, j.d, a.t, a.alias)
	var names, exprs []string
	seen := map[string]bool{}
	for _, c := range cs {
		if c.kind == equal && !c.join && !seen[c.col] && len(names) < 3 {
			seen[c.col] = true
			names, exprs = append(names, c.col), append(exprs, db.QuoteIfNeeded(j.d, c.col))
		}
	}
	eq := len(names)
	mixed := false
	for _, d := range desc {
		mixed = mixed || d != desc[0]
	}
	for i, c := range cols {
		if seen[c] {
			continue
		}
		seen[c] = true
		e := db.QuoteIfNeeded(j.d, c)
		if mixed && desc[i] { // all one way, the index is read backwards instead
			e += " DESC"
		}
		names, exprs = append(names, c), append(exprs, e)
	}
	if or || leads(a.t, names, eq) {
		return
	}
	fix := j.createIndex(a.t, names, exprs)
	f.Fix = fix
	f.Text = append(f.Text, "With an index that holds the filter's columns and then the ORDER BY's, the rows come out in order and the LIMIT stops after the first ones: no sort, and nothing read to be thrown away.")
	if a.rows >= 0 && a.rows < warnRows && a.n.Kind == plan.SeqScan {
		f.Level = max(f.Level, Warn)
	}
	for i := range j.rep.Findings { // one index, not two
		if r := &j.rep.Findings[i]; r.Topic == j.name(a) && r.Fix != "" {
			r.Fix = fix
			r.Text = append(r.Text, "This index serves the ORDER BY as well.")
		}
	}
}

// cross finds joins without a condition.
func (j *judge) cross() {
	for _, n := range j.f.Plan.Nodes {
		if len(n.Children) != 2 {
			continue
		}
		low := strings.ToLower(n.Op)
		found := n.Kind == plan.HashJoin && strings.Contains(low+strings.ToLower(n.On), "no condition")
		if n.Kind == plan.NestedLoop && j.d == sqltext.Postgres && n.Op == "Nested Loop" && n.Get("join filter") == "" {
			in := n.Children[1]
			for in.Kind == plan.TempTable && len(in.Children) == 1 {
				in = in.Children[0]
			}
			found = reads(in) && condition(in) == "" && in.Get("filter") == ""
		}
		l, r := estimate(n.Children[0]), estimate(n.Children[1])
		if !found || l <= 1 || r <= 1 {
			continue
		}
		j.add(Finding{Level: max(Warn, grade(l*r)), Topic: "join", Growth: product,
			Title: fmt.Sprintf("Pairs every row with every row: about %s", about(l*r)),
			Text:  []string{"Two of the tables have no condition that joins them, so each row of one is paired with each of the other. If that is not meant, an ON or WHERE condition is missing."}})
		return
	}
}

// estimate is n's rows, or those of the one step below when it gives none.
func estimate(n *plan.Node) float64 {
	for n.EstRows < 0 && len(n.Children) == 1 {
		n = n.Children[0]
	}
	return n.EstRows
}

// only is the one table in the outer FROM, or nil when it joins several.
func (j *judge) only() *db.Table {
	var b strings.Builder
	depth := 0
	for _, t := range sqltext.Lex(j.stmt, j.d) {
		switch {
		case t.Text == "(":
			depth++
			b.WriteString(" ( ")
		case t.Text == ")":
			depth--
			b.WriteString(" ) ")
		case depth == 0 && t.Text == ",":
			b.WriteString(" , ")
		case depth == 0:
			b.WriteString(t.Text)
		}
	}
	refs := complete.Refs(j.cat, j.d, b.String())
	j.outer = map[string]bool{}
	for _, r := range refs {
		j.outer[strings.ToLower(r.Alias)] = true
	}
	if len(refs) != 1 || refs[0].Table.IsView() || sqltext.HasWord(j.stmt, "JOIN", j.d) || len(j.words.made) > 0 || sqltext.HasWord(j.stmt, "UNION", j.d) {
		return nil
	}
	return refs[0].Table
}

// result judges how many rows go back to the app.
func (j *judge) result() {
	if j.rep.Write != "" || j.f.Plan == nil || j.f.Plan.Root == nil {
		return
	}
	root := j.f.Plan.Root
	returns := root.EstRows
	if len(j.acc) == 1 && condition(j.acc[0].n) == "" && !j.words.group && j.d == sqltext.MySQL && j.filter(j.acc[0]) != "" {
		returns = j.keeps(j.acc[0])
	}
	if j.words.total {
		returns = 1
	}
	if j.words.limit > 0 && (returns < 0 || returns > j.words.limit) {
		returns = j.words.limit
	}
	if t := j.only(); t != nil && j.size(t) >= 0 {
		returns = min(returns, j.size(t)) // subqueries only narrow it
	}
	whole := -1.0 // the biggest table read whole, with nothing narrowing it
	for _, a := range j.acc {
		if condition(a.n) == "" && j.filter(a) == "" && !j.minor(a) && !a.nested && j.outer[strings.ToLower(a.alias)] {
			whole = max(whole, a.rows)
		}
	}
	if returns < 0 && whole >= 0 && !j.words.group && len(j.acc) == 1 {
		returns = whole
	}
	j.rep.Returns = returns
	f := Finding{Topic: "result", Growth: matches, Level: grade(returns)}
	switch {
	case j.words.limit >= 0 || j.words.total:
		if returns < warnRows {
			return
		}
	case returns >= warnRows:
	case whole >= 0 && (returns < 0 && len(j.outer) == 1 || returns >= 50) && !j.words.group:
		f.Level, f.Growth = Warn, wholeSize
	default:
		return
	}
	f.Title = "No LIMIT: the response grows with the table"
	if returns >= warnRows {
		f.Title = fmt.Sprintf("Returns about %s rows in one go", about(returns))
	}
	f.Text = []string{"Every row is sent to the app, held in its memory, and often turned into JSON: that usually costs more than the query.",
		"Return a page at a time (ORDER BY a unique key, with a LIMIT), or stream the rows if the job really needs them all."}
	j.add(f)
}

func (j *judge) offset() {
	if j.words.offset < 0 {
		return
	}
	f := Finding{Topic: "offset", Level: Info, Growth: pages, Title: "OFFSET reads the rows it skips"}
	if j.words.offset >= 1 {
		f.Title = fmt.Sprintf("OFFSET reads and throws away %s %s first", about(j.words.offset), rowsWord(j.words.offset))
	}
	if j.words.offset >= smallTable {
		f.Level = max(Warn, grade(j.words.offset))
	}
	f.Text = []string{"Page 1 is quick, and each later page reads all those before it: the last pages are the slowest.",
		"To page by key instead, pass the last row's sort key and ask for what follows: WHERE (created_at, id) < (:last_created_at, :last_id) ORDER BY created_at DESC, id DESC LIMIT 20. With an index on those columns every page costs the same."}
	j.add(f)
}

// write judges what a write locks and sets off.
func (j *judge) write() {
	verb := j.rep.Write
	if verb == "" {
		if sqltext.Classify(j.stmt, j.d).Writes {
			j.add(Finding{Level: Info, Topic: "write", Title: "Writes inside its WITH", lead: true, Text: []string{
				"The INSERT, UPDATE or DELETE in the WITH runs to the end whatever the outer query reads. This report covers how it finds its rows, but not its locks, foreign keys or triggers: check it on its own for those."}})
		}
		if j.words.lock {
			f := Finding{Topic: "locks", Level: Info, Title: "Locks the rows it returns", Text: []string{
				"FOR UPDATE or FOR SHARE holds them until the transaction ends: others who want to change them wait. Keep the transaction short, and lock rows in one order everywhere to avoid deadlocks."}}
			j.add(f)
		}
		return
	}
	t := targetTable(j.cat, j.d, j.stmt)
	name := sqltext.Target(j.stmt, j.d)
	if t != nil {
		name = t.Name
	}
	rows := j.written(t)
	j.rep.Returns = rows
	size := j.size(t)
	info := sqltext.Classify(j.stmt, j.d)
	f := Finding{Topic: "locks", Growth: matches}
	act := map[string]string{"INSERT": "Inserts", "UPDATE": "Updates", "DELETE": "Deletes", "MERGE": "Merges", "REPLACE": "Replaces"}[verb]
	f.Title = act + " rows of " + name
	if rows >= 0 {
		f.Title = fmt.Sprintf("%s about %s %s of %s", act, about(rows), rowsWord(rows), name)
	}
	f.Level = grade(rows)
	if strings.Contains(info.Danger, "WHERE") {
		f.Level = max(Warn, grade(size))
		f.Title = fmt.Sprintf("Has no WHERE: %s every row of %s", strings.ToLower(act), name)
		f.Growth, f.lead = wholeSize, true
	}
	adds := verb == "INSERT" || verb == "REPLACE"
	switch j.d {
	case sqltext.Postgres:
		if adds {
			f.Text = append(f.Text, fmt.Sprintf("It takes a ROW EXCLUSIVE lock on %s: others read and write it meanwhile, but ALTER TABLE and CREATE INDEX wait.", name))
		} else {
			f.Text = append(f.Text, fmt.Sprintf("It takes a ROW EXCLUSIVE lock on %s, and locks each row it changes until the transaction ends. Others can read those rows; anyone changing them waits.", name))
		}
	case sqltext.MySQL:
		if adds {
			f.Text = append(f.Text, "The new rows stay locked until the transaction ends.")
			break
		}
		f.Text = append(f.Text, "InnoDB locks every row it reads to find the ones to change, not only those it changes, until the transaction ends.")
		for _, a := range j.acc {
			if a.t == t && condition(a.n) == "" {
				f.Level = max(f.Level, Warn, grade(size))
				f.Title = fmt.Sprintf("Locks every row of %s", name)
				f.Growth = wholeSize
				f.Text = append(f.Text, "No index narrows the search, so that is the whole table: every other write to it waits until this commits.")
			}
		}
	default:
		f.Text = append(f.Text, "SQLite lets one connection write at a time: every other write to the file waits until this commits.")
	}
	if !adds && rows >= warnRows {
		f.Text = append(f.Text, "That is many rows to hold locked at once. Change them in batches of a few thousand, each in its own transaction.")
	}
	j.add(f)
	if t == nil {
		return
	}
	j.foreignKeys(t, verb)
	j.upkeep(t, verb)
}

// written estimates the rows the statement writes; -1 when unknown.
func (j *judge) written(t *db.Table) float64 {
	p := j.f.Plan
	if p == nil || p.Root == nil {
		return -1
	}
	if strings.Contains(sqltext.Classify(j.stmt, j.d).Danger, "WHERE") && t != nil {
		return j.size(t)
	}
	for _, n := range p.Nodes {
		if n.Kind == plan.Modify && len(n.Children) > 0 {
			return estimate(n.Children[0])
		}
	}
	for _, a := range j.acc {
		if a.t != t {
			continue
		}
		if j.one(a) {
			return 1
		}
		if condition(a.n) == "" {
			return j.keeps(a)
		}
		return a.n.EstRows
	}
	return -1
}

// foreignKeys judges what a delete sets off in the tables that reference
// t.
func (j *judge) foreignKeys(t *db.Table, verb string) {
	if verb != "DELETE" && verb != "REPLACE" {
		return
	}
	for _, fk := range t.Refs {
		child := j.cat.Table(fk.Schema, fk.Table)
		if child == nil {
			continue
		}
		f := Finding{Topic: child.Name, Growth: matches, Level: Info}
		does := ""
		switch fk.OnDelete {
		case "CASCADE":
			does = fmt.Sprintf("ON DELETE CASCADE: the rows of %s that reference a deleted row are deleted too, and locked.", child.Name)
			f.Title = fmt.Sprintf("Deletes the rows of %s that reference it too", child.Name)
		case "SET NULL", "SET DEFAULT":
			does = fmt.Sprintf("ON DELETE %s: the rows of %s that reference a deleted row are updated, and locked.", fk.OnDelete, child.Name)
			f.Title = fmt.Sprintf("Updates the rows of %s that reference it", child.Name)
		default:
			does = fmt.Sprintf("The delete fails if a row of %s still references the one deleted.", child.Name)
			f.Title = fmt.Sprintf("Checks that no row of %s references it", child.Name)
		}
		f.Text = append(f.Text, does)
		if !leads(child, fk.Columns, len(fk.Columns)) {
			size := j.size(child)
			hidden := " The plan does not show this."
			if j.d == sqltext.SQLite {
				hidden = ""
			}
			f.Level, f.Growth = max(Warn, grade(size)), wholeSize
			f.Title = fmt.Sprintf("Each row deleted reads all of %s", child.Name)
			f.Text = append([]string{fmt.Sprintf("%s.%s references %s and has no index, so finding its rows means reading the whole table (%s rows), once per row deleted.%s",
				child.Name, strings.Join(fk.Columns, ", "), t.Name, about(size), hidden)}, f.Text...)
			exprs := make([]string, len(fk.Columns))
			for i, c := range fk.Columns {
				exprs[i] = db.QuoteIfNeeded(j.d, c)
			}
			f.Fix = j.createIndex(child, fk.Columns, exprs)
		}
		j.add(f)
	}
}

// upkeep says what each row written costs beyond the row: indexes and
// triggers.
func (j *judge) upkeep(t *db.Table, verb string) {
	var ixs []string
	set := map[string]bool{}
	for i, tk := range j.words.set {
		if i+1 < len(j.words.set) && j.words.set[i+1].Text == "=" {
			set[strings.ToLower(sqltext.Ident(tk))] = true
		}
	}
	for _, ix := range t.Indexes {
		if ix.Name == "rowid" { // SQLite: the table itself
			continue
		}
		if verb == "UPDATE" {
			touched := false
			for _, c := range ix.Columns {
				touched = touched || set[strings.ToLower(strings.Trim(c, "`\""))]
			}
			if !touched {
				continue
			}
		}
		ixs = append(ixs, ix.Name)
	}
	if verb != "DELETE" && len(ixs) > 0 {
		n := "an index"
		if len(ixs) > 1 {
			n = fmt.Sprintf("%d indexes", len(ixs))
		}
		f := Finding{Topic: "indexes", Level: Info, Growth: matches, Title: "Each row written also updates " + n,
			Text: []string{strings.Join(ixs, ", ") + "."}}
		if verb == "UPDATE" && j.d == sqltext.Postgres {
			f.Text = append(f.Text, "Changing an indexed column rules out PostgreSQL's cheap in-page update (HOT): every index of the table gets a new entry, not only these.")
		}
		j.add(f)
	}
	if len(j.f.Triggers) > 0 {
		j.add(Finding{Topic: "triggers", Level: Info, Growth: matches, Title: "Fires " + strings.Join(j.f.Triggers, ", "),
			Text: []string{"What a trigger does is not in the plan, so its cost is not in this report. ctrl+r previews the write and shows the rows it changes elsewhere."}})
	}
}

func (j *judge) caveats() {
	var big *access
	for _, a := range j.acc {
		if big == nil || a.rows > big.rows {
			big = a
		}
	}
	if big != nil && big.rows >= 0 && big.rows < smallTable {
		j.rep.Small = true
		j.rep.Caveats = append(j.rep.Caveats, fmt.Sprintf("The tables here are small (%s, the biggest read, has %s %s), so this judges what the indexes can serve, not today's speed. Check it against a database of production's size too.",
			j.name(big), about(big.rows), rowsWord(big.rows)))
	}
	var names []string
	for _, t := range j.f.Unanalyzed {
		names = append(names, t.Name)
	}
	if len(names) > 0 {
		j.rep.Caveats = append(j.rep.Caveats, fmt.Sprintf("PostgreSQL has no statistics for %s: the row counts are guesses until ANALYZE runs.", strings.Join(names, ", ")))
	}
	switch {
	case j.d == sqltext.SQLite:
		j.rep.Caveats = append(j.rep.Caveats, "SQLite's plans give no row estimates: rows are counted from the tables where that is possible.")
	case j.d == sqltext.MySQL && j.guessed():
		j.rep.Caveats = append(j.rep.Caveats, "Nothing ran, and MySQL has no statistics for a column without an index or a histogram: it assumes a fixed share of the rows match, such as 10% for =.")
	default:
		j.rep.Caveats = append(j.rep.Caveats, "Nothing ran: the rows are the planner's estimates, for the values given. Another value can match far more.")
	}
}

// guessed says whether a table is filtered without an index's help.
func (j *judge) guessed() bool {
	for _, a := range j.acc {
		if condition(a.n) == "" && j.filter(a) != "" {
			return true
		}
	}
	return false
}

// keyMissed says whether MySQL ended its plan at a unique key no row has.
func (j *judge) keyMissed() bool {
	found := false
	var walk func(n *plan.Node)
	walk = func(n *plan.Node) {
		found = found || strings.Contains(strings.ToLower(fmt.Sprint(n.Op, n.On, n.Details)), "no matching row in const table")
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, p := range []*plan.Plan{j.f.Plan, j.f.Alt} {
		if j.d == sqltext.MySQL && p != nil && p.Root != nil {
			walk(p.Root)
		}
	}
	return found
}

func (j *judge) finish() {
	r := j.rep
	if len(j.acc) == 0 && len(j.refs) > 0 && j.d != sqltext.Postgres && r.Write != "INSERT" && r.Write != "REPLACE" {
		if j.keyMissed() {
			if len(j.refs) == 1 {
				j.add(Finding{Level: Good, Topic: j.refs[0].Alias, Title: "Looks up one row of " + j.refs[0].Table.Name + " by a unique key", Growth: Flat,
					Text: []string{"MySQL looked while planning, and no row has that key now: there is nothing to read."}})
			} else {
				j.add(Finding{Level: Warn, Topic: "plan", Title: "The plan stops at a key that no row has",
					Text: []string{"MySQL looks up a unique key while planning. It found no row, so it did not plan the other tables, and they cannot be judged. Check with a value that exists."}})
			}
		} else {
			// No news is not good news.
			j.add(Finding{Level: Warn, Topic: "plan", Title: "The plan does not show how the tables are read",
				Text: []string{"The database answered without naming a step that reads them: the condition can never be true, or its EXPLAIN leaves it out. So this cannot say the statement is cheap."}})
		}
	}
	sort.SliceStable(r.Findings, func(a, b int) bool {
		x, y := r.Findings[a], r.Findings[b]
		return x.Level > y.Level || x.Level == y.Level && x.lead && !y.lead
	})
	if len(r.Findings) > 0 && r.Findings[0].Level >= Warn {
		top := r.Findings[0]
		r.Verdict, r.Headline = top.Level, top.Title+"."
		return
	}
	r.Verdict = Good
	switch {
	case r.Write != "":
		r.Headline = "Finds the rows it writes through indexes, and locks few."
		if r.Write == "INSERT" || r.Write == "REPLACE" {
			r.Headline = "A plain insert: its cost stays the same as the table grows."
		}
	case len(j.acc) == 0:
		r.Headline = "Reads no tables."
	case r.Reads >= 0:
		r.Headline = fmt.Sprintf("Reads about %s %s to answer.", about(r.Reads), rowsWord(r.Reads))
	default:
		r.Headline = "Finds its rows through indexes; how many, the plan does not say."
	}
}
