package editor

import (
	"strings"
	"testing"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

// vimKeys reads vim notation: plain characters, and <esc>, <cr>, <bs>,
// <c-d> and the like.
func vimKeys(s string) []tea.KeyMsg {
	named := map[string]tea.KeyMsg{
		"esc": {Type: tea.KeyEsc}, "cr": {Type: tea.KeyEnter}, "bs": {Type: tea.KeyBackspace},
		"c-d": {Type: tea.KeyCtrlD}, "c-u": {Type: tea.KeyCtrlU}, "c-y": {Type: tea.KeyCtrlY},
		"space": {Type: tea.KeySpace, Runes: []rune{' '}},
	}
	var out []tea.KeyMsg
	for s != "" {
		if s[0] == '<' {
			if end := strings.IndexByte(s, '>'); end > 0 {
				if k, ok := named[s[1:end]]; ok {
					out = append(out, k)
					s = s[end+1:]
					continue
				}
			}
		}
		r, size := utf8.DecodeRuneInString(s)
		if r == ' ' {
			out = append(out, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
		} else {
			out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		s = s[size:]
	}
	return out
}

// viEditor holds text with | marking the cursor, in normal mode.
func viEditor(text string) *Editor {
	at := strings.Index(text, "|")
	e := New(strings.Replace(text, "|", "", 1))
	e.SetVi(true)
	e.goTo(len([]rune(text[:at])))
	return e
}

func shown(e *Editor) string {
	t := e.flat()
	o := e.cur()
	return string(t[:o]) + "|" + string(t[o:])
}

func TestVi(t *testing.T) {
	for _, c := range []struct{ name, start, keys, want string }{
		{"x", "sel|ect 1", "x", "sel|ct 1"},
		{"3x", "|select", "3x", "|ect"},
		{"dw", "select |name from t", "dw", "select |from t"},
		{"dw at line end", "select |name\nfrom t", "dw", "select| \nfrom t"},
		{"cw", "select |name from t<", "cwid<esc>", "select i|d from t<"},
		{"ciw", "select na|me from t", "ciwid<esc>", "select i|d from t"},
		{"daw", "select |name from t", "daw", "select |from t"},
		{"di(", "count(dist|inct id)", "di(", "count(|)"},
		{"ca'", "where a = 'o|ld' and", "ca'5<esc>", "where a = |5 and"},
		{"ci\"", `select "Na|me" from t`, `ci"id<esc>`, `select "i|d" from t`},
		{"dd", "a\n|b\nc", "dd", "a\n|c"},
		{"dd last", "a\nb\n|c", "dd", "a\n|b"},
		{"2dd", "|a\nb\nc", "2dd", "|c"},
		{"dj", "a\n|b\nc\nd", "dj", "a\n|d"},
		{"dk at column 0", "a\nb\n|c\nd", "dk", "a\n|d"},
		{"dG", "a\n|b\nc", "dG", "|a"},
		{"dgg", "a\nb\n|c\nd", "dgg", "|d"},
		{"yyp", "|a\nb", "yyp", "a\n|a\nb"},
		{"yyP", "a\n|b", "yyP", "a\n|b\nb"},
		{"yy p on the last line", "a\n|b", "yyp", "a\nb\n|b"},
		{"ywP", "|select 1", "ywP", "select| select 1"},
		{"D", "select |name from t", "D", "select| "},
		{"C", "select |name from t", "Cid<esc>", "select i|d"},
		{"o", "  sel|ect", "ofrom<esc>", "  select\n  fro|m"},
		{"O", "sel|ect", "Ofirst<esc>", "firs|t\nselect"},
		{"A", "sel|ect", "A 1<esc>", "select |1"},
		{"I", "  sel|ect", "I-- <esc>", "  --| select"},
		{"J", "|select\n  1", "J", "select| 1"},
		{"r", "|select", "rS", "|Select"},
		{"~", "|select", "~~", "SE|lect"},
		{"gUiw", "|select 1", "gUiw", "|SELECT 1"},
		{"guu", "SEL|ECT 1", "guu", "|select 1"},
		{">>", "|select", ">>", "    |select"},
		{"<<", "    se|lect", "<<", "|select"},
		{"f and ;", "|a,b,c,d", "f,;", "a,b|,c,d"},
		{"dt", "|select 1, 2", "dt,", "|, 2"},
		{"df", "|select 1, 2", "df,", "| 2"},
		{"%", "count|(x(y))", "%", "count(x(y)|)"},
		{"d%", "f|(x)y", "d%", "f|y"},
		{"$ and 0", "a|bc", "$", "ab|c"},
		{"w b e", "|one two three", "wwbe", "one tw|o three"},
		{"undo", "|abc", "xxu", "|bc"},
		{"undo the whole insert", "|", "iselect 1 from t<esc>u", "|"},
		{"redo", "|abc", "xu<c-y>", "|bc"},
		{"dot after x", "|abcd", "x..", "|d"},
		{"dot after cw", "|a b c", "cwx<esc>w.", "x |x c"},
		{"dot after dd", "|a\nb\nc", "dd.", "|c"},
		{"visual d", "s|elect", "vlld", "s|ct"},
		{"visual y p", "|ab", "vly$p", "aba|b"},
		{"visual line d", "a\n|b\nc\nd", "Vjd", "a\n|d"},
		{"visual iw c", "select na|me", "viwcid<esc>", "select i|d"},
		{"visual U", "|select 1", "veU", "|SELECT 1"},
		{"search", "|select a from t where a", "/a<cr>n", "select a from t where |a"},
		{"search back", "select a from t where |b", "?from<cr>", "select a |from t where b"},
		{"star", "|id, name, id", "*", "id, name, |id"},
		{"count G", "a\nb\n|c", "2G", "a\n|b\nc"},
		{"gg", "a\nb\n|c", "gg", "|a\nb\nc"},
		{"paragraph", "|a\nb\n\nc", "}", "a\nb\n|\nc"},
		{"esc drops a half command", "|abc", "d<esc>x", "|bc"},
		{"cc keeps indent", "  sel|ect\nx", "ccfrom<esc>", "  fro|m\nx"},
		{"S", "  sel|ect", "Sx<esc>", "  |x"},
		{"s", "|select", "2sS<esc>", "|Slect"},
		{"X", "sel|ect", "X", "se|ect"},
		{"P chars", "a|c", "ylhP", "|cac"},
		{"Y", "|a\nb", "Yjp", "a\nb\n|a"},
	} {
		e := viEditor(c.start)
		for _, k := range vimKeys(c.keys) {
			e.Key(k, 10)
		}
		if got := shown(e); got != c.want {
			t.Errorf("%s: %q with %q\n got %q\nwant %q", c.name, c.start, c.keys, got, c.want)
		}
		if e.Mode() != Normal {
			t.Errorf("%s: ends in %v", c.name, e.Mode())
		}
	}
}

func TestViModesAndStatus(t *testing.T) {
	e := viEditor("|select 1")
	if e.WantsEsc() || e.Mode() != Normal || e.ViStatus() != "NORMAL" {
		t.Fatalf("start: %v %q", e.Mode(), e.ViStatus())
	}
	for _, k := range vimKeys("2d") {
		e.Key(k, 10)
	}
	if !e.WantsEsc() || e.ViStatus() != "NORMAL 2d" {
		t.Errorf("half typed: %q", e.ViStatus())
	}
	e.Key(vimKeys("<esc>")[0], 10)
	e.Key(vimKeys("i")[0], 10)
	if e.Mode() != Insert || !e.Typing() || !e.WantsEsc() {
		t.Errorf("insert: %v", e.Mode())
	}
	e.Key(vimKeys("<esc>")[0], 10)
	e.Key(vimKeys("V")[0], 10)
	if a, b, ok := e.Selection(); !ok || a != 0 || b != 8 {
		t.Errorf("line selection: %d %d %v", a, b, ok)
	}
	e.Key(vimKeys("<esc>")[0], 10)
	for _, k := range vimKeys("/zzz<cr>") {
		e.Key(k, 10)
	}
	if !strings.Contains(e.ViStatus(), "not found") {
		t.Errorf("search: %q", e.ViStatus())
	}
	e.SetVi(false)
	if e.Mode() != Insert || e.ViStatus() != "" {
		t.Error("vi off")
	}
}

// FuzzVi types any keys in vi mode: nothing panics, and the cursor stays
// in the text.
func FuzzVi(f *testing.F) {
	f.Add("select a,\n  b from (t)", "dwcwx<esc>u.vjdp%d%yyPJ~gUiw/b<cr>n3x")
	f.Add("", "ddxpPJoO<esc>")
	f.Add("a\n\nb", "Vjd}{dGggdgg")
	f.Fuzz(func(t *testing.T, text, ks string) {
		e := New(text)
		e.SetVi(true)
		for _, k := range vimKeys(ks) {
			e.Key(k, 5)
			if e.row < 0 || e.row >= len(e.lines) || e.col < 0 || e.col > len(e.lines[e.row]) {
				t.Fatalf("cursor %d:%d outside the text after %q", e.row, e.col, ks)
			}
		}
		e.View(40, 8, ViewOptions{Focused: true, Error: -1})
	})
}
