package measure

import (
	"fmt"
	"math"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/check"
	"github.com/arthurdaquinosilva/quarry/internal/plan"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/tuikit/widget"
)

// The columns of the table of cases, which the Measure view and quarry
// check both draw.
const (
	ColCase = iota
	ColValue
	ColShare
	ColTime
	ColSlowest
	ColRows
	ColRead
	ColRate
)

// Columns are the table's columns, in the order of their IDs.
func Columns(r *Result) []widget.Column {
	value := "Value"
	if len(r.Columns) > 0 {
		value = safe.Line(strings.Join(r.Columns, ", "))
	}
	run, val := widget.Column{ID: ColCase, Title: "Run", Width: 18}, widget.Column{ID: ColValue, Title: value, Width: 10, Flex: true, Prio: 2}
	if len(r.Columns) == 0 {
		val.Title = "" // only what takes the room left over
	}
	share := "Of table"
	if len(r.Columns) == 0 {
		share = ""
	}
	return []widget.Column{
		run,
		val,
		{ID: ColShare, Title: share, Width: 8, Right: true, Prio: 4},
		{ID: ColTime, Title: "Usually", Width: 9, Right: true},
		{ID: ColSlowest, Title: "Slowest", Width: 8, Right: true, Prio: 5},
		{ID: ColRows, Title: "Returns", Width: 7, Right: true, Prio: 3},
		{ID: ColRead, Title: "Reads", Width: 7, Right: true, Prio: 3},
		{ID: ColRate, Title: "Calls/s a core", Width: 14, Right: true, Prio: 1},
	}
}

// Cells is a case's row, by column ID.
func Cells(r *Result, c Case) []string {
	out := make([]string, ColRate+1)
	out[ColCase] = c.Name()
	if len(c.Values) > 0 {
		out[ColValue] = safe.Line(strings.Join(c.Values, ", "))
	}
	out[ColShare] = Share(c.Share)
	if c.TimedOut {
		out[ColTime] = "over " + Ms(r.Limit)
		return out
	}
	out[ColTime], out[ColSlowest], out[ColRows], out[ColRate] = Ms(c.Median()), Ms(c.Slowest()), short(float64(c.Rows)), c.Rate()
	if c.Read >= 0 {
		out[ColRead] = short(c.Read)
	}
	return out
}

// Share writes a fraction as a percentage; "" when unknown.
func Share(v float64) string {
	switch {
	case v < 0:
		return ""
	case v < 0.001:
		return "<0.1%"
	case v > 0.999 && v < 1:
		return ">99.9%"
	case v < 0.1:
		return fmt.Sprintf("%.1f%%", v*100)
	}
	return fmt.Sprintf("%.0f%%", v*100)
}

// Level is how a case's own time is judged.
func Level(c Case) check.Level {
	switch {
	case c.TimedOut || c.Median() >= badTime:
		return check.Bad
	case c.Median() >= warnTime:
		return check.Warn
	}
	return check.Good
}

func short(v float64) string {
	v = math.Round(v)
	switch {
	case v >= 999_500_000:
		return fmt.Sprintf("%.1fG", v/1e9)
	case v >= 999_500:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 10_000:
		return fmt.Sprintf("%.0fk", v/1e3)
	}
	return plan.Rows(v)
}
