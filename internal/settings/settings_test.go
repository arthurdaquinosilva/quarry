package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.toml")
	s, err := Load(path)
	if err != nil || s != Defaults() {
		t.Fatalf("missing file: %+v %v", s, err)
	}
	want := Settings{Vi: true, RestoreTabs: false, PreviewWrites: false, ManualCommit: true}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(path); err != nil || got != want {
		t.Errorf("got %+v %v", got, err)
	}
}

func TestBadLinesAreSaid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.toml")
	for _, bad := range []string{"editor = emacs", "colour = red", "restore_tabs = maybe", "just words"} {
		os.WriteFile(path, []byte("# ok\n"+bad+"\n"), 0o600)
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), ":2:") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
