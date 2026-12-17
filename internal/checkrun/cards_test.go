package checkrun

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/measure"
	"github.com/arthurdaquinosilva/tuikit/layout"
	"github.com/arthurdaquinosilva/tuikit/style"
)

func sample() []Result {
	risky := &check.Report{Verdict: check.Warn, Headline: "Reads all 20,003 rows of customers", Reads: 20003, Returns: 5,
		Findings: []check.Finding{{Level: check.Warn, Topic: "customers", Title: "Reads all", Growth: "with the table",
			Text: []string{strings.Repeat("long words ", 30)}, Fix: "CREATE INDEX ON customers (" + strings.Repeat("a", 150) + ");"}}}
	return []Result{
		{Item: Item{File: "a.sql", Line: 1, Name: "Get"}, Report: &check.Report{Headline: "fine", Reads: 1, Small: true}},
		{Item: Item{File: "a.sql", Line: 12345, Name: "List\x1b[31m日本語日本語日本語日本語日本語"}, Report: risky, Fails: true},
		{Item: Item{File: "a.sql", Line: 8, Name: "Timed"}, Report: &check.Report{Headline: "fine", Reads: 1}, TooSlow: true, Fails: true,
			Measured: &measure.Result{Columns: []string{"kind"}, Limit: time.Second, Verdict: check.Bad, Headline: "Takes 1 ms, and \x1b]0;y\a more",
				Cases: []measure.Case{{Kind: "as written", Same: "common", Values: []string{"a\x1b[2J"}, Share: 0.5, Took: []time.Duration{time.Millisecond}, Rows: 3, Read: 4},
					{Kind: "rare", Values: []string{strings.Repeat("long ", 40)}, Share: 0.0001, TimedOut: true, Read: -1}},
				Findings: []check.Finding{{Level: check.Bad, Topic: "values", Title: "It decides", Text: []string{strings.Repeat("words ", 40)}}}}},
		{Item: Item{File: "a.sql", Line: 9, Name: "Export", Allow: "nightly"}, Report: risky},
		{Item: Item{File: strings.Repeat("deep/", 40) + "b.sql", Line: 2, Stmt: "select\n\tnope " + strings.Repeat("x, ", 300)}, Err: errors.New("no\x1b]0;x\a such column")},
		{Item: Item{File: strings.Repeat("deep/", 40) + "b.sql", Line: 3, Stmt: "create table x (a int)"}, Skipped: "CREATE has no plan to judge"},
	}
}

// TestCards checks that the cards are whole at every width, in every theme
// and card style, and that nothing from a file steers the terminal.
func TestCards(t *testing.T) {
	defer func() { style.SetCards(""); style.Set("dark") }()
	for _, cs := range style.CardStyles() {
		style.SetCards(cs)
		for _, theme := range style.Names() {
			style.Set(theme)
			for _, w := range []int{1, 50, 64, 80, 100, 120, 300} {
				var b bytes.Buffer
				Cards(&b, sample(), w)
				out, want := b.String(), max(MinWidth, min(maxWidth, w))
				cards, _, _ := strings.Cut(out, "\n\n   ")
				for _, l := range strings.Split(cards, "\n") {
					if l != "" && layout.Width(l) != want {
						t.Fatalf("%s %s %d: a line is %d wide: %q", cs, theme, w, layout.Width(l), l)
					}
				}
				for _, l := range strings.Split(out, "\n") {
					if layout.Width(l) > want {
						t.Fatalf("%s %s %d: too wide: %q", cs, theme, w, l)
					}
				}
				if strings.Contains(out, "\x1b]0") || strings.Contains(out, "\a") || strings.Contains(out, "\x1b[2J") || strings.Contains(out, "List\x1b[31m") {
					t.Fatalf("control characters got through: %q", out)
				}
				for _, s := range []string{"risky", "allowed", "not checked", "skipped", "good", "too slow", "over 1 s", "Would help", "b.sql", "such column"} {
					if !strings.Contains(out, s) {
						t.Errorf("%s %s %d: lacks %q\n%s", cs, theme, w, s, out)
					}
				}
			}
		}
	}
	var b bytes.Buffer
	Cards(&b, nil, 80)
	if !strings.Contains(b.String(), "nothing was checked") {
		t.Errorf("%q", b.String())
	}
}
