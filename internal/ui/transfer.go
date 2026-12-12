package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arthurdaquinosilva/quarry/internal/db"
	"github.com/arthurdaquinosilva/quarry/internal/profile"
	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
	"github.com/arthurdaquinosilva/quarry/internal/transfer"
	"github.com/arthurdaquinosilva/tuikit/format"
)

// job is an export or import running in the background: one at a time,
// shown in the footer, stopped with ctrl+c.
type job struct {
	verb    string // exporting, importing
	what    string // to orders.csv, into orders
	rows    atomic.Int64
	cancel  context.CancelFunc
	started time.Time
	gen     int
}

type jobTickMsg struct{ gen int }

type jobDoneMsg struct {
	gen    int
	rows   int64
	err    error
	note   string
	reload bool // the catalog changed: an import adds rows
	edits  *editsDoneMsg
	// keepErr: the work reports its own error (in edits)
	keepErr bool
}

func (m Model) jobTick() tea.Cmd {
	gen := m.job.gen
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg { return jobTickMsg{gen} })
}

func (j *job) status() string {
	return fmt.Sprintf("%s %s: %s rows, %s · ctrl+c stops", j.verb, j.what, count(j.rows.Load()), took(time.Since(j.started)))
}

var jobGen int

// startJob runs work in the background, with a cancellable context and a
// counter for its progress.
func (m Model) startJob(verb, what string, work func(ctx context.Context, rows *atomic.Int64) jobDoneMsg) (Model, tea.Cmd) {
	if m.job != nil {
		m.note, m.noteErr = "an export or import is running: ctrl+c stops it", true
		return m, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	jobGen++
	j := &job{verb: verb, what: what, cancel: cancel, started: time.Now(), gen: jobGen}
	m.job = j
	run := func() tea.Msg {
		defer cancel()
		done := work(ctx, &j.rows)
		done.gen = j.gen
		if ctx.Err() != nil && done.err != nil {
			done.err = errStopped
		}
		return done
	}
	return m, tea.Batch(run, m.jobTick())
}

func (m Model) updateJob(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case jobTickMsg:
		if m.job != nil && m.job.gen == msg.gen {
			return m, m.jobTick()
		}
	case jobDoneMsg:
		if m.job == nil || m.job.gen != msg.gen {
			return m, nil
		}
		m.job = nil
		if msg.edits != nil {
			return m.updateEditsDone(*msg.edits)
		}
		switch {
		case errors.Is(msg.err, errStopped):
			m.note, m.noteErr = "stopped: nothing was kept", false
		case msg.err != nil:
			m.note, m.noteErr = safe.Line(msg.err.Error()), true
		default:
			m.note, m.noteErr = msg.note, false
		}
		if msg.reload && msg.err == nil {
			return m, m.reloadCatalog()
		}
	}
	return m, nil
}

// dialectName is the transfer package's name for a dialect.
func dialectName(d sqltext.Dialect) string {
	switch d {
	case sqltext.MySQL:
		return "mysql"
	case sqltext.SQLite:
		return "sqlite"
	}
	return "postgres"
}

// expandPath reads ~ and makes a path absolute, for messages.
func expandPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[1:])
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return p
}

// fileStem makes a table's name a file name.
func fileStem(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '-'
		}
		return r
	}, name)
	if name = strings.TrimLeft(name, "."); name == "" {
		return "result"
	}
	return name
}

// fromTable guesses the table a SELECT reads, for the file's name and
// the INSERTs of a .sql export: the one name after FROM, with no join.
func fromTable(stmt string, d sqltext.Dialect) string {
	return strings.Join(fromTableParts(stmt, d), ".")
}

