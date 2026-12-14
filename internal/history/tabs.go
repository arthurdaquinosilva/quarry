package history

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Tab is a query tab as it was left: its text and where the cursor was.
type Tab struct {
	Text   string `json:"text"`
	Offset int    `json:"offset"`
}

// Tabs are a connection's query tabs, kept between runs.
type Tabs struct {
	Active int   `json:"active"`
	Tabs   []Tab `json:"tabs"`
}

// TabsDir is where tabs are kept, one file a connection.
func TabsDir() string { return filepath.Join(filepath.Dir(StatePath()), "tabs") }

// tabsFile names the file for the connection known as key (its saved name,
// or its connection string, which holds no password): a hash, so the name
// says nothing about the database.
func tabsFile(dir, key string) string {
	h := sha256.Sum256([]byte(key))
	return filepath.Join(dir, hex.EncodeToString(h[:8])+".json")
}

// LoadTabs reads the tabs kept for key; none, and no error, when there
// are none.
func LoadTabs(dir, key string) (Tabs, error) {
	var t Tabs
	data, err := os.ReadFile(tabsFile(dir, key))
	if errors.Is(err, fs.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal(data, &t); err != nil {
		return Tabs{}, err
	}
	return t, nil
}

// SaveTabs keeps t for key, through a temporary file so a crash cannot
// leave half of it. A statement that may carry a secret has its strings
// masked, as in the history. Tabs that are all empty remove the file.
func SaveTabs(dir, key string, t Tabs, d sqltext.Dialect) error {
	path := tabsFile(dir, key)
	empty := true
	for i := range t.Tabs {
		if t.Tabs[i].Text != "" {
			empty = false
		}
		if r := Redact(t.Tabs[i].Text, d); r != t.Tabs[i].Text {
			t.Tabs[i].Text, t.Tabs[i].Offset = r, 0
		}
	}
	if empty {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tabs-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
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
