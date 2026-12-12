package spill

import (
	"fmt"
	"os"
	"testing"
)

func row(i int) []Cell {
	return []Cell{{Text: fmt.Sprint(i)}, {Null: i%7 == 0}, {Text: fmt.Sprintf("name %d é", i)}}
}

// Rows read back the same whether they stayed in memory, went to the
// file, or are still in the unfinished block, in any order.
func TestStoreSpills(t *testing.T) {
	dir := t.TempDir()
	s := New(4<<10, dir)
	defer s.Close()
	const n = 10*BlockRows + 17
	for i := 0; i < n; i++ {
		if err := s.Append(row(i)); err != nil {
			t.Fatal(err)
		}
	}
	if s.Len() != n {
		t.Fatalf("Len = %d", s.Len())
	}
	if s.Spilled() == 0 {
		t.Fatal("nothing spilled with a 4 KiB budget")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("the temporary file is still in the folder: %v", ents)
	}
	for _, i := range []int{0, n - 1, 5 * BlockRows, 1, 9*BlockRows + 3, 2, n - 17, 3 * BlockRows} {
		got, err := s.Row(i)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got) != fmt.Sprint(row(i)) {
			t.Errorf("row %d = %v, want %v", i, got, row(i))
		}
	}
	for i := 0; i < n; i++ { // every row, through a cache smaller than the blocks
		if got, _ := s.Row(i); got[0].Text != fmt.Sprint(i) {
			t.Fatalf("row %d = %v", i, got)
		}
	}
	if _, err := s.Row(n); err == nil {
		t.Error("Row past the end gave no error")
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(encode([][]Cell{row(1), row(7)}))
	f.Fuzz(func(t *testing.T, b []byte) {
		rows, err := decode(b) // damaged input must fail, never panic
		if err != nil {
			return
		}
		again, err := decode(encode(rows))
		if err != nil || fmt.Sprint(again) != fmt.Sprint(rows) {
			t.Fatal("rows do not survive encode and decode")
		}
	})
}
