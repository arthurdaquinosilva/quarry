package checkrun

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/measure"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
)

var words = map[check.Level]string{check.Good: "good", check.Info: "info", check.Warn: "risky", check.Bad: "bad"}

var marks = map[check.Level]string{check.Good: "✓", check.Info: "·", check.Warn: "▲", check.Bad: "✕"}

// Text writes the results for a person.
func Text(w io.Writer, rs []Result) {
	file := ""
	for i, r := range rs {
		if r.File != file || i == 0 {
			if i > 0 {
				fmt.Fprintln(w)
			}
			file = r.File
			fmt.Fprintln(w, safe.Line(file))
		}
		what := fmt.Sprintf("line %d", r.Line)
		if r.Name != "" {
			what += "  " + safe.Line(r.Name)
		}
		switch {
		case r.Err != nil:
			fmt.Fprintf(w, "  ! %s  could not be checked: %s\n", what, safe.Line(r.Err.Error()))
			continue
		case r.Report == nil:
			fmt.Fprintf(w, "  - %s  skipped: %s\n", what, safe.Line(r.Skipped))
			continue
		}
		p := r.Report
		verdict := map[check.Level]string{check.Warn: "risky: ", check.Bad: "bad: "}[p.Verdict]
		fmt.Fprintf(w, "  %s %s  %s%s\n", marks[p.Verdict], what, verdict, safe.Line(p.Headline))
		for _, l := range r.times() {
			fmt.Fprintf(w, "      %s\n", safe.Line(l))
		}
		if p.Verdict < check.Warn && !r.TooSlow {
			continue
		}
		if r.Allow != "" {
			fmt.Fprintf(w, "      allowed: %s\n", safe.Line(r.Allow))
			continue
		}
		fixed := map[string]bool{}
		for _, f := range p.Findings {
			if f.Level < check.Warn {
				continue
			}
			grows := ""
			if f.Growth != "" {
				grows = " (cost grows " + f.Growth + ")"
			}
			fmt.Fprintf(w, "      %s %s: %s%s\n", marks[f.Level], safe.Line(f.Topic), safe.Line(f.Title), grows)
			for _, t := range f.Text {
				fmt.Fprintf(w, "        %s\n", safe.Line(t))
			}
			if f.Fix != "" && !fixed[f.Fix] {
				fixed[f.Fix] = true
				fmt.Fprintf(w, "        would help: %s\n", safe.Line(f.Fix))
			}
		}
	}
	if len(rs) > 0 {
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, Tally(rs).String())
	if small := smallest(rs); small != "" {
		fmt.Fprintln(w, small)
	}
}

