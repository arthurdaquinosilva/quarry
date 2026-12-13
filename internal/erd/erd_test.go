package erd

import (
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/db"
)

var tables = []*db.Table{
	{Name: "customers", Columns: []db.Column{{Name: "id", Type: "bigint", PK: true}, {Name: "full name", Type: "character varying(80)"}}},
	{Name: "orders", Columns: []db.Column{{Name: "id", Type: "bigint", PK: true}, {Name: "customer_id", Type: "bigint"}, {Name: "coupon", Type: "text", Nullable: true}},
		FKs: []db.ForeignKey{
			{Name: "o_c", Columns: []string{"customer_id"}, RefTable: "customers", RefColumns: []string{"id"}},
			{Name: "o_x", Columns: []string{"coupon"}, RefTable: "coupons", RefColumns: []string{"code"}},
		}},
	{Name: `we"ird<t>`, Columns: []db.Column{{Name: "a\nb", Type: "int"}, {Name: "2nd", Type: "int"}}},
}

func TestMermaid(t *testing.T) {
	got := Mermaid(tables)
	want := `erDiagram
    customers {
        bigint id PK
        character_varying_80 full_name "full name"
    }
    orders {
        bigint id PK
        bigint customer_id FK
        text coupon FK
    }
    we_ird_t["we'ird<t>"] {
        int a_b "a b"
        int _2nd "2nd"
    }
    orders }o--|| customers : "customer_id"
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestDOT(t *testing.T) {
	got := DOT(tables)
	for _, want := range []string{`"orders":c1 -> "customers":c0;`, `<b>we&quot;ird&lt;t&gt;</b>`, `"we\"ird<t>" [label=<`, "● id", "→ customer_id"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "coupons") {
		t.Error("an edge to a table not drawn")
	}
}

// FuzzMermaid: whatever the names, each table, column and relationship
// stays on lines of its own, so a name cannot add to the diagram.
func FuzzMermaid(f *testing.F) {
	f.Add("t", "c", "int", "u")
	f.Add("a\nb", "}\n x {", `"`, "")
	f.Fuzz(func(t *testing.T, table, col, typ, other string) {
		ts := []*db.Table{
			{Name: table, Columns: []db.Column{{Name: col, Type: typ, PK: true}}},
			{Name: other, Columns: []db.Column{{Name: col, Type: typ}}, FKs: []db.ForeignKey{{Columns: []string{col}, RefTable: table, RefColumns: []string{col}}}},
		}
		// erDiagram, two tables of three lines, one relationship.
		if lines := strings.Split(strings.TrimSuffix(Mermaid(ts), "\n"), "\n"); len(lines) != 8 {
			t.Fatalf("%d lines:\n%s", len(lines), strings.Join(lines, "\n"))
		}
		// Four lines of header, two tables of four, one edge, the end.
		if lines := strings.Split(strings.TrimSuffix(DOT(ts), "\n"), "\n"); len(lines) != 14 {
			t.Fatalf("%d lines:\n%s", len(lines), strings.Join(lines, "\n"))
		}
	})
}
