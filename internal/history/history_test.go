package history

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"create user app with password 'hunter2'":               "create user app with password '•••'",
		"ALTER USER 'bob'@'%' IDENTIFIED BY 'hunter2'":          "ALTER USER '•••'@'•••' IDENTIFIED BY '•••'",
		"select dblink('postgres://u:hunter2@h/d', 'select 1')": "select dblink('•••', '•••')",
		"alter role x password $p$hunter2$p$":                   "alter role x password '•••'",
		"insert into t (name) values ('hunter2')":               "insert into t (name) values ('hunter2')",
		"update users set api_key = 'sk-hunter2' where id = 1":  "update users set api_key = '•••' where id = 1",
	} {
		if got := Redact(in, sqltext.Postgres); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q", "history.jsonl")
	s := Open(path)
	add := func(conn, sql string) {
		if err := s.Add(Entry{At: time.Now(), Conn: conn, SQL: sql, Rows: -1}, sqltext.Postgres); err != nil {
			t.Fatal(err)
		}
	}
	add("shop", "select 1")
	add("shop", "create user x password 'hunter2'")
	add("shop", "select  1")
	add("crm", "select 1")
	os.WriteFile(path, append(mustRead(t, path), []byte("not json\n")...), 0o600)
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Conn != "crm" || got[1].SQL != "select  1" || got[2].SQL != "create user x password '•••'" {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(string(mustRead(t, path)), "hunter2") {
		t.Error("the password reached the file")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
}

func TestTrim(t *testing.T) {
	defer func(v int64) { trimAt = v }(trimAt)
	trimAt = 64 << 10
	path := filepath.Join(t.TempDir(), "history.jsonl")
	s := Open(path)
	for i := 0; i < Keep+500; i++ {
		s.Add(Entry{Conn: "c", SQL: fmt.Sprintf("select %d", i)}, sqltext.Postgres)
	}
	all, _ := s.read()
	fi, _ := os.Stat(path)
	if fi.Size() > trimAt || len(all) >= Keep || all[len(all)-1].SQL != fmt.Sprintf("select %d", Keep+499) {
		t.Errorf("%d entries, %d bytes after trimming, last %+v", len(all), fi.Size(), all[len(all)-1])
	}
}

func mustRead(t *testing.T, p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSaved(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "queries")
	n, err := Save(dir, "../top customers: by revenue", "select 1;\n\n")
	if err != nil || n != "-top customers- by revenue" {
		t.Fatalf("%q %v", n, err)
	}
	if _, err := Save(dir, " .. ", "x"); err == nil {
		t.Error("an empty name was saved")
	}
	Save(dir, "a", "select 2")
	list, err := ListSaved(dir)
	if err != nil || len(list) != 2 || list[0].SQL != "select 1;\n" || filepath.Dir(list[0].Path) != dir {
		t.Fatalf("%+v %v", list, err)
	}
	if err := Delete(list[0]); err != nil {
		t.Fatal(err)
	}
	if list, _ := ListSaved(dir); len(list) != 1 {
		t.Error("not deleted")
	}
}

func FuzzRedact(f *testing.F) {
	f.Add("create user x password 'p'")
	f.Fuzz(func(t *testing.T, s string) {
		for _, d := range []sqltext.Dialect{sqltext.Postgres, sqltext.MySQL} {
			r := Redact(s, d)
			if !secretWords.MatchString(s) && r != s {
				t.Fatal("changed a statement without secrets")
			}
		}
	})
}

// TestSaveReplacesOtherCase: a name differing only in case replaces the
// query, on case-sensitive file systems (Linux) as on macOS's.
func TestSaveReplacesOtherCase(t *testing.T) {
	dir := t.TempDir()
	if _, err := Save(dir, "order count", "select 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(dir, "Order Count", "select 2"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, ".saving-left.sql"), []byte("x"), 0o600) // a crash's leftover
	list, err := ListSaved(dir)
	if err != nil || len(list) != 1 || list[0].Name != "Order Count" || !strings.Contains(list[0].SQL, "select 2") {
		t.Fatalf("%v %+v", err, list)
	}
}
