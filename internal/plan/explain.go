package plan

import (
	"fmt"
	"strings"
)

// explain writes each step's notes: what the step does, then what its
// numbers say. Notes are a guide, not a verdict: they name the usual
// reason, and the Learn view tells the rest.
func explain(p *Plan) {
	for _, n := range p.Nodes {
		what(n)
		numbers(p, n)
	}
	if p.Root == nil {
		return
	}
	r := p.Root
	if hit, read := r.Hit, r.Read; hit+read > 0 {
		p.Notes = append(p.Notes, Note{Info, fmt.Sprintf(
			"It touched %s: %s found in shared buffers (%.0f%%), %s read from the OS cache or the disk.",
			Pages(hit+read, 8192), Rows(float64(hit)), 100*float64(hit)/float64(hit+read), Rows(float64(read)))})
	}
	if !p.Analyzed && !strings.HasPrefix(p.Source, "SQLite") {
		p.Notes = append(p.Notes, Note{Info, "Estimates only: the statement did not run, so there are no times or actual rows."})
	}
	if strings.HasPrefix(p.Source, "SQLite") {
		p.Notes = append(p.Notes, Note{Info, "SQLite's plan names the tables it reads and how, without row counts or times."})
	}
}

// what says what kind of step n is.
func what(n *Node) {
	rel := n.Relation
	if rel == "" {
		rel = "the table"
	}
	switch n.Kind {
	case SeqScan:
		n.note(Info, "Reads every row of %s, page after page, and keeps the rows that match.", rel)
	case IndexScan:
		n.note(Info, "Walks the index's B-tree to the matching entries, then fetches each row from %s.", rel)
	case IndexOnly:
		n.note(Info, "Answers from the index alone, without reading %s's rows: every column it needs is in the index.", rel)
	case BitmapScan:
		n.note(Info, "Collects the matching pages from an index first, then reads them in the table's order: between an index scan and reading the whole table.")
	case Lookup:
		n.note(Info, "Finds one row by its key: a single walk down a B-tree.")
	case NestedLoop:
		n.note(Info, "For each row of the first input, runs the second: cheap when the first is small and the second uses an index.")
	case HashJoin:
		n.note(Info, "Builds a hash table from one input, then looks up each row of the other in it: good for big inputs without a useful index.")
	case MergeJoin:
		n.note(Info, "Reads both inputs sorted on the join key and walks them side by side.")
	case Hash:
		n.note(Info, "Builds the hash table the join above looks rows up in.")
	case Sort:
		n.note(Info, "Sorts its input: it must read all of it before returning the first row.")
	case Aggregate:
		n.note(Info, "Groups rows and computes the aggregates (count, sum, …).")
	case Limit:
		n.note(Info, "Stops after the rows it needs: the steps below may not run to the end.")
	case TempTable:
		n.note(Info, "Keeps rows in a temporary structure to read them again.")
	case Modify:
		n.note(Info, "Writes the rows the steps below found.")
	}
}

// numbers says what n's numbers show: time, misestimates, spills.
func numbers(p *Plan, n *Node) {
	m := n.raw
	if n.Never() {
		n.note(Info, "Never ran: an earlier step ended first, or returned no rows to drive it.")
		return
	}
	if p.Hot(n) {
		n.note(Warn, "This step alone took %.0f%% of the time (%s).", 100*p.Share(n), Ms(n.Self))
	}
	switch n.Kind {
	case SeqScan:
		seqScan(n)
	case IndexOnly:
		if f := num(m, "Heap Fetches"); f > 0 {
			n.note(Tip, "%s rows still had to be checked in the table, because their pages are not marked all-visible: VACUUM %s updates the visibility map so the index can answer alone.",
				Rows(f), n.Relation)
		}
	case BitmapScan:
		if l := num(m, "Lossy Heap Blocks"); l > 0 {
			n.note(Warn, "%s pages were lossy: the bitmap outgrew work_mem and kept only page numbers, so every row on those pages was rechecked.", Rows(l))
		}
	case NestedLoop:
		if len(n.Children) == 2 {
			inner := n.Children[1]
			if inner.Analyzed && inner.Loops > 1 && inner.Kind == SeqScan {
				n.note(Warn, "The second input reads the whole of %s once for each of the %s rows of the first: an index on the join column would turn each of those reads into a lookup.",
					inner.Relation, Rows(inner.Loops))
			} else if inner.Analyzed && inner.Loops > 1 {
				n.note(Info, "Ran its second input %s times, once per row of the first.", Rows(inner.Loops))
			}
		}
	case Hash:
		if b := num(m, "Hash Batches"); b > 1 {
			n.note(Warn, "The hash table did not fit in work_mem and was split into %s batches written to disk.", Rows(b))
		}
	case Sort:
		switch {
		case str(m, "Sort Space Type") == "Disk":
			n.note(Warn, "Sorted on disk (%s kB): more than work_mem. SET work_mem = '64MB' for the session would keep it in memory; an index in this order would avoid the sort.",
				Rows(num(m, "Sort Space Used")))
		case strings.HasPrefix(str(m, "Sort Method"), "top-N"):
			n.note(Info, "Kept only the top rows the LIMIT needs, in memory, instead of sorting everything.")
		case str(m, "Sort Method") != "":
			n.note(Info, "Sorted in memory (%s, %s kB).", str(m, "Sort Method"), Rows(num(m, "Sort Space Used")))
		}
	case Aggregate:
		if num(m, "HashAgg Batches") > 1 || num(m, "Disk Usage") > 0 {
			n.note(Warn, "The groups did not fit in work_mem: %s kB went to disk.", Rows(num(m, "Disk Usage")))
		}
	}
	if strings.HasPrefix(n.Op, "Gather") {
		if pl, la := num(m, "Workers Planned"), num(m, "Workers Launched"); la < pl {
			n.note(Warn, "Planned %s parallel workers but got %s: max_parallel_workers was used up by other queries.", Rows(pl), Rows(la))
		}
	}
	if n.Temp > 0 && n.Kind != Sort && n.Kind != Hash && n.Kind != Aggregate {
		n.note(Warn, "Wrote %s to temporary files: work_mem was too small for it.", Pages(n.Temp, 8192))
	}
	misestimate(n)
}

