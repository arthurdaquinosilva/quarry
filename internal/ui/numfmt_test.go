package ui

import (
	"testing"
	"time"
)

func TestNumbers(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 24000: "24,000", 999999: "999,999", 3_200_000: "3.20M", -1500: "-1,500"} {
		if got := count(n); got != want {
			t.Errorf("count(%d) = %q, want %q", n, got, want)
		}
	}
	if exact(12_345_678) != "12,345,678" {
		t.Error(exact(12_345_678))
	}
	for d, want := range map[time.Duration]string{400 * time.Microsecond: "0.4 ms", 12 * time.Millisecond: "12 ms", 1400 * time.Millisecond: "1.4 s", 123 * time.Second: "2 m 03 s"} {
		if got := took(d); got != want {
			t.Errorf("took(%v) = %q, want %q", d, got, want)
		}
	}
}
