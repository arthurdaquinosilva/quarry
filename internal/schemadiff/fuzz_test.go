package schemadiff

import (
	"strings"
	"testing"
)

func FuzzReschema(f *testing.F) {
	f.Add(`CREATE INDEX i ON dev.t (a) WHERE b <> 'dev.x'`, "dev", "prod")
	f.Add(`"dev"."t"`, "dev", `we"ird`)
	f.Fuzz(func(t *testing.T, sql, from, to string) {
		out := Reschema(sql, from, to, "postgres")
		if !strings.Contains(strings.ToLower(sql), strings.ToLower(from)) && out != sql {
			t.Fatalf("changed text without the schema: %q → %q", sql, out)
		}
		Reschema(sql, from, to, "mysql")
	})
}

func FuzzRenameCreate(f *testing.F) {
	f.Add(`CREATE TABLE IF NOT EXISTS main."t" (a)`)
	f.Add(`create temp table x(y)`)
	f.Fuzz(func(t *testing.T, sql string) {
		out, ok := renameCreate(sql, "_quarry_new_x")
		if ok && !strings.Contains(out, "_quarry_new_x") {
			t.Fatalf("%q → %q", sql, out)
		}
		createBody(sql)
	})
}
