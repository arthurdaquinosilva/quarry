package ui

import (
	"fmt"
	"strconv"
	"time"

	"github.com/arthurdaquinosilva/tuikit/format"
)

// count is an exact count with thousands separators, 24,000, up to a
// million; above, a short one, 3.2M, as a column of counts has no room.
func count(n int64) string {
	if n >= 1_000_000 || n <= -1_000_000 {
		return format.Count(float64(n))
	}
	s := strconv.FormatInt(n, 10)
	neg := n < 0
	if neg {
		s = s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// exact is count without the shortening: a row's position.
func exact(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// took is how long a statement ran, to the precision that matters: 0.4 ms,
// 12 ms, 1.4 s, 2 m 03 s.
func took(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%d m %02d s", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%d h %02d m", int(d.Hours()), int(d.Minutes())%60)
}
