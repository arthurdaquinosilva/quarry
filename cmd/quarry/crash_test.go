package main

import (
	"os"
	"strings"
	"testing"

	"github.com/arthurdaquinosilva/quarry/internal/ui"
)

func TestCrashIsReported(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var report string
	g := guarded{ui.New(ui.Options{}), &report}
	again := func() (r any) {
		defer func() { r = recover() }()
		defer g.recover()
		panic("boom")
	}()
	if again != "boom" {
		t.Fatalf("the panic did not go on: %v", again)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(data); !strings.Contains(s, "panic: boom") || !strings.Contains(s, "crash_test.go") {
		t.Errorf("report:\n%s", s)
	}
	if fi, _ := os.Stat(report); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}
