// Package erd writes a schema's tables and foreign keys as an
// entity-relationship diagram: Mermaid (which GitHub, GitLab and most
// wikis draw) or Graphviz DOT.
package erd

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/db"
)

// Tables are the tables of schema in cat, by name, views left out.
func Tables(cat *db.Catalog, schema string) []*db.Table {
	var out []*db.Table
	for _, s := range cat.Schemas {
		if s.Name != schema {
			continue
		}
		for _, t := range s.Tables {
			if !t.IsView() && t.Kind != "materialized view" {
				out = append(out, t)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var word = regexp.MustCompile(`[^A-Za-z0-9_]+`)

// mermaidName is a name Mermaid reads as one entity or type: letters,
// digits, underscores.
func mermaidName(s string) string {
	s = strings.Trim(word.ReplaceAllString(s, "_"), "_")
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		return "_" + s // Mermaid's names start with a letter or _
	}
	return s
}

// mermaidText is text in Mermaid's double quotes, which cannot hold one.
func mermaidText(s string) string {
	return strings.NewReplacer(`"`, "'", "\n", " ", "\r", " ").Replace(s)
}

// fkCols reports which columns of t are in a foreign key.
func fkCols(t *db.Table) map[string]bool {
	m := map[string]bool{}
	for _, fk := range t.FKs {
		for _, c := range fk.Columns {
			m[c] = true
		}
	}
	return m
}

// nullable reports whether any of a foreign key's columns can be NULL:
// then a row may point at nothing.
func nullable(t *db.Table, fk db.ForeignKey) bool {
	for _, n := range fk.Columns {
		if c := t.Column(n); c != nil && c.Nullable {
			return true
		}
	}
	return false
}

// Mermaid writes tables as a Mermaid erDiagram: each table with its
// columns (PK and FK marked), each foreign key as a relationship from
// the referencing table (zero or more rows) to the referenced one
// (exactly one, or zero or one when the key's columns can be NULL).
// Foreign keys to tables not listed are left out.
func Mermaid(tables []*db.Table) string {
	var b strings.Builder
	b.WriteString("erDiagram\n")
	in := map[string]bool{}
	ids := map[string]string{}
	used := map[string]int{}
	for _, t := range tables {
		in[t.Name] = true
		id := mermaidName(t.Name)
		if n := used[id]; n > 0 {
			id = fmt.Sprintf("%s_%d", id, n+1)
		}
		used[mermaidName(t.Name)]++
		ids[t.Name] = id
	}
	for _, t := range tables {
		id := ids[t.Name]
		head := id
		if id != t.Name {
			head += `["` + mermaidText(t.Name) + `"]`
		}
		b.WriteString("    " + head + " {\n")
		fks := fkCols(t)
		for _, c := range t.Columns {
			var keys []string
			if c.PK {
				keys = append(keys, "PK")
			}
			if fks[c.Name] {
				keys = append(keys, "FK")
			}
			line := "        " + mermaidName(c.Type) + " " + mermaidName(c.Name)
			if len(keys) > 0 {
				line += " " + strings.Join(keys, ", ")
			}
			if mermaidName(c.Name) != c.Name {
				line += ` "` + mermaidText(c.Name) + `"`
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("    }\n")
	}
	for _, t := range tables {
		for _, fk := range t.FKs {
			if !in[fk.RefTable] {
				continue
			}
			to := "||"
			if nullable(t, fk) {
				to = "o|"
			}
			fmt.Fprintf(&b, "    %s }o--%s %s : \"%s\"\n", ids[t.Name], to, ids[fk.RefTable], mermaidText(strings.Join(fk.Columns, ", ")))
		}
	}
	return b.String()
}

// dotText escapes text for a DOT HTML-like label.
func dotText(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "\n", " ").Replace(s)
}

// dotID quotes a DOT identifier.
func dotID(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ").Replace(s) + `"`
}

// DOT writes tables as a Graphviz digraph: a node per table listing its
// columns, an edge from each foreign key's first column to the column it
// references. dot -Tsvg draws it.
func DOT(tables []*db.Table) string {
	var b strings.Builder
	b.WriteString("digraph schema {\n")
	b.WriteString("    graph [rankdir=LR, fontname=\"Helvetica\"];\n")
	b.WriteString("    node [shape=plaintext, fontname=\"Helvetica\"];\n")
	b.WriteString("    edge [arrowhead=none, arrowtail=crow, dir=both];\n")
	in := map[string]bool{}
	for _, t := range tables {
		in[t.Name] = true
	}
	for _, t := range tables {
		fks := fkCols(t)
		fmt.Fprintf(&b, "    %s [label=<<table border=\"0\" cellborder=\"1\" cellspacing=\"0\" cellpadding=\"4\">\n", dotID(t.Name))
		fmt.Fprintf(&b, "        <tr><td bgcolor=\"#e8e4f8\" colspan=\"2\"><b>%s</b></td></tr>\n", dotText(t.Name))
		for i, c := range t.Columns {
			mark := ""
			switch {
			case c.PK:
				mark = "● "
			case fks[c.Name]:
				mark = "→ "
			}
			fmt.Fprintf(&b, "        <tr><td port=\"c%d\" align=\"left\">%s%s</td><td align=\"left\"><font color=\"#666666\">%s</font></td></tr>\n",
				i, dotText(mark), dotText(c.Name), dotText(c.Type))
		}
		b.WriteString("    </table>>];\n")
	}
	port := func(t *db.Table, col string) string {
		for i, c := range t.Columns {
			if c.Name == col {
				return fmt.Sprintf(":c%d", i)
			}
		}
		return ""
	}
	byName := map[string]*db.Table{}
	for _, t := range tables {
		byName[t.Name] = t
	}
	for _, t := range tables {
		for _, fk := range t.FKs {
			ref := byName[fk.RefTable]
			if ref == nil || len(fk.Columns) == 0 || len(fk.RefColumns) == 0 {
				continue
			}
			fmt.Fprintf(&b, "    %s%s -> %s%s;\n", dotID(t.Name), port(t, fk.Columns[0]), dotID(ref.Name), port(ref, fk.RefColumns[0]))
		}
	}
	b.WriteString("}\n")
	return b.String()
}
