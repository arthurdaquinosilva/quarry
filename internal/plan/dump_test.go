package plan

import (
	"fmt"
	"strings"
)

// dump writes p as indented text with its notes, for tests to read.
func dump(p *Plan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s, %s\n", p.Source, Ms(p.Execution))
	for _, n := range p.Nodes {
		fmt.Fprintf(&b, "%s%s [%s] est=%s rows=%s loops=%s self=%s\n", strings.Repeat("  ", n.Depth), n.Op, n.On,
			Rows(n.EstRows), Rows(n.Rows), Rows(n.Loops), Ms(n.Self))
		for _, d := range n.Details {
			fmt.Fprintf(&b, "%s  · %s: %s\n", strings.Repeat("  ", n.Depth), d.Label, d.Value)
		}
		for _, no := range n.Notes {
			fmt.Fprintf(&b, "%s  %s %s\n", strings.Repeat("  ", n.Depth), "i!w"[no.Level:no.Level+1], no.Text)
		}
	}
	for _, no := range p.Notes {
		fmt.Fprintf(&b, "* %s\n", no.Text)
	}
	return b.String()
}
