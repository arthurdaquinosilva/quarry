package profile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sample = `
# comment
[shop-prod]
url = "postgres://app@db.internal:5432/shop?sslmode=verify-full" # trailing
env = "Production"
read_only = true
ssh = "me@bastion:2222"

["local # shop"]
url = "sqlite:/tmp/shop.db"

[crm]
url = "mysql://root@localhost:3306/crm"
password = "prompt"
`

func TestParse(t *testing.T) {
	ps, err := Parse(strings.NewReader(sample), "c.toml")
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 3 {
		t.Fatalf("%d profiles", len(ps))
	}
	p := ps[0]
	if p.Name != "shop-prod" || p.Env != Production || !p.ReadOnly || p.SSH != "me@bastion:2222" || p.Password != Keychain ||
		p.URL != "postgres://app@db.internal:5432/shop?sslmode=verify-full" {
		t.Errorf("shop-prod = %+v", p)
	}
	if ps[1].Name != "local # shop" || ps[1].Env != Development || ps[1].Password != None {
		t.Errorf("local = %+v", ps[1])
	}
	if ps[2].Password != Prompt {
		t.Errorf("crm = %+v", ps[2])
	}
	if s := Sorted(ps); s[0].Name != "shop-prod" || s[1].Name != "crm" {
		t.Errorf("sorted: %v, %v", s[0].Name, s[1].Name)
	}
}

func TestParseErrors(t *testing.T) {
	for src, want := range map[string]string{
		"url = \"x\"": ":1: url is outside",
		"[a]\nurl = \"postgres://u:hunter2@h/d\"":         ":2: the url holds a password",
		"[a]\nurl = \"postgres://u@h/d?password=x\"":      "holds a password",
		"[a]\nurl = \"sqlite:a.db\"\nenv = \"prod\"":      ":3: env is production",
		"[a]\nurl = \"sqlite:a.db\"\nhost = \"x\"":        `:3: unknown setting "host"`,
		"[a]\nurl = \"sqlite:a.db\"\npassword = \"s3cr\"": "password is keychain",
		"[a]\nurl = \"sqlite:a.db\"\n[a]":                 `"a" is named twice`,
		"[a]\nenv = \"local\"":                            "[a] has no url",
		"[a]\nurl = sqlite:a.db":                          "url takes a quoted string",
		"[a]\nurl = \"redis://x\"":                        "unrecognised",
	} {
		_, err := Parse(strings.NewReader(src), "c.toml")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", src, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: the error shows the password", src)
		}
	}
}

func TestAddRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q", "connections.toml")
	p := Profile{Name: "a b", URL: "postgres://u@h/d", Env: Staging, ReadOnly: true, SSH: "x@y", Password: Prompt}
	if err := Add(path, p); err != nil {
		t.Fatal(err)
	}
	if err := Add(path, Profile{Name: "lite", URL: "sqlite:x.db"}); err != nil {
		t.Fatal(err)
	}
	if err := Add(path, Profile{Name: "A B", URL: "sqlite:x.db"}); err == nil {
		t.Error("a second profile with the same name was added")
	}
	ps, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 || ps[0] != p || ps[1].Password != None {
		t.Errorf("read back %+v", ps)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v", fi.Mode().Perm())
	}
	if ps, err := Load(filepath.Join(t.TempDir(), "none.toml")); err != nil || ps != nil {
		t.Error("a missing file is not empty")
	}
	var pe *Error
	os.WriteFile(path, []byte("[x]\nnope"), 0o600)
	if _, err := Load(path); !errors.As(err, &pe) || pe.Line != 2 {
		t.Errorf("error %v", err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(sample)
	f.Add(Template)
	f.Add("[\"\t\"]\nurl=\"mysql://\"")
	f.Add("[\"\ta\"]\nurl=\"mysql://\"")
	f.Fuzz(func(t *testing.T, s string) {
		ps, err := Parse(strings.NewReader(s), "f")
		if err != nil {
			return
		}
		// What Format writes reads back the same.
		var b strings.Builder
		for _, p := range ps {
			b.WriteString(Format(p) + "\n")
		}
		again, err := Parse(strings.NewReader(b.String()), "f")
		if err != nil || len(again) != len(ps) {
			t.Fatalf("round trip of %q: %v\n%s", s, err, b.String())
		}
		for i := range ps {
			if again[i] != ps[i] {
				t.Fatalf("round trip changed %+v into %+v", ps[i], again[i])
			}
		}
	})
}
