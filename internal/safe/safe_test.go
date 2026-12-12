package safe

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLine(t *testing.T) {
	for in, want := range map[string]string{
		"plain":              "plain",
		"a\nb":               "a↵b",
		"a\r\nb":             "a↵b",
		"a\tb":               "a b",
		"\x1b[31mred\x1b[0m": "␛[31mred␛[0m",
		"\x07bell":           "␇bell",
		"del\x7f":            "del␡",
		"\xffbad":            "�bad",
		"evil\u202egnp.exe":  "evil�gnp.exe",
		"\u0085next":         "�next",
		"café 東京 👩\u200d💻":   "café 東京 👩\u200d💻",
	} {
		if got := Line(in); got != want {
			t.Errorf("Line(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Text("a\r\nb\nc"); got != "a\nb\nc" {
		t.Errorf("Text kept %q", got)
	}
	long := strings.Repeat("é", MaxLen)
	if got := Line(long); len(got) > MaxLen+8 || !strings.HasSuffix(got, "…") {
		t.Errorf("Line of %d bytes kept %d", len(long), len(got))
	}
}

// Nothing Line returns can steer a terminal.
func FuzzLine(f *testing.F) {
	for _, s := range []string{"\x1b]0;title\x07", "\x9b31m", "a\u2066b", "\xc3"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, out := range []string{Line(s), Text(s)} {
			if !utf8.ValidString(out) {
				t.Fatalf("invalid UTF-8 from %q", s)
			}
			for _, r := range out {
				if r < 0x20 && r != '\n' || r >= 0x7f && r < 0xa0 || isBidi(r) {
					t.Fatalf("%q kept control %U", s, r)
				}
			}
		}
		if strings.ContainsRune(Line(s), '\n') {
			t.Fatalf("Line(%q) has a newline", s)
		}
	})
}