// fromTableParts is the name after FROM, in its parts: schema, table.
func fromTableParts(stmt string, d sqltext.Dialect) []string {
	var toks []sqltext.Token
	for _, t := range sqltext.Lex(stmt, d) {
		if t.Kind != sqltext.Space && t.Kind != sqltext.Comment {
			toks = append(toks, t)
		}
	}
	var name []string
	for i, t := range toks {
		if t.Is("JOIN") || (t.Kind == sqltext.Punct && t.Text == "," && name != nil) {
			return nil
		}
		if !t.Is("FROM") || i+1 >= len(toks) || name != nil {
			continue
		}
		var parts []string
		for j := i + 1; j < len(toks); j += 2 {
			if toks[j].Kind != sqltext.Word && toks[j].Kind != sqltext.Quoted {
				break
			}
			if toks[j].Kind == sqltext.Word && sqltext.IsKeyword(toks[j]) {
				break
			}
			parts = append(parts, sqltext.Ident(toks[j]))
			if j+1 >= len(toks) || toks[j+1].Text != "." {
				break
			}
		}
		name = parts
	}
	return name
}

// askExport asks where to write the rows of stmt, then writes them.
func (m Model) askExport(stmt, table string) (Model, tea.Cmd) {
	stem := table
	if i := strings.LastIndexByte(stem, '.'); i >= 0 {
		stem = stem[i+1:]
	}
	if stem == "" {
		stem = "result"
	}
	in := newInput()
	in.Prompt = ""
	in.SetValue(fileStem(stem) + ".csv")
	in.CursorEnd()
	in.Focus()
	m.prompt = &prompt{label: "export to (.csv .tsv .json .jsonl .sql .md .parquet)", in: in, done: func(m Model, v string) (Model, tea.Cmd) {
		if strings.TrimSpace(v) == "" {
			return m, nil
		}
		path := expandPath(v)
		if _, err := transfer.FormatOf(path); err != nil {
			m.note, m.noteErr = err.Error(), true
			return m, nil
		}
		if _, err := os.Stat(path); err == nil {
			m.question = &question{msg: fmt.Sprintf("%s exists. Replace it?", tildePath(path)), yes: func(m Model) (Model, tea.Cmd) {
				return m.export(stmt, table, path)
			}}
			return m, nil
		}
		return m.export(stmt, table, path)
	}}
	return m, nil
}

// export runs stmt again on a connection of its own and streams its rows
// to path: the grid holds display text, cut and cleaned, and a file
// needs the values themselves. It writes a temporary file and renames it
// at the end, so a stopped or failed export leaves nothing behind.
func (m Model) export(stmt, table, path string) (Model, tea.Cmd) {
	f, _ := transfer.FormatOf(path)
	pool, dialect := m.db.Pool(), dialectName(m.db.Dialect)
	if table == "" {
		table = "result"
	}
	return m.startJob("exporting", "to "+filepath.Base(path), func(ctx context.Context, rows *atomic.Int64) jobDoneMsg {
		tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
		if err != nil {
			return jobDoneMsg{err: err}
		}
		defer os.Remove(tmp.Name())
		w, err := transfer.New(f, tmp, transfer.Options{Table: table, Dialect: dialect})
		if err != nil {
			tmp.Close()
			return jobDoneMsg{err: err}
		}
		n, err := transfer.Export(ctx, pool, stmt, w, func(n int64) { rows.Store(n) })
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return jobDoneMsg{err: err}
		}
		if err := os.Chmod(tmp.Name(), 0o644); err != nil {
			return jobDoneMsg{err: err}
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			return jobDoneMsg{err: err}
		}
		size := ""
		if fi, err := os.Stat(path); err == nil {
			size = ", " + format.Bytes(uint64(fi.Size()))
		}
		return jobDoneMsg{rows: n, note: fmt.Sprintf("exported %s to %s%s", plural64(n, "row"), tildePath(path), size)}
	})
}

