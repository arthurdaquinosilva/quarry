package plan

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// FromMySQLTree reads MySQL's EXPLAIN ANALYZE, or EXPLAIN FORMAT=TREE,
// text: one "-> step" per line, indented four spaces a level.
func FromMySQLTree(text string) (*Plan, error) {
	type open struct {
		n      *Node
		indent int
	}
	var stack []open
	p := &Plan{Source: "MySQL EXPLAIN FORMAT=TREE"}
	for _, line := range strings.Split(text, "\n") {
		trim := strings.TrimLeft(line, " ")
		if !strings.HasPrefix(trim, "->") {
			if strings.TrimSpace(line) != "" && len(stack) > 0 {
				// A step's text that wrapped onto another line.
				top := stack[len(stack)-1].n
				top.On = strings.TrimSpace(top.On + " " + strings.TrimSpace(line))
			}
			continue
		}
		indent := len(line) - len(trim)
		n := mysqlStep(strings.TrimSpace(trim[2:]))
		if n.Analyzed {
			p.Analyzed = true
		}
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		if len(stack) >= maxDepth {
			return nil, errors.New("the plan is nested too deep")
		}
		if len(stack) == 0 {
			if p.Root != nil {
				// A second top-level step: hang both under one root.
				p.Root = &Node{Op: "Plan", EstRows: -1, Cost: -1, Removed: -1, Children: []*Node{p.Root}}
				p.Root.Children = append(p.Root.Children, n)
			} else {
				p.Root = n
			}
		} else {
			parent := stack[len(stack)-1].n
			parent.Children = append(parent.Children, n)
		}
		stack = append(stack, open{n, indent})
	}
	if p.Root == nil {
		return nil, errors.New("the plan has no steps")
	}
	if p.Analyzed {
		p.Source = "MySQL EXPLAIN ANALYZE"
	}
	p.Root = mysqlFilters(p.Root)
	return p.finish(), nil
}

var (
	reCost   = regexp.MustCompile(`\(cost=([0-9.e+]+)(?:\.\.([0-9.e+]+))? rows=([0-9.e+]+)\)`)
	reActual = regexp.MustCompile(`\(actual time=([0-9.e+]+)\.\.([0-9.e+]+) rows=([0-9.e+]+) loops=([0-9.e+]+)\)`)
	reNever  = regexp.MustCompile(`\(never executed\)`)
)

