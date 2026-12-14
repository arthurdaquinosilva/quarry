package schemadiff

import (
	"strings"
	"testing"
)

// FuzzColumnShapes feeds the readers of type names, which see what a
// database wrote: they must not panic, and what they return comes from
// their input.
func FuzzColumnShapes(f *testing.F) {
	for _, s := range []string{"`name` varchar(80) NOT NULL", "`a``b` enum('x y','z') DEFAULT 'x y'", "`", "``", "shop.order_status[]",
		`"My Schema"."Status"`, "plain", "a.b.c", "`x` decimal(10, 2)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if typ := myType(s); !strings.Contains(s, typ) {
			t.Errorf("myType(%q) = %q, not from its input", s, typ)
		}
		typeRef(s)
		renamedPart(s, "a", "b")
	})
}