// exportGrid exports the rows of the tab's statement, sorted and
// filtered as shown.
func (m Model) exportGrid() (Model, tea.Cmd) {
	q := m.q()
	if !wrappable(q.res) {
		m.note, m.noteErr = "only the rows of a SELECT can be exported: it runs again to fetch every value whole", true
		return m, nil
	}
	return m.askExport(q.query(), fromTable(q.base, m.db.Dialect))
}

// sqlName is how a statement names a catalog table.
func (m Model) sqlName(t *db.Table) string {
	name := db.QuoteIfNeeded(m.db.Dialect, t.Name)
	if t.Schema != "" && m.cat != nil && t.Schema != m.cat.Current {
		name = db.QuoteIfNeeded(m.db.Dialect, t.Schema) + "." + name
	}
	return name
}

// askImport asks for a file to read into t.
func (m Model) askImport(t *db.Table) (Model, tea.Cmd) {
	if t == nil {
		return m, nil
	}
	if t.IsView() || t.Kind == "materialized view" {
		m.note, m.noteErr = "rows are imported into a table, not a view", true
		return m, nil
	}
	if m.db.ReadOnly {
		m.note, m.noteErr = "read-only connection: an import writes", true
		return m, nil
	}
	in := newInput()
	in.Prompt = ""
	in.Placeholder = fileStem(t.Name) + ".csv"
	in.Focus()
	m.prompt = &prompt{label: "import into " + safe.Line(t.Name) + " from", in: in, done: func(m Model, v string) (Model, tea.Cmd) {
		if strings.TrimSpace(v) == "" {
			return m, nil
		}
		return m.prepareImport(t, expandPath(v))
	}}
	return m, nil
}

// prepareImport opens the file, pairs its columns with the table's and
// asks before writing.
func (m Model) prepareImport(t *db.Table, path string) (Model, tea.Cmd) {
	r, err := transfer.Open(path)
	if err != nil {
		m.note, m.noteErr = safe.Line(err.Error()), true
		return m, nil
	}
	var names []string
	for _, c := range t.Columns {
		names = append(names, c.Name)
	}
	cols, unmatched := transfer.Match(r.Columns(), names)
	var used []string
	types := make([]string, len(cols))
	for i, c := range cols {
		if c != "" {
			used = append(used, c)
			if col := t.Column(c); col != nil {
				types[i] = col.Type
			}
		}
	}
	if len(used) == 0 {
		r.Close()
		m.note, m.noteErr = fmt.Sprintf("no column of %s is in %s: the header must name the table's columns", filepath.Base(path), t.Name), true
		return m, nil
	}
	ask := fmt.Sprintf("Import %s into %s: %s", filepath.Base(path), t.Name, listShort(used, 4))
	if len(unmatched) > 0 {
		ask += "; skipping " + listShort(unmatched, 3) + ", not in the table"
	}
	ask = safe.Line(ask) + ". One transaction: all rows or none."
	if m.prof.Env == profile.Production {
		ask = fmt.Sprintf("PRODUCTION (%s): %s", safe.Line(m.prof.Label()), ask)
	}
	target := transfer.Target{Table: m.sqlName(t), Columns: cols, Types: types, Dialect: dialectName(m.db.Dialect)}
	pool := m.db.Pool()
	m.question = &question{msg: ask + " Go?", yes: func(m Model) (Model, tea.Cmd) {
		return m.startJob("importing", "into "+t.Name, func(ctx context.Context, rows *atomic.Int64) jobDoneMsg {
			defer r.Close()
			n, err := transfer.Import(ctx, pool, target, r, func(n int64) { rows.Store(n) })
			if err != nil {
				return jobDoneMsg{err: fmt.Errorf("nothing imported: %w", err)}
			}
			return jobDoneMsg{rows: n, reload: true, note: fmt.Sprintf("imported %s into %s", plural64(n, "row"), t.Name)}
		})
	}, no: func(m Model) (Model, tea.Cmd) {
		r.Close()
		return m, nil
	}}
	return m, nil
}

// listShort lists names, the first n and how many more.
func listShort(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
}