func atof(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// mysqlStep reads one step: "Index lookup on o using customer_id
// (customer_id=c.id)  (cost=10.1 rows=40.6) (actual time=… rows=40 loops=1250)".
func mysqlStep(s string) *Node {
	n := &Node{EstRows: -1, Cost: -1, Removed: -1}
	if m := reCost.FindStringSubmatch(s); m != nil {
		n.Cost = atof(m[len(m)-2])
		if m[2] == "" {
			n.Cost = atof(m[1])
		}
		n.EstRows = atof(m[3])
	}
	if m := reActual.FindStringSubmatch(s); m != nil {
		n.Analyzed = true
		n.Rows, n.Loops = atof(m[3]), atof(m[4])
		n.Time = atof(m[2]) * n.Loops
	} else if reNever.MatchString(s) {
		n.Analyzed = true
	}
	// The text before the numbers names the step.
	cut := len(s)
	for _, re := range []*regexp.Regexp{reCost, reActual, reNever} {
		if loc := re.FindStringIndex(s); loc != nil && loc[0] < cut {
			cut = loc[0]
		}
	}
	text := strings.TrimSpace(s[:cut])
	op, rest := text, ""
	switch {
	case strings.Contains(text, ": "):
		op, rest = cutAt(text, ": ")
		n.detail(strings.ToLower(op), rest)
	case strings.Contains(text, " on "):
		op, rest = cutAt(text, " on ")
		n.On = rest
	}
	n.Op = op
	low := strings.ToLower(text)
	switch {
	case strings.HasPrefix(low, "aggregate"), strings.HasPrefix(low, "group aggregate"), strings.HasPrefix(low, "stream results"):
		n.Kind = Aggregate
	case strings.HasPrefix(low, "table scan on <temporary>"), strings.HasPrefix(low, "materialize"),
		strings.Contains(low, "temporary table"):
		n.Kind = TempTable
	case strings.HasPrefix(low, "table scan"):
		n.Kind = SeqScan
	case strings.HasPrefix(low, "covering index"):
		n.Kind = IndexOnly
	case strings.HasPrefix(low, "single-row index lookup"), strings.HasPrefix(low, "constant row"):
		n.Kind = Lookup
	case strings.HasPrefix(low, "index "):
		n.Kind = IndexScan
	case strings.HasPrefix(low, "nested loop"):
		n.Kind = NestedLoop
	case strings.Contains(low, "hash join"):
		n.Kind = HashJoin
	case strings.HasPrefix(low, "hash"):
		n.Kind = Hash
	case strings.HasPrefix(low, "sort"):
		n.Kind = Sort
	case strings.HasPrefix(low, "limit"):
		n.Kind = Limit
	case strings.HasPrefix(low, "filter"):
		n.Kind = Filter
	case strings.HasPrefix(low, "insert into"), strings.HasPrefix(low, "update "), strings.HasPrefix(low, "delete from"), strings.HasPrefix(low, "replace into"):
		n.Kind = Modify
	}
	if n.Kind == SeqScan || n.Kind == IndexScan || n.Kind == IndexOnly || n.Kind == Lookup {
		// "o using customer_id (customer_id=c.id)": the table is first.
		rel, _, _ := strings.Cut(n.On, " ")
		n.Relation = rel
		if i := strings.Index(n.On, " ("); i > 0 {
			n.detail("index condition", strings.TrimSuffix(n.On[i+2:], ")"))
			n.On = n.On[:i]
		}
	}
	return n
}

func cutAt(s, sep string) (string, string) {
	a, b, _ := strings.Cut(s, sep)
	return strings.TrimSpace(a), strings.TrimSpace(b)
}

// mysqlFilters folds a Filter over a step that reads a table into that
// step, as PostgreSQL reports it: the rows it kept, and the rows it read
// and dropped.
func mysqlFilters(n *Node) *Node {
	for i, c := range n.Children {
		n.Children[i] = mysqlFilters(c)
	}
	if n.Kind != Filter || len(n.Children) != 1 {
		return n
	}
	c := n.Children[0]
	if c.Kind != SeqScan && c.Kind != IndexScan || len(c.Children) > 0 {
		return n
	}
	if n.Analyzed && c.Analyzed {
		read := c.Rows * max(1, c.Loops)
		kept := n.Rows * max(1, n.Loops)
		c.Rows = n.Rows
		c.Loops = n.Loops
		c.Removed = max(0, read-kept) / max(1, n.Loops)
		c.Time = max(c.Time, n.Time)
	}
	c.EstRows = n.EstRows
	c.detail("filter", n.Get("filter"))
	return c
}

// FromMySQLTable reads MySQL's classic tabular EXPLAIN, which it prints
// for statements the tree format cannot show (UPDATE, DELETE): one row a
// table, in join order.
func FromMySQLTable(cols []string, rows [][]string) (*Plan, error) {
	idx := map[string]int{}
	for i, c := range cols {
		idx[strings.ToLower(c)] = i
	}
	get := func(r []string, k string) string {
		if i, ok := idx[k]; ok && i < len(r) && r[i] != "NULL" {
			return r[i]
		}
		return ""
	}
	if _, ok := idx["type"]; !ok {
		return nil, errors.New("not a MySQL EXPLAIN table")
	}
	p := &Plan{Source: "MySQL EXPLAIN"}
	root := &Node{Op: "Plan", EstRows: -1, Cost: -1, Removed: -1}
	for _, r := range rows {
		t := get(r, "table")
		n := &Node{EstRows: -1, Cost: -1, Removed: -1, On: t, Relation: t}
		if v := get(r, "rows"); v != "" {
			n.EstRows = atof(v)
		}
		switch typ := get(r, "type"); typ {
		case "ALL":
			n.Op, n.Kind = "Table scan", SeqScan
		case "index":
			n.Op, n.Kind = "Full index scan", IndexScan
		case "range":
			n.Op, n.Kind = "Index range scan", IndexScan
		case "ref", "ref_or_null", "fulltext":
			n.Op, n.Kind = "Index lookup", IndexScan
		case "eq_ref", "const", "system":
			n.Op, n.Kind = "Single-row index lookup", Lookup
		default:
			n.Op = typ
		}
		if st := get(r, "select_type"); st != "" && st != "SIMPLE" {
			n.Op = strings.ToUpper(st[:1]) + strings.ToLower(st[1:]) + ": " + n.Op
		}
		n.detail("index", get(r, "key"))
		n.detail("could use", get(r, "possible_keys"))
		n.detail("compared with", get(r, "ref"))
		n.detail("extra", get(r, "extra"))
		if f := get(r, "filtered"); f != "" && atof(f) < 100 {
			n.detail("rows kept", f+"%")
		}
		root.Children = append(root.Children, n)
	}
	if len(root.Children) == 0 {
		return nil, errors.New("the plan has no steps")
	}
	p.Root = root
	if len(root.Children) == 1 {
		p.Root = root.Children[0]
	}
	return p.finish(), nil
}
