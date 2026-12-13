// Package history keeps the statements quarry ran, and the queries saved
// by name.
//
// History is one JSON object a line in $XDG_STATE_HOME/quarry/history.jsonl
// (~/.local/state/quarry/history.jsonl), readable only by its owner, and
// trimmed to the newest entries as it grows. A statement that may carry a
// secret (a PASSWORD, IDENTIFIED BY, a connection string) has every string
// literal masked before it is written: passwords never reach the history.
//
// Saved queries are plain .sql files in $XDG_CONFIG_HOME/quarry/queries,
// one per query, named after it: they can be edited, shared and kept in
// git like any other file.
package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Entry is one statement run.
type Entry struct {
	At   time.Time `json:"at"`
	Conn string    `json:"conn"`          // the connection's name or target, never with a password
	SQL  string    `json:"sql"`           // the statement, with secrets masked
	Ms   float64   `json:"ms"`            // how long it ran
	Rows int64     `json:"rows"`          // rows changed, or -1 when it returned rows or failed
	Err  string    `json:"err,omitempty"` // its error, first line
}

// Keep is how many entries the history holds after trimming.
const Keep = 5000

// trimAt is the file size past which Add trims it.
var trimAt int64 = 4 << 20

// Store is the history file.
type Store struct {
	path string
	mu   sync.Mutex
}

// StatePath is where the history lives.
func StatePath() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "quarry", "history.jsonl")
}

// Open returns the history at path; nothing is read or made until used.
func Open(path string) *Store { return &Store{path: path} }

// Path is the file.
func (s *Store) Path() string { return s.path }

// Add appends e, masking secrets, and trims the file when it has grown.
func (s *Store) Add(e Entry, d sqltext.Dialect) error {
	e.SQL = Redact(strings.TrimSpace(e.SQL), d)
	if e.SQL == "" {
		return nil
	}
	if i := strings.IndexByte(e.Err, '\n'); i >= 0 {
		e.Err = e.Err[:i]
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	fi, serr := f.Stat()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && serr == nil && fi.Size() > trimAt {
		err = s.trim()
	}
	return err
}

// trim rewrites the file with its newest entries: at most Keep, in at
// most half of trimAt, so that it is not trimmed again at once.
func (s *Store) trim() error {
	all, err := s.read()
	if err != nil {
		return err
	}
	var lines [][]byte
	var size int64
	for i := len(all) - 1; i >= 0 && len(lines) < Keep; i-- {
		line, _ := json.Marshal(all[i])
		if size+int64(len(line))+1 > trimAt/2 {
			break
		}
		size += int64(len(line)) + 1
		lines = append(lines, line)
	}
	var b bytes.Buffer
	for i := len(lines) - 1; i >= 0; i-- {
		b.Write(append(lines[i], '\n'))
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// read returns every entry, oldest first, skipping lines it cannot read.
func (s *Store) read() ([]Entry, error) {
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.SQL != "" {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// Load returns the history, newest first, each statement once (its
// latest run).
func (s *Store) Load() ([]Entry, error) {
	s.mu.Lock()
	all, err := s.read()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []Entry
	for i := len(all) - 1; i >= 0; i-- {
		k := all[i].Conn + "\x00" + strings.Join(strings.Fields(all[i].SQL), " ")
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, all[i])
	}
	return out, nil
}

// secretWords mark a statement that may carry a secret in a string.
var secretWords = regexp.MustCompile(`(?i)password|passwd|identified\s+(by|with)|secret|token|api_?key|credential|://[^/\s]*:[^@\s]*@`)

// Redact masks every string literal of sql when the statement may carry
// a secret: CREATE USER … PASSWORD '…', ALTER USER … IDENTIFIED BY '…',
// a connection string with a password. Other statements are kept as they
// are, so the history stays useful.
func Redact(sql string, d sqltext.Dialect) string {
	if !secretWords.MatchString(sql) {
		return sql
	}
	var b strings.Builder
	for _, t := range sqltext.Lex(sql, d) {
		if t.Kind == sqltext.String {
			b.WriteString("'•••'")
			continue
		}
		b.WriteString(t.Text)
	}
	return b.String()
}

// Saved is a query saved by name.
type Saved struct {
	Name string
	SQL  string
	Mod  time.Time
	Path string
}

// SavedDir is where saved queries live.
func SavedDir() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "quarry", "queries")
}

// ListSaved returns the saved queries in dir, by name.
func ListSaved(dir string) ([]Saved, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Saved
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		info, _ := e.Info()
		var mod time.Time
		if info != nil {
			mod = info.ModTime()
		}
		out = append(out, Saved{Name: strings.TrimSuffix(e.Name(), ".sql"), SQL: string(data), Mod: mod, Path: p})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// fileName makes a query's name a safe file name: no separators, no
// leading dot, no control characters.
func fileName(name string) (string, error) {
	name = strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f, r == '/', r == '\\', r == ':', r == '*', r == '?', r == '"', r == '<', r == '>', r == '|':
			b.WriteRune('-')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.TrimLeft(b.String(), ".")
	if s == "" {
		return "", errors.New("a saved query needs a name")
	}
	if len(s) > 120 {
		s = s[:120]
	}
	return s, nil
}

// Save writes sql to dir under name, replacing a query of that name, and
// returns the name it used.
func Save(dir, name, sql string) (string, error) {
	n, err := fileName(name)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	text := strings.TrimSpace(sql) + "\n"
	tmp, err := os.CreateTemp(dir, ".saving-*.sql")
	if err != nil {
		return "", fmt.Errorf("saving %s: %w", n, err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(text)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("saving %s: %w", n, err)
	}
	// Names differing only in case are one query, as on macOS's file
	// system: on Linux's, the old file would stay beside the new one.
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if old := e.Name(); old != n+".sql" && strings.EqualFold(old, n+".sql") {
			if err := os.Remove(filepath.Join(dir, old)); err != nil {
				return "", fmt.Errorf("replacing %s: %w", strings.TrimSuffix(old, ".sql"), err)
			}
		}
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, n+".sql")); err != nil {
		return "", fmt.Errorf("saving %s: %w", n, err)
	}
	return n, nil
}

// Delete removes a saved query.
func Delete(s Saved) error { return os.Remove(s.Path) }
