package plan

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// maxDepth bounds a plan's nesting: real plans are a few dozen deep.
const maxDepth = 200

// FromPostgres reads EXPLAIN (FORMAT JSON) output, with or without
// ANALYZE and BUFFERS.
func FromPostgres(data []byte) (*Plan, error) {
	var top []map[string]any
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("reading the plan: %v", err)
	}
	if len(top) == 0 {
		return nil, errors.New("the plan is empty")
	}
	root, ok := top[0]["Plan"].(map[string]any)
	if !ok {
		return nil, errors.New("the plan has no steps")
	}
	p := &Plan{Source: "PostgreSQL EXPLAIN"}
	n, err := pgNode(root, 0, false)
	if err != nil {
		return nil, err
	}
	p.Root = n
	p.Analyzed = n.Analyzed
	if p.Analyzed {
		p.Source = "PostgreSQL EXPLAIN ANALYZE"
	}
	p.Planning = num(top[0], "Planning Time")
	p.Execution = num(top[0], "Execution Time")
	if trig, ok := top[0]["Triggers"].([]any); ok {
		for _, t := range trig {
			if m, ok := t.(map[string]any); ok {
				p.Notes = append(p.Notes, Note{Info, fmt.Sprintf("Trigger %s ran %s times, %s in all.",
					str(m, "Trigger Name"), Rows(num(m, "Calls")), Ms(num(m, "Time")))})
			}
		}
	}
	return p.finish(), nil
}

func num(m map[string]any, k string) float64 {
	switch v := m[k].(type) {
	case float64:
		return v
	case json.Number:
		f, _ := v.Float64()
		return f
	}
	return 0
}

func has(m map[string]any, k string) bool { _, ok := m[k]; return ok }

func str(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case []any:
		var parts []string
		for _, x := range v {
			parts = append(parts, fmt.Sprint(x))
		}
		return strings.Join(parts, ", ")
	case nil:
		return ""
	}
	return fmt.Sprint(m[k])
}

var pgKinds = map[string]Kind{
	"Seq Scan": SeqScan, "Parallel Seq Scan": SeqScan,
	"Index Scan": IndexScan, "Index Only Scan": IndexOnly,
	"Bitmap Heap Scan": BitmapScan, "Bitmap Index Scan": Other,
	"Nested Loop": NestedLoop, "Hash Join": HashJoin, "Merge Join": MergeJoin, "Hash": Hash,
	"Sort": Sort, "Incremental Sort": Sort, "Aggregate": Aggregate, "Limit": Limit,
	"ModifyTable": Modify, "Materialize": TempTable,
}

// pgNode reads one step. Under a Gather, loops are parallel workers
// running at once, so a step's time is its time per loop, not the sum.
func pgNode(m map[string]any, depth int, parallel bool) (*Node, error) {
	if depth > maxDepth {
		return nil, errors.New("the plan is nested too deep")
	}
	n := &Node{Op: str(m, "Node Type"), EstRows: -1, Cost: -1, Removed: -1, raw: m}
	if n.Op == "" {
		n.Op = "?"
	}
	n.Kind = pgKinds[n.Op]
	if b, _ := m["Parallel Aware"].(bool); b && !strings.HasPrefix(n.Op, "Parallel") {
		n.Op = "Parallel " + n.Op
	}
	if n.Op == "ModifyTable" {
		n.Op = str(m, "Operation")
		if n.Op == "" {
			n.Op = "Modify"
		}
	}
	if j := str(m, "Join Type"); j != "" && j != "Inner" && (n.Kind == NestedLoop || n.Kind == HashJoin || n.Kind == MergeJoin) {
		n.Op += " (" + strings.ToLower(j) + ")"
	}
	if s := str(m, "Strategy"); s != "" && n.Kind == Aggregate && s != "Plain" {
		n.Op = s + " " + n.Op
	}
	if has(m, "Partial Mode") && str(m, "Partial Mode") != "Simple" {
		n.Op = str(m, "Partial Mode") + " " + n.Op
	}
	rel := str(m, "Relation Name")
	n.Relation, n.Schema, n.Alias = rel, str(m, "Schema"), str(m, "Alias")
	n.Index, n.Role, n.Subplan = str(m, "Index Name"), str(m, "Parent Relationship"), str(m, "Subplan Name")
	switch {
	case str(m, "Index Name") != "" && rel != "":
		n.On = str(m, "Index Name") + " on " + rel
	case str(m, "Index Name") != "":
		n.On = str(m, "Index Name")
	case rel != "":
		n.On = rel
	case str(m, "CTE Name") != "":
		n.On = "CTE " + str(m, "CTE Name")
	case str(m, "Function Name") != "":
		n.On = str(m, "Function Name") + "()"
	}
	if a := str(m, "Alias"); a != "" && a != rel && n.On != "" {
		n.On += " " + a
	}
	if s := str(m, "Subplan Name"); s != "" {
		n.On = strings.TrimSpace(s + " " + n.On)
	}
	if has(m, "Plan Rows") {
		n.EstRows = num(m, "Plan Rows")
	}
	if has(m, "Total Cost") {
		n.Cost = num(m, "Total Cost")
	}
	if has(m, "Actual Loops") {
		n.Analyzed = true
		n.Loops = num(m, "Actual Loops")
		n.Rows = num(m, "Actual Rows")
		n.Time = num(m, "Actual Total Time") * n.Loops
		if parallel {
			n.Time = num(m, "Actual Total Time")
			n.Parallel = n.Loops > 1
		}
		if has(m, "Rows Removed by Filter") {
			n.Removed = num(m, "Rows Removed by Filter")
		}
	}
	n.Hit = int64(num(m, "Shared Hit Blocks"))
	n.Read = int64(num(m, "Shared Read Blocks"))
	n.Temp = int64(num(m, "Temp Written Blocks"))
	for _, k := range []struct{ key, label string }{
		{"Index Cond", "index condition"}, {"Recheck Cond", "recheck"}, {"Hash Cond", "hash condition"},
		{"Merge Cond", "merge condition"}, {"Join Filter", "join filter"}, {"Filter", "filter"},
		{"Sort Key", "sort key"}, {"Group Key", "group key"}, {"Sort Method", "sort method"},
		{"Output", "output"},
	} {
		n.detail(k.label, str(m, k.key))
	}
	if kids, ok := m["Plans"].([]any); ok {
		for _, k := range kids {
			km, ok := k.(map[string]any)
			if !ok {
				continue
			}
			c, err := pgNode(km, depth+1, parallel || strings.HasPrefix(str(m, "Node Type"), "Gather"))
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, c)
		}
	}
	return n, nil
}