func seqScan(n *Node) {
	if !n.Analyzed || n.Removed < 0 {
		if n.Get("filter") != "" && n.EstRows >= 0 {
			n.note(Info, "Expected to keep about %s rows.", Rows(n.EstRows))
		}
		return
	}
	read := n.Rows + n.Removed
	if read <= 0 {
		return
	}
	kept := n.Rows / read
	switch {
	case read < 1000:
		n.note(Info, "The table holds about %s rows, a few pages: reading it whole is cheaper than walking an index.", Rows(read))
	case n.Removed == 0:
	case kept > 0.2:
		n.note(Info, "The filter kept %.0f%% of the rows. With that many matches an index would visit most pages anyway, in random order: reading the table in order is cheaper.", 100*kept)
	default:
		if cols := IndexColumns(n.Get("filter")); len(cols) > 0 && n.Relation != "" {
			n.note(Tip, "Read %s rows to keep %s (%s). An index on the filter's columns would let it read only those: %s",
				Rows(read*max(1, n.Loops)), Rows(n.Total()), pct(kept), CreateIndex(n.Relation, cols))
			return
		}
		n.note(Tip, "Read %s rows to keep %s (%s). An index on the filter's columns would let it read only those: CREATE INDEX ON %s (…).",
			Rows(read*max(1, n.Loops)), Rows(n.Total()), pct(kept), n.Relation)
	}
}

func pct(f float64) string {
	if f < 0.01 {
		return fmt.Sprintf("%.2f%%", 100*f)
	}
	return fmt.Sprintf("%.0f%%", 100*f)
}

// misestimate notes a row estimate ten or more times off, on a step big
// enough to matter: the planner chose joins and scans by that number.
func misestimate(n *Node) {
	off := n.Misestimate()
	if off < 10 || max(n.Rows, n.EstRows) < 100 {
		return
	}
	if n.Early && n.Rows < n.EstRows {
		n.note(Info, "Stopped after %s of the %s rows it would return: the step above needed no more.", Rows(n.Rows), Rows(n.EstRows))
		return
	}
	dir := "more"
	if n.Rows < n.EstRows {
		dir = "fewer"
	}
	msg := fmt.Sprintf("Estimated %s rows, got %s: %.0f× %s. The planner chose the steps above by the estimate.",
		Rows(n.EstRows), Rows(n.Rows), off, dir)
	switch {
	case n.Relation != "" && strings.Count(strings.ToLower(n.Get("filter")+n.Get("index condition")), " and ") > 0:
		msg += fmt.Sprintf(" It multiplies each condition's selectivity as if the columns were independent; if they are related, CREATE STATISTICS ON (those columns) FROM %s teaches it otherwise.", n.Relation)
	case n.Relation != "":
		msg += fmt.Sprintf(" ANALYZE %s refreshes its statistics.", n.Relation)
	default:
		msg += " The error usually starts lower down, in a scan whose estimate is off too."
	}
	n.note(Warn, "%s", msg)
}
