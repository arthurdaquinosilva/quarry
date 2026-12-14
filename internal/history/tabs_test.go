package history

import (
	"os"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

func TestTabsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if got, err := LoadTabs(dir, "shop"); err != nil || len(got.Tabs) != 0 {
		t.Fatalf("nothing kept: %+v %v", got, err)
	}
	in := Tabs{Active: 1, Tabs: []Tab{{Text: "select 1;", Offset: 3}, {Text: "create user x password 'hunter2';", Offset: 9}}}
	if err := SaveTabs(dir, "shop", in, sqltext.Postgres); err != nil {
		t.Fatal(err)
	}
	got, err := LoadTabs(dir, "shop")
	if err != nil || got.Active != 1 || got.Tabs[0] != in.Tabs[0] {
		t.Fatalf("%+v %v", got, err)
	}
	if strings.Contains(got.Tabs[1].Text, "hunter2") {
		t.Errorf("a password was kept: %q", got.Tabs[1].Text)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || strings.Contains(entries[0].Name(), "shop") {
		t.Errorf("files: %v", entries)
	}
	if got, _ := LoadTabs(dir, "other"); len(got.Tabs) != 0 {
		t.Errorf("another connection's tabs: %+v", got)
	}
	SaveTabs(dir, "shop", Tabs{Tabs: []Tab{{}}}, sqltext.Postgres)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("empty tabs left a file: %v", entries)
	}
}
