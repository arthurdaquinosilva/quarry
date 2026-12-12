package conn

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://app:s3cret@db.internal:5432/shop?sslmode=require": "postgres · app@db.internal:5432/shop",
		"postgresql://localhost/analytics":                            "postgres · localhost/analytics",
		"mysql://root:pw@127.0.0.1:3306/crm":                          "mysql · root@127.0.0.1:3306/crm",
		"sqlite:./data/app.db":                                        "sqlite · app.db",
		"sqlite:///var/lib/x.sqlite":                                  "sqlite · x.sqlite",
		"chinook.sqlite3":                                             "sqlite · chinook.sqlite3",
	} {
		got, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q): %v", in, err)
			continue
		}
		if got.String() != want {
			t.Errorf("Parse(%q) = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "redis://x", "notes.txt", "sqlite:"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
}

// A password must never reach the screen, logs or error messages.
func TestPasswordNeverShown(t *testing.T) {
	for _, in := range []string{"postgres://u:hunter2@h/db", "mysql://u:hunter2@h:3306/db", "postgres://u:hunter2@[bad/db"} {
		tg, err := Parse(in)
		out := tg.String()
		if err != nil {
			out += err.Error()
		}
		if strings.Contains(out, "hunter2") {
			t.Errorf("%q leaked its password: %q", in, out)
		}
		if err == nil && !tg.HasPass {
			t.Errorf("%q: HasPass false", in)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add("postgres://u:pw@h:1/d")
	f.Add("sqlite:a.db")
	f.Fuzz(func(t *testing.T, s string) {
		tg, err := Parse(s)
		if err == nil {
			_ = tg.String()
		}
	})
}
