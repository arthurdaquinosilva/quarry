package erd

import (
	"sort"

	"github.com/arthurdaquinosilva/quarry/internal/db"
)

// Layers places tables in columns by their foreign keys: a table that
// references none of the others is in the first, and every other one a
// column to the right of each table it references, so references point
// left. A table referencing itself is not moved by it, and a reference
// that closes a cycle is left out. Within a column, tables
// sit near the middle of the ones they reference, then by name.
func Layers(tables []*db.Table) [][]*db.Table {
	key := func(schema, name string) string { return schema + "\x00" + name }
	in := map[string]*db.Table{}
	for _, t := range tables {
		in[key(t.Schema, t.Name)] = t
	}
	parents := func(t *db.Table) []*db.Table {
		var out []*db.Table
		seen := map[*db.Table]bool{}
		for _, fk := range t.FKs {
			p := in[key(fk.RefSchema, fk.RefTable)]
			if p != nil && p != t && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
		return out
	}
	// Depth first over the references: one that leads back to a table
	// still being walked closes a cycle and is ignored.
	layer := map[*db.Table]int{}
	state := map[*db.Table]int{} // 1 walking, 2 done
	var walk func(t *db.Table) int
	walk = func(t *db.Table) int {
		if state[t] == 2 {
			return layer[t]
		}
		state[t] = 1
		l := 0
		for _, p := range parents(t) {
			if state[p] == 1 {
				continue // a cycle
			}
			l = max(l, walk(p)+1)
		}
		state[t], layer[t] = 2, l
		return l
	}
	for _, t := range tables {
		walk(t)
	}
	var out [][]*db.Table
	for _, t := range tables {
		for len(out) <= layer[t] {
			out = append(out, nil)
		}
		out[layer[t]] = append(out[layer[t]], t)
	}
	// Order each column by where its parents sit in the columns before.
	pos := map[*db.Table]float64{}
	for i, col := range out {
		weight := map[*db.Table]float64{}
		for _, t := range col {
			ps := parents(t)
			if i == 0 || len(ps) == 0 {
				weight[t] = 1e9
				continue
			}
			sum := 0.0
			for _, p := range ps {
				sum += pos[p]
			}
			weight[t] = sum / float64(len(ps))
		}
		sort.SliceStable(col, func(a, b int) bool {
			if weight[col[a]] != weight[col[b]] {
				return weight[col[a]] < weight[col[b]]
			}
			return col[a].Name < col[b].Name
		})
		for j, t := range col {
			pos[t] = float64(j)
		}
	}
	return out
}
