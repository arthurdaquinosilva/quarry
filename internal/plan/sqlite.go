package plan

import (
	"errors"
	"strings"
)

// SQLiteRow is one row of EXPLAIN QUERY PLAN: its id, its parent's id
// (0 for the top), and what it does.
type SQLiteRow struct {
	ID, Parent int64
	Detail     string
}

// ErrNoSteps is SQLite planning a statement that reads no table, such as
// INSERT … VALUES.
var ErrNoSteps = errors.New("the plan has no steps")

// FromSQLite reads EXPLAIN QUERY PLAN's rows. SQLite plans have no row
// estimates or times: only which table it reads, and how.
func FromSQLite(rows []SQLiteRow) (*Plan, error) {
	if len(rows) == 0 {
		return nil, ErrNoSteps
	}
	root := &Node{Op: "Query", EstRows: -1, Cost: -1, Removed: -1}
	byID := map[int64]*Node{0: root}
	for _, r := range rows {
		n := sqliteStep(r.Detail)
		parent, ok := byID[r.Parent]
		if !ok {
			parent = root
		}
		parent.Children = append(parent.Children, n)
		if r.ID != 0 {
			byID[r.ID] = n
		}
	}
	p := &Plan{Source: "SQLite EXPLAIN QUERY PLAN", Root: root}
	if len(root.Children) == 1 {
		p.Root = root.Children[0]
	}
	if depth(p.Root, 0) > maxDepth {
		return nil, errors.New("the plan is nested too deep")
	}
	return p.finish(), nil
}

func depth(n *Node, d int) int {
	if d > maxDepth {
		return d
	}
	m := d
	for _, c := range n.Children {
		m = max(m, depth(c, d+1))
	}
	return m
}

// sqliteStep reads "SCAN orders", "SEARCH c USING INTEGER PRIMARY KEY
// (rowid=?)", "SCAN o USING COVERING INDEX idx", "USE TEMP B-TREE FOR
// ORDER BY", "CORRELATED SCALAR SUBQUERY 1".
func sqliteStep(d string) *Node {
	n := &Node{Op: d, EstRows: -1, Cost: -1, Removed: -1}
	word, rest, _ := strings.Cut(d, " ")
	switch word {
	case "SCAN", "SEARCH":
		table, how, _ := strings.Cut(rest, " ")
		n.Op, n.On, n.Relation = strings.ToLower(word), table, table
		n.Op = strings.ToUpper(n.Op[:1]) + n.Op[1:]
		switch {
		case strings.Contains(how, "COVERING INDEX"):
			n.Kind = IndexOnly
		case strings.Contains(how, "PRIMARY KEY") && word == "SEARCH":
			n.Kind = Lookup
		case strings.Contains(how, "INDEX"):
			n.Kind = IndexScan
		case word == "SCAN":
			n.Kind = SeqScan
		}
		if i := strings.Index(how, "("); i >= 0 {
			n.detail("index condition", strings.TrimSuffix(how[i+1:], ")"))
			how = strings.TrimSpace(how[:i])
		}
		n.detail("using", strings.TrimPrefix(how, "USING "))
	case "USE":
		n.Kind = TempTable
	}
	return n
}
