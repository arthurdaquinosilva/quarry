// Package settings keeps quarry's own preferences, apart from the
// connections: a small file of key = value lines beside connections.toml.
package settings

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Settings are quarry's preferences.
type Settings struct {
	// Vi turns on vi keys in the editor.
	Vi bool
	// RestoreTabs reopens the last session's query tabs.
	RestoreTabs bool
	// PreviewWrites runs an UPDATE, DELETE or INSERT first in a
	// transaction rolled back, and shows what it would do.
	PreviewWrites bool
	// ManualCommit begins a transaction before the first write, so that
	// nothing is kept until COMMIT.
	ManualCommit bool
}

// Defaults are the settings before any are saved.
func Defaults() Settings { return Settings{RestoreTabs: true, PreviewWrites: true} }

// Path is where the settings live, beside connectionsPath.
func Path(connectionsPath string) string {
	return filepath.Join(filepath.Dir(connectionsPath), "settings.toml")
}

// Load reads path; a missing file gives the defaults. An unknown key or a
// bad value is an error that names its line, never ignored.
func Load(path string) (Settings, error) {
	s := Defaults()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return s, fmt.Errorf("%s:%d: want key = value", path, n)
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"`)
		switch k {
		case "editor":
			switch v {
			case "vi", "vim":
				s.Vi = true
			case "default", "readline", "":
				s.Vi = false
			default:
				return s, fmt.Errorf("%s:%d: editor is vi or default, not %q", path, n, v)
			}
		case "restore_tabs", "preview_writes", "manual_commit":
			b, err := strconv.ParseBool(v)
			if err != nil {
				return s, fmt.Errorf("%s:%d: %s is true or false, not %q", path, n, k, v)
			}
			*map[string]*bool{"restore_tabs": &s.RestoreTabs, "preview_writes": &s.PreviewWrites, "manual_commit": &s.ManualCommit}[k] = b
		default:
			return s, fmt.Errorf("%s:%d: unknown setting %q (editor, restore_tabs, preview_writes, manual_commit)", path, n, k)
		}
	}
	return s, sc.Err()
}

// Save writes s to path, through a temporary file.
func Save(path string, s Settings) error {
	vals := map[string]string{"editor": `"default"`, "restore_tabs": strconv.FormatBool(s.RestoreTabs),
		"preview_writes": strconv.FormatBool(s.PreviewWrites), "manual_commit": strconv.FormatBool(s.ManualCommit)}
	if s.Vi {
		vals["editor"] = `"vi"`
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# quarry's settings; quarry writes this file when you change them in the app.\n")
	b.WriteString("# editor        \"vi\" for vi keys in the editor (ctrl+v toggles them), or \"default\".\n")
	b.WriteString("# restore_tabs    reopen the last session's query tabs.\n")
	b.WriteString("# preview_writes  run UPDATE, DELETE and INSERT first in a transaction rolled back, to show what they do.\n")
	b.WriteString("# manual_commit   begin a transaction before the first write: nothing is kept until you commit.\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "%s = %s\n", k, vals[k])
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".settings-*.toml")
	if err != nil {
		return err
	}
	if _, err := tmp.WriteString(b.String()); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
