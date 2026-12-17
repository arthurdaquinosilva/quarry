package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/demo"
)

func TestCheckCommand(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	shop := filepath.Join(dir, "shop.db")
	if err := demo.Create(shop); err != nil {
		t.Fatal(err)
	}
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("q/good.sql", "\ufeffselect * from orders where id = :id;")
	risky := write("q/sub/risky.sql", "-- name: ByName\nselect * from customers where name = 'x';")
	write("q/notes.txt", "not sql")
	broken := write("broken.sql", "select nope from orders;")
	ddl := write("ddl.sql", "create table x (a int);")
	os.Mkdir(filepath.Join(dir, "none"), 0o755)
	for name, c := range map[string]struct {
		args []string
		in   string
		exit int
		want []string
	}{
		"good":          {[]string{shop, good, "--param", "id=5"}, "", 0, []string{"1 good"}},
		"flags first":   {[]string{"--param", "id=5", shop, good}, "", 0, []string{"1 good"}},
		"no value":      {[]string{shop, good}, "", 2, []string{"no value for :id"}},
		"folder":        {[]string{shop, filepath.Join(dir, "q"), "--param=id=5"}, "", 1, []string{"1 good, 1 risky", "ByName", "CREATE INDEX customers_name"}},
		"fail on bad":   {[]string{shop, risky, "--fail-on", "bad"}, "", 0, []string{"1 risky"}},
		"github":        {[]string{shop, risky, "--format", "github"}, "", 1, []string{"::error file=", "line=2,title=quarry%3A risky query::", "%0AWould help: CREATE INDEX"}},
		"cards":         {[]string{shop, risky, "--format", "cards", "--theme", "mono"}, "", 1, []string{"╭─", "ByName · line 2", "▲ risky"}},
		"piped":         {[]string{shop, risky}, "", 1, []string{"  ▲ line 2  ByName  risky: "}},
		"no theme":      {[]string{shop, risky, "--theme", "x"}, "", 2, []string{"unknown theme"}},
		"json":          {[]string{shop, risky, "--format", "json"}, "", 1, []string{`"verdict": "risky"`}},
		"measure":       {[]string{shop, risky, "--measure", "--format", "cards"}, "", 1, []string{"measured", "Usually", "common"}},
		"measure text":  {[]string{shop, good, "--param", "id=5", "--max-time", "5s"}, "", 0, []string{"measured: Takes", "1 good"}},
		"too slow":      {[]string{shop, good, "--param", "id=5", "--max-time", "1ns"}, "", 1, []string{"too slow: Takes", "1 too slow"}},
		"slow allowed":  {[]string{shop, "-", "--max-time", "1ns"}, "-- quarry: allow nightly\nselect * from orders where id = 5", 0, []string{"allowed: nightly"}},
		"slow github":   {[]string{shop, good, "--param", "id=5", "--max-time", "1ns", "--format", "github"}, "", 1, []string{"::error file=", "quarry%3A too slow"}},
		"measure json":  {[]string{shop, good, "--param", "id=5", "--max-time", "1ns", "--format", "json"}, "", 1, []string{`"too_slow": true`, `"median_ms"`, `"kind": "as written"`}},
		"writes stay":   {[]string{shop, "-", "--measure"}, "delete from orders where id = 1", 0, []string{"not measured: it writes"}},
		"cannot time":   {[]string{shop, "-", "--max-time", "1s"}, "select load_extension('x') from orders where id = 1", 2, []string{"may do more than read"}},
		"stdin":         {[]string{shop, "-"}, "select 1", 0, []string{"(stdin)"}},
		"write":         {[]string{shop, "-"}, "delete from orders where id = 1", 0, []string{"1 good"}},
		"broken":        {[]string{shop, broken}, "", 2, []string{"could not be checked", "nope"}},
		"nothing":       {[]string{shop, ddl}, "", 2, []string{"nothing was checked"}},
		"empty folder":  {[]string{shop, filepath.Join(dir, "none")}, "", 2, []string{"no .sql files"}},
		"no file":       {[]string{shop, filepath.Join(dir, "gone.sql")}, "", 2, []string{"gone.sql"}},
		"no files":      {[]string{shop}, "", 2, []string{"usage: quarry check"}},
		"no such name":  {[]string{"shop-nope", good}, "", 2, []string{`no saved connection called "shop-nope"`}},
		"wrong fail-on": {[]string{shop, good, "--fail-on", "x"}, "", 2, []string{"risky or bad"}},
		"help":          {[]string{"-h"}, "", 0, []string{"usage: quarry check"}},
		"password kept": {[]string{"postgres://u:hunter2@127.0.0.1:1/x", good}, "", 2, []string{"quarry check:"}},
	} {
		var out, errs bytes.Buffer
		code := runCheck(c.args, strings.NewReader(c.in), &out, &errs)
		text := out.String() + errs.String()
		if code != c.exit {
			t.Errorf("%s: exit %d, want %d\n%s", name, code, c.exit, text)
		}
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: lacks %q\n%s", name, w, text)
			}
		}
		if strings.Contains(text, "hunter2") {
			t.Errorf("%s: shows the password\n%s", name, text)
		}
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	var out bytes.Buffer
	runCheck([]string{shop, risky}, nil, &out, &out)
	if !strings.Contains(out.String(), "::error file=") {
		t.Errorf("no notes in GitHub Actions:\n%s", out.String())
	}
}