// smallest says once, for the whole run, that small tables were judged by
// their indexes.
func smallest(rs []Result) string {
	n := 0
	for _, r := range rs {
		if r.Report != nil && r.Report.Small {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d judged on small or empty tables: that finds missing indexes, but not a query slow only for the rows it matches.", n)
}

func (c Count) String() string {
	parts := []string{fmt.Sprintf("%d good", c.Good)}
	for _, x := range []struct {
		n    int
		what string
	}{{c.Risky, "risky"}, {c.Bad, "bad"}, {c.Slow, "too slow"}, {c.Allowed, "risky but allowed"}, {c.Skipped, "skipped"}, {c.Errors, "could not be checked"}} {
		if x.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", x.n, x.what))
		}
	}
	if c.Judged() == 0 && c.Errors == 0 {
		return "nothing was checked: no SELECT, INSERT, UPDATE, DELETE or MERGE in those files"
	}
	return strings.Join(parts, ", ")
}

// GitHub writes workflow commands, which GitHub Actions shows on the
// lines of a pull request.
func GitHub(w io.Writer, rs []Result) {
	for _, r := range rs {
		level, title, msg := "", "", ""
		switch {
		case r.Err != nil:
			level, title, msg = "error", "quarry: could not be checked", r.Err.Error()
		case r.Report == nil || r.Report.Verdict < check.Warn && !r.TooSlow || r.Allow != "":
			continue
		case r.Report.Verdict < check.Warn:
			level, title, msg = "error", "quarry: too slow", r.Measured.Headline
		default:
			level = "warning"
			if r.Fails {
				level = "error"
			}
			title, msg = "quarry: "+words[r.Report.Verdict]+" query", r.Report.Headline
			if r.Measured != nil {
				msg += " " + r.Measured.Headline
			}
			seen := map[string]bool{}
			for _, f := range r.Report.Findings {
				if f.Level >= check.Warn && f.Fix != "" && !seen[f.Fix] {
					seen[f.Fix] = true
					msg += "\nWould help: " + f.Fix
				}
			}
		}
		if r.File == Stdin {
			fmt.Fprintf(w, "::%s title=%s::%s\n", level, property(title), data(msg))
			continue
		}
		fmt.Fprintf(w, "::%s file=%s,line=%d,title=%s::%s\n", level, property(r.File), r.Line, property(title), data(msg))
	}
}

// Stdin is the name statements read from standard input go by.
const Stdin = "(stdin)"

// data and property escape text for a workflow command, so nothing in it
// can end the command or start another.
func data(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(safe.Text(s))
}

func property(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C").Replace(safe.Line(s))
}

type jsonFinding struct {
	Level  string   `json:"level"`
	Topic  string   `json:"topic"`
	Title  string   `json:"title"`
	Growth string   `json:"growth,omitempty"`
	Text   []string `json:"text,omitempty"`
	Fix    string   `json:"fix,omitempty"`
}

type jsonResult struct {
	File      string        `json:"file"`
	Line      int           `json:"line"`
	Name      string        `json:"name,omitempty"`
	Statement string        `json:"statement"`
	Verdict   string        `json:"verdict,omitempty"`
	Headline  string        `json:"headline,omitempty"`
	Reads     *float64      `json:"reads,omitempty"`
	Returns   *float64      `json:"returns,omitempty"`
	Writes    *float64      `json:"writes,omitempty"`
	Findings  []jsonFinding `json:"findings,omitempty"`
	Caveats   []string      `json:"caveats,omitempty"`
	Allowed   string        `json:"allowed,omitempty"`
	Skipped   string        `json:"skipped,omitempty"`
	Measured  *jsonMeasured `json:"measured,omitempty"`
	NotRun    string        `json:"not_measured,omitempty"`
	TooSlow   bool          `json:"too_slow,omitempty"`
	Error     string        `json:"error,omitempty"`
	Fails     bool          `json:"fails"`
}

type jsonMeasured struct {
	Headline  string     `json:"headline"`
	Columns   []string   `json:"columns,omitempty"`
	RoundTrip float64    `json:"round_trip_ms"`
	Cases     []jsonCase `json:"cases"`
	Notes     []string   `json:"notes,omitempty"`
}

type jsonCase struct {
	Kind     string   `json:"kind"`
	Values   []string `json:"values,omitempty"`
	Share    *float64 `json:"share,omitempty"`
	Runs     int      `json:"runs"`
	Median   *float64 `json:"median_ms,omitempty"`
	Slowest  *float64 `json:"slowest_ms,omitempty"`
	Rows     *int64   `json:"returns,omitempty"`
	Read     *float64 `json:"reads,omitempty"`
	PerCore  *float64 `json:"calls_per_second_per_core,omitempty"`
	TimedOut bool     `json:"timed_out,omitempty"`
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func measuredJSON(m *measure.Result) *jsonMeasured {
	if m == nil {
		return nil
	}
	out := &jsonMeasured{Headline: m.Headline, Columns: m.Columns, RoundTrip: ms(m.RoundTrip), Notes: m.Caveats}
	for _, c := range m.Cases {
		j := jsonCase{Kind: c.Kind, Values: c.Values, Runs: len(c.Took), TimedOut: c.TimedOut}
		if c.Share >= 0 {
			j.Share = &c.Share
		}
		if len(c.Took) > 0 {
			med, slow, rate := ms(c.Median()), ms(c.Slowest()), math.Round(c.PerCore())
			j.Median, j.Slowest, j.PerCore, j.Rows = &med, &slow, &rate, &c.Rows
		}
		if c.Read >= 0 {
			j.Read = &c.Read
		}
		out.Cases = append(out.Cases, j)
	}
	return out
}

// times are the lines that say how long a statement measured took.
func (r Result) times() []string {
	if r.Measured == nil {
		if r.Unmeasured != "" {
			return []string{"not measured: " + r.Unmeasured}
		}
		return nil
	}
	head := "measured: " + r.Measured.Headline
	if r.TooSlow {
		head = "too slow: " + r.Measured.Headline
	}
	out := []string{head}
	for _, c := range r.Measured.Cases {
		l := "  " + c.Name()
		if len(c.Values) > 0 {
			l += " (" + strings.Join(c.Values, ", ") + ")"
		}
		if c.TimedOut {
			out = append(out, l+": stopped at the limit")
			continue
		}
		out = append(out, fmt.Sprintf("%s: usually %s, slowest %s, %s calls a second a core", l, measure.Ms(c.Median()), measure.Ms(c.Slowest()), c.Rate()))
	}
	return out
}

// JSON writes the results for a program. Numbers of rows are the
// database's estimates, and left out when it gives none.
func JSON(w io.Writer, rs []Result) error {
	c := Tally(rs)
	out := struct {
		Good       int          `json:"good"`
		Risky      int          `json:"risky"`
		Bad        int          `json:"bad"`
		TooSlow    int          `json:"too_slow"`
		Allowed    int          `json:"allowed"`
		Skipped    int          `json:"skipped"`
		Errors     int          `json:"errors"`
		Statements []jsonResult `json:"statements"`
	}{c.Good, c.Risky, c.Bad, c.Slow, c.Allowed, c.Skipped, c.Errors, []jsonResult{}}
	known := func(v float64) *float64 {
		if v < 0 {
			return nil
		}
		return &v
	}
	for _, r := range rs {
		j := jsonResult{File: r.File, Line: r.Line, Name: r.Name, Statement: r.Stmt, Allowed: r.Allow, Skipped: r.Skipped, Fails: r.Fails}
		if r.Err != nil {
			j.Error = r.Err.Error()
		}
		j.Measured, j.NotRun, j.TooSlow = measuredJSON(r.Measured), r.Unmeasured, r.TooSlow
		if p := r.Report; p != nil {
			j.Verdict, j.Headline, j.Caveats, j.Reads = words[p.Verdict], p.Headline, p.Caveats, known(p.Reads)
			if p.Write != "" {
				j.Writes = known(p.Returns)
			} else {
				j.Returns = known(p.Returns)
			}
			for _, f := range p.Findings {
				j.Findings = append(j.Findings, jsonFinding{words[f.Level], f.Topic, f.Title, f.Growth, f.Text, f.Fix})
			}
		}
		out.Statements = append(out.Statements, j)
	}
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(out)
}
