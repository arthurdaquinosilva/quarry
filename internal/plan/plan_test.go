package plan

import (
	"os"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func pg(t *testing.T, name string) *Plan {
	p, err := FromPostgres(fixture(t, name))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PLAN_DUMP") != "" {
		t.Log("\n" + dump(p))
	}
	return p
}

func notes(n *Node) string {
	var s []string
	for _, no := range n.Notes {
		s = append(s, no.Text)
	}
	return strings.Join(s, "\n")
}

func my(t *testing.T, name string) *Plan {
	p, err := FromMySQLTree(string(fixture(t, name)))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PLAN_DUMP") != "" {
		t.Log("\n" + dump(p))
	}
	return p
}

func TestSeqScanThatAnIndexWouldHelp(t *testing.T) {
	for _, p := range []*Plan{pg(t, "pg-seqscan.json"), my(t, "my-seqscan.txt")} {
		n := p.Root
		if n.Kind != SeqScan || n.Relation != "orders" || n.Rows != 4000 || n.Removed != 196000 {
			t.Fatalf("%s: %+v", p.Source, n)
		}
		if !strings.Contains(notes(n), "Read 200,000 rows to keep 4,000 (2%)") || !p.Hot(n) {
			t.Errorf("%s: %s", p.Source, notes(n))
		}
	}
}

func TestSmallTableNeedsNoIndex(t *testing.T) {
	n := pg(t, "pg-tiny.json").Root
	if !strings.Contains(notes(n), "reading it whole is cheaper") || strings.Contains(notes(n), "CREATE INDEX") {
		t.Error(notes(n))
	}
}

func TestMisestimateOfCorrelatedColumns(t *testing.T) {
	n := pg(t, "pg-misestimate.json").Root
	if n.Misestimate() != 100 || !strings.Contains(notes(n), "100× more") || !strings.Contains(notes(n), "CREATE STATISTICS") {
		t.Errorf("%v: %s", n.Misestimate(), notes(n))
	}
}

func TestSpillsAndTimes(t *testing.T) {
	p := pg(t, "pg-join.json")
	if len(p.Nodes) != 6 || p.Execution < 1 || p.Planning <= 0 {
		t.Fatalf("%d nodes, %v ms", len(p.Nodes), p.Execution)
	}
	if !strings.Contains(notes(p.Nodes[0]), "Sorted on disk") || !strings.Contains(notes(p.Nodes[1]), "did not fit in work_mem") {
		t.Error(notes(p.Nodes[0]), notes(p.Nodes[1]))
	}
	var self float64
	for _, n := range p.Nodes {
		self += n.Self
	}
	if d := self - p.Root.Time; d < -0.01 || d > 0.01 {
		t.Errorf("self times add up to %v, the root took %v", self, p.Root.Time)
	}
}

func TestEarlyStopIsNoMisestimate(t *testing.T) {
	p := pg(t, "pg-nested.json")
	scan := p.Nodes[1]
	if !scan.Early || strings.Contains(notes(scan), "Estimated") || !strings.Contains(notes(scan), "Stopped after 801") {
		t.Error(notes(scan))
	}
}

func TestEstimatesOnly(t *testing.T) {
	p := pg(t, "pg-update-estimate.json")
	if p.Analyzed || p.Root.Op != "Update" || p.Root.Misestimate() != 0 || !strings.Contains(p.Notes[0].Text, "did not run") {
		t.Errorf("%+v %v", p.Root, p.Notes)
	}
}

func TestMySQLJoin(t *testing.T) {
	p := my(t, "my-join.txt")
	var lookup, loop *Node
	for _, n := range p.Nodes {
		switch n.Kind {
		case IndexScan:
			lookup = n
		case NestedLoop:
			loop = n
		}
	}
	if lookup == nil || loop == nil || lookup.Loops != 1250 || lookup.Get("index condition") != "customer_id=c.id" {
		t.Fatalf("%+v", lookup)
	}
	if !strings.Contains(notes(loop), "1,250 times") {
		t.Error(notes(loop))
	}
	if p.Nodes[2].Kind != Aggregate {
		t.Errorf("%s is a %v", p.Nodes[2].Op, p.Nodes[2].Kind)
	}
}

func TestMySQLTable(t *testing.T) {
	cols := []string{"id", "select_type", "table", "partitions", "type", "possible_keys", "key", "key_len", "ref", "rows", "filtered", "Extra"}
	p, err := FromMySQLTable(cols, [][]string{
		{"1", "SIMPLE", "o", "NULL", "range", "PRIMARY,customer_id", "PRIMARY", "4", "NULL", "99", "100.00", "Using where"},
		{"1", "SIMPLE", "c", "NULL", "eq_ref", "PRIMARY", "PRIMARY", "4", "fx.o.customer_id", "1", "100.00", "NULL"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Nodes) != 3 || p.Nodes[1].Kind != IndexScan || p.Nodes[2].Kind != Lookup || p.Nodes[2].Get("compared with") != "fx.o.customer_id" {
		t.Errorf("\n%s", dump(p))
	}
}

func TestSQLite(t *testing.T) {
	p, err := FromSQLite([]SQLiteRow{
		{2, 0, "SCAN o"},
		{4, 0, "SEARCH c USING INTEGER PRIMARY KEY (rowid=?)"},
		{7, 0, "USE TEMP B-TREE FOR ORDER BY"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Root.Op != "Query" || len(p.Nodes) != 4 || p.Nodes[1].Kind != SeqScan || p.Nodes[2].Kind != Lookup || p.Nodes[2].Get("index condition") != "rowid=?" || p.Nodes[3].Kind != TempTable {
		t.Errorf("\n%s", dump(p))
	}
}

func TestBadInput(t *testing.T) {
	for _, s := range []string{"", "[]", "{}", `[{"Plan": 3}]`, `[{"Plan": {"Plans": [1, {"Node Type": 4}]}}]`} {
		if p, err := FromPostgres([]byte(s)); err == nil {
			dump(p)
		}
	}
	if _, err := FromMySQLTree("nothing here"); err == nil {
		t.Error("no steps passed")
	}
	deep := strings.Repeat(`{"Plan": {"Plans": [`, 1) + strings.Repeat(`{"Node Type": "x", "Plans": [`, 500) + strings.Repeat("]}", 500) + "]}}"
	if _, err := FromPostgres([]byte("[" + deep + "]")); err == nil {
		t.Error("a plan 500 deep was read")
	}
}

func FuzzPostgres(f *testing.F) {
	for _, n := range []string{"pg-seqscan.json", "pg-join.json", "pg-nested.json"} {
		b, _ := os.ReadFile("testdata/" + n)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if p, err := FromPostgres(b); err == nil {
			dump(p)
		}
	})
}

func FuzzMySQLTree(f *testing.F) {
	for _, n := range []string{"my-seqscan.txt", "my-join.txt"} {
		b, _ := os.ReadFile("testdata/" + n)
		f.Add(string(b))
	}
	f.Fuzz(func(t *testing.T, s string) {
		if p, err := FromMySQLTree(s); err == nil {
			dump(p)
		}
	})
}

func FuzzSQLite(f *testing.F) {
	f.Add(int64(2), int64(0), "SCAN o", int64(4), int64(2), "SEARCH c USING INDEX x (a=?)")
	f.Fuzz(func(t *testing.T, i1, p1 int64, d1 string, i2, p2 int64, d2 string) {
		if p, err := FromSQLite([]SQLiteRow{{i1, p1, d1}, {i2, p2, d2}}); err == nil {
			dump(p)
		}
	})
}
