package plan

import (
	"slices"
	"testing"
)

func TestIndexColumns(t *testing.T) {
	for in, want := range map[string][]string{
		"((status = 'new'::text) AND (placed_at > (now() - '7 days'::interval)))": {"status", "placed_at"},
		"(o.customer_id = 7)":                           {"customer_id"},
		"((total >= 100) AND (country = 'JP'::bpchar))": {"country", "total"},
		"((a = 1) OR (b = 2))":                          nil,
		"(lower(email) = 'x'::text)":                    nil,
		"(deleted_at IS NULL)":                          {"deleted_at"},
		`("Mixed Case" = 1)`:                            {"Mixed Case"},
		"(name ~~ 'A%'::text)":                          {"name"},
	} {
		if got := IndexColumns(in); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	if got := CreateIndex("orders", []string{"status", "Mixed Case", "order"}); got != `CREATE INDEX ON orders (status, "Mixed Case", "order");` {
		t.Errorf("%s", got)
	}
}

func FuzzIndexColumns(f *testing.F) {
	f.Add("((status = 'new'::text) AND (x > 1))")
	f.Fuzz(func(t *testing.T, s string) {
		for _, c := range IndexColumns(s) {
			if c == "" {
				t.Fatalf("%q gave an empty column", s)
			}
		}
	})
}
