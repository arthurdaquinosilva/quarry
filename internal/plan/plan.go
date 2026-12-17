// Package plan reads the plans databases print for EXPLAIN into one
// tree, and explains each step in plain words: what it does, how long it
// took, how far the planner's row estimate was off, and why it may have
// chosen what it did (a sequential scan over an index, a sort on disk).
//
// It reads PostgreSQL's EXPLAIN (FORMAT JSON), with or without ANALYZE
// and BUFFERS; MySQL's EXPLAIN ANALYZE and FORMAT=TREE text, and its
// classic tabular EXPLAIN; and SQLite's EXPLAIN QUERY PLAN. Plans come
// from a database, so the parsers take hostile input: they are fuzzed,
// and never panic.
package plan

import (
	"fmt"
	"strings"
)

// Kind groups operations across databases, for the explanations.
type Kind int

const (
	Other      Kind = iota
	SeqScan         // reads a whole table
	IndexScan       // walks an index, then fetches rows from the table
	IndexOnly       // answers from the index alone
	BitmapScan      // collects matching pages from an index, then reads them in order
	Lookup          // one row by key
	NestedLoop
	HashJoin
	MergeJoin
	Hash
	Sort
	Aggregate
	Limit
	Filter    // MySQL: a filter above the step that reads rows
	TempTable // a temporary table or B-tree
	Modify    // INSERT, UPDATE, DELETE
)

// Level grades a note.
type Level int

const (
	Info Level = iota // what the step does
	Tip               // a way to make it cheaper
	Warn              // something is off: a bad estimate, a spill to disk
)

// Note is one explanation of a step.
type Note struct {
	Level Level
	Text  string
}

// Detail is a labelled fact about a step: "filter", "(status = 'x')".
type Detail struct{ Label, Value string }

// Node is one step of a plan.
type Node struct {
	Op       string // as the database names it: "Seq Scan", "Nested loop inner join"
	On       string // what it reads: "orders o", "orders_pkey on orders"
	Kind     Kind
	Relation string // the table it reads, when it reads one (MySQL and SQLite name its alias)
	Schema   string // the table's schema, when given (PostgreSQL, VERBOSE)
	Alias    string // the table's alias, when given
	Index    string // the index it reads, when given
	Role     string // how the step above uses it: "Outer", "InitPlan", "SubPlan" (PostgreSQL)
	Subplan  string // the name a subquery's plan goes by: "SubPlan 1" (PostgreSQL)
	Details  []Detail

	EstRows  float64 // the planner's estimate, per loop; -1 when not given
	Cost     float64 // the planner's total cost, in its own units; -1 when not given
	Analyzed bool    // the step ran: the actual numbers below are known
	Rows     float64 // rows returned, per loop
	Loops    float64
	Time     float64 // milliseconds in this step and its children, all loops
	Self     float64 // milliseconds in this step alone
	Removed  float64 // rows read and dropped by its filter, per loop; -1 when not known

	Hit, Read, Temp int64 // pages: found in shared buffers, read in, written to temporary files

	Children []*Node
	Notes    []Note
	Depth    int
	// Early is set when a step above may stop reading this one before
	// its end (a LIMIT, a merge join): fewer rows than estimated is then
	// no misestimate.
	Early bool
	// Parallel is set for a step that ran in several processes at once:
	// its loops are the processes.
	Parallel bool

	raw map[string]any // PostgreSQL's fields, for the explanations
}

// Total is the rows over all loops.
func (n *Node) Total() float64 { return n.Rows * max(1, n.Loops) }

// Never reports whether the step was planned but did not run.
func (n *Node) Never() bool { return n.Analyzed && n.Loops == 0 }

// Misestimate is how many times the actual rows differ from the
// estimate (≥ 1), or 0 when not both are known.
func (n *Node) Misestimate() float64 {
	if !n.Analyzed || n.EstRows < 0 || n.Never() {
		return 0
	}
	a, e := max(n.Rows, 1), max(n.EstRows, 1)
	if a > e {
		return a / e
	}
	return e / a
}

// Plan is a whole plan.
type Plan struct {
	Root      *Node
	Nodes     []*Node // every node, depth first, as drawn
	Analyzed  bool
	Planning  float64 // milliseconds, when known
	Execution float64 // milliseconds, when known; else the root's time
	Source    string  // what printed it: "PostgreSQL EXPLAIN ANALYZE", …
	Notes     []Note  // about the whole plan
}

// finish numbers the nodes, works out self times and explains each.
func (p *Plan) finish() *Plan {
	p.Nodes = p.Nodes[:0]
	var walk func(n *Node, depth int)
	walk = func(n *Node, depth int) {
		n.Depth = depth
		p.Nodes = append(p.Nodes, n)
		n.Self = n.Time
		for _, c := range n.Children {
			c.Early = n.Early || n.Kind == Limit || n.Kind == MergeJoin
			walk(c, depth+1)
			n.Self -= c.Time
		}
		n.Self = max(0, n.Self)
	}
	if p.Root != nil {
		walk(p.Root, 0)
		if p.Execution == 0 && p.Analyzed {
			p.Execution = p.Root.Time
		}
	}
	explain(p)
	return p
}

// Hot reports whether n took at least half of the plan's time alone.
func (p *Plan) Hot(n *Node) bool {
	return p.Analyzed && p.Execution > 0 && n.Self >= p.Execution/2 && n.Self > 0.05
}

// Share is the fraction of the plan's time spent in n alone.
func (p *Plan) Share(n *Node) float64 {
	if !p.Analyzed || p.Execution <= 0 {
		return 0
	}
	return min(1, n.Self/p.Execution)
}

func (n *Node) detail(label, value string) {
	if value = strings.TrimSpace(value); value != "" {
		n.Details = append(n.Details, Detail{label, value})
	}
}

// Get returns the detail labelled label, or "".
func (n *Node) Get(label string) string {
	for _, d := range n.Details {
		if d.Label == label {
			return d.Value
		}
	}
	return ""
}

func (n *Node) note(l Level, format string, a ...any) {
	n.Notes = append(n.Notes, Note{l, fmt.Sprintf(format, a...)})
}

// Rows formats a row count for the notes: 1,234,567, or 1.5 for an
// average below ten.
func Rows(v float64) string {
	if v < 10 && v != float64(int64(v)) {
		return fmt.Sprintf("%.1f", v)
	}
	s := fmt.Sprintf("%d", int64(v+0.5))
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Ms formats milliseconds: 0.042 ms, 12.3 ms, 1.24 s.
func Ms(v float64) string {
	switch {
	case v >= 1000:
		return fmt.Sprintf("%.2f s", v/1000)
	case v >= 10:
		return fmt.Sprintf("%.1f ms", v)
	case v >= 1:
		return fmt.Sprintf("%.2f ms", v)
	}
	return fmt.Sprintf("%.3f ms", v)
}

// Pages formats a count of pages of pageSize bytes, with their size.
func Pages(n int64, pageSize int64) string {
	b := n * pageSize
	switch {
	case n == 1:
		return fmt.Sprintf("1 page (%d kB)", b>>10)
	case b >= 1<<30:
		return fmt.Sprintf("%s pages (%.1f GB)", Rows(float64(n)), float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%s pages (%.1f MB)", Rows(float64(n)), float64(b)/(1<<20))
	}
	return fmt.Sprintf("%s pages (%d kB)", Rows(float64(n)), b>>10)
}
