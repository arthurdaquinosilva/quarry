// Package schemadiff compares two schemas of the same kind of database
// and writes the migration that makes one like the other.
//
// It compares tables, their columns, keys, unique and check constraints,
// foreign keys and indexes, and views (and SQLite's triggers). It does
// not compare types, functions, sequences, triggers outside SQLite, or
// grants, and it cannot see a rename: a renamed column is a column
// dropped and one added, which loses its data. The migration says so
// where it matters, so it is read before it is run.
package schemadiff

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Snapshot is what a schema holds, as a database describes it.
type Snapshot struct {
	Dialect string // postgres, mysql or sqlite
	Label   string // where it came from, for the migration's header
	Schema  string // PostgreSQL's schema, MySQL's database, SQLite's main
	Tables  []*Table
	Views   []*View
}

// Table is a table and what belongs to it.
type Table struct {
	Name    string
	Comment string
	// Create is the statement that creates it, in the snapshot's schema;
	// for SQLite, the table's own SQL.
	Create      string
	Options     string // MySQL's table options: ENGINE=…, CHARSET=…
	Columns     []Column
	Constraints []Part // kind p (primary key), u (unique), c (check), f (foreign key)
	Indexes     []Part // indexes that do not back a constraint
	Triggers    []Part // SQLite's
}

// Column is a column. Def, when set, is its whole definition as the
// database writes it, and is what is compared (MySQL, SQLite).
type Column struct {
	Name     string
	Type     string
	Nullable bool
	Default  string
	Comment  string
	Def      string
}

// Part is a constraint, index or trigger: its name and its definition.
type Part struct {
	Name string
	Kind string // p, u, c, f for constraints; i for indexes; t for triggers
	Def  string
}

// View is a view or materialized view.
type View struct {
	Name         string
	Materialized bool
	Def          string // its query, normalized for comparing
	Create       string // the statement that creates it
}

// Change is one difference, and the statements that remove it.
type Change struct {
	Object   string // the table or view it is in
	Text     string // what differs, for people: "column email added"
	Destroys bool   // running it loses data
	Note     string // what to know before running it
	SQL      []string
	phase    int
}

// Phases order a migration: what depends on something is dropped before
// it changes and created after.
const (
	phaseDropViews = iota
	phaseDropFKs
	phaseDropKeys
	phaseCreateTables
	phaseColumns
	phaseRebuild
	phaseAddKeys
	phaseAddFKs
	phaseDropTables
	phaseCreateViews
	phaseComments
)

func (t *Table) column(name string) *Column {
	for i := range t.Columns {
		if t.Columns[i].Name == name {
			return &t.Columns[i]
		}
	}
	return nil
}

func parts(ps []Part) map[string]Part {
	m := map[string]Part{}
	for _, p := range ps {
		m[p.Name] = p
	}
	return m
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// space collapses runs of white space, so formatting is not a difference.
func space(s string) string { return strings.Join(strings.Fields(s), " ") }

// Diff lists what must change in have to make it like want. Both must be
// the same kind of database.
func Diff(want, have *Snapshot) ([]Change, error) {
	if want.Dialect != have.Dialect {
		return nil, fmt.Errorf("a %s schema cannot be compared with a %s one: a migration is written for one kind of database", want.Dialect, have.Dialect)
	}
	g := gen{want: want, have: have}
	switch want.Dialect {
	case "sqlite":
		g.sqlite()
	default:
		g.tables()
	}
	g.views()
	sort.SliceStable(g.out, func(i, j int) bool { return g.out[i].phase < g.out[j].phase })
	return g.out, nil
}

type gen struct {
	want, have *Snapshot
	out        []Change
}

func (g *gen) add(c Change) { g.out = append(g.out, c) }

func (g *gen) pg() bool { return g.want.Dialect == "postgres" }

// ident quotes a name when it must be.
func (g *gen) ident(name string) string { return Ident(name, g.want.Dialect) }

var plain = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// Ident quotes a name for a dialect when it is not a plain lower-case
// word or is a keyword.
func Ident(name, dialect string) string {
	if plain.MatchString(name) && !sqltext.Keywords[strings.ToUpper(name)] {
		return name
	}
	if dialect == "mysql" {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// table is a table's name in have's schema.
func (g *gen) table(name string) string {
	if g.pg() {
		return g.ident(g.have.Schema) + "." + g.ident(name)
	}
	return g.ident(name)
}

// moved rewrites a definition from want's schema to have's.
func (g *gen) moved(sql string) string {
	return Reschema(sql, g.want.Schema, g.have.Schema, g.want.Dialect)
}

// same compares definitions from either side, schema names aside.
func (g *gen) same(a, b string) bool {
	d := g.want.Dialect
	return space(Reschema(a, g.want.Schema, "\x00", d)) == space(Reschema(b, g.have.Schema, "\x00", d))
}

func quoteText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func tablesByName(ts []*Table) map[string]*Table {
	m := map[string]*Table{}
	for _, t := range ts {
		m[t.Name] = t
	}
	return m
}

// tables compares the tables of PostgreSQL and MySQL schemas.
func (g *gen) tables() {
	want, have := tablesByName(g.want.Tables), tablesByName(g.have.Tables)
	var created []*Table
	for _, n := range sortedKeys(want) {
		if have[n] == nil {
			created = append(created, want[n])
		}
	}
	for _, t := range orderByRefs(created) {
		create := g.moved(t.Create)
		if !g.pg() {
			create = noAutoIncrement.ReplaceAllString(create, "")
		}
		g.add(Change{Object: t.Name, Text: "table added", SQL: []string{strings.TrimRight(create, "; \n")}, phase: phaseCreateTables})
		if !g.pg() {
			continue // MySQL's CREATE TABLE holds its keys and indexes
		}
		// PostgreSQL's holds its columns and keys; its indexes and foreign
		// keys follow, the keys once every table exists.
		alter := "ALTER TABLE " + g.table(t.Name) + " "
		for _, ix := range t.Indexes {
			g.add(Change{Object: t.Name, Text: "index " + ix.Name + " added", SQL: []string{g.moved(ix.Def)}, phase: phaseAddKeys})
		}
		for _, c := range t.Constraints {
			if c.Kind == "f" {
				g.add(Change{Object: t.Name, Text: "foreign key " + c.Name + " added", SQL: []string{g.addPart(alter, c, true)}, phase: phaseAddFKs})
			}
		}
		var comments []string
		if t.Comment != "" {
			comments = append(comments, "COMMENT ON TABLE "+g.table(t.Name)+" IS "+quoteText(t.Comment))
		}
		for _, c := range t.Columns {
			if c.Comment != "" {
				comments = append(comments, "COMMENT ON COLUMN "+g.table(t.Name)+"."+g.ident(c.Name)+" IS "+quoteText(c.Comment))
			}
		}
		if len(comments) > 0 {
			g.add(Change{Object: t.Name, Text: "comments", SQL: comments, phase: phaseComments})
		}
	}
	for _, n := range sortedKeys(have) {
		if want[n] == nil {
			g.add(Change{Object: n, Text: "table dropped", Destroys: true, Note: "its rows go with it",
				SQL: []string{"DROP TABLE " + g.table(n)}, phase: phaseDropTables})
			// Its foreign keys go with it; drop those of other tables
			// that point at it first, which the loop below does when
			// want lacks them.
		}
	}
	for _, n := range sortedKeys(want) {
		if have[n] != nil {
			g.table2(want[n], have[n])
		}
	}
}

var noAutoIncrement = regexp.MustCompile(` AUTO_INCREMENT=\d+`)

// orderByRefs puts tables after the tables they reference.
func orderByRefs(ts []*Table) []*Table {
	byName := tablesByName(ts)
	var out []*Table
	state := map[string]int{}
	var visit func(t *Table)
	visit = func(t *Table) {
		if state[t.Name] != 0 {
			return // done, or a cycle: its foreign key is added by name below
		}
		state[t.Name] = 1
		for _, c := range t.Constraints {
			if c.Kind != "f" {
				continue
			}
			if ref := byName[refTable(c.Def)]; ref != nil && ref != t {
				visit(ref)
			}
		}
		state[t.Name] = 2
		out = append(out, t)
	}
	for _, t := range ts {
		visit(t)
	}
	return out
}

var references = regexp.MustCompile("(?i)REFERENCES\\s+(?:[`\"]?[^`\".\\s(]+[`\"]?\\.)?[`\"]?([^`\"\\s(]+)[`\"]?")

// refTable is the table a foreign key's definition references.
func refTable(def string) string {
	if m := references.FindStringSubmatch(def); m != nil {
		return m[1]
	}
	return ""
}

// table2 compares a table both schemas have.
func (g *gen) table2(want, have *Table) {
	name, t := want.Name, g.table(want.Name)
	alter := "ALTER TABLE " + t + " "
	// Columns.
	for _, c := range want.Columns {
		h := have.column(c.Name)
		if h == nil {
			g.addColumn(name, alter, c)
			continue
		}
		g.changeColumn(name, alter, c, *h)
	}
	for _, h := range have.Columns {
		if want.column(h.Name) == nil {
			g.add(Change{Object: name, Text: "column " + h.Name + " dropped", Destroys: true,
				Note: "its values are lost; if it was renamed, write ALTER TABLE … RENAME COLUMN instead",
				SQL:  []string{alter + "DROP COLUMN " + g.ident(h.Name)}, phase: phaseColumns})
		}
	}
	// Constraints and indexes: dropped and added again when they differ.
	g.partsDiff(name, alter, want.Constraints, have.Constraints, true)
	g.partsDiff(name, alter, want.Indexes, have.Indexes, false)
	if g.pg() && want.Comment != have.Comment {
		val := "NULL"
		if want.Comment != "" {
			val = quoteText(want.Comment)
		}
		g.add(Change{Object: name, Text: "comment changed", SQL: []string{"COMMENT ON TABLE " + t + " IS " + val}, phase: phaseComments})
	}
	if !g.pg() && want.Options != "" && space(want.Options) != space(have.Options) {
		g.add(Change{Object: name, Text: "table options changed: " + space(want.Options),
			Note: "a new default character set applies to new columns; existing ones keep theirs",
			SQL:  []string{alter + space(want.Options)}, phase: phaseColumns})
	}
}

func (g *gen) addColumn(table, alter string, c Column) {
	ch := Change{Object: table, Text: "column " + c.Name + " added", phase: phaseColumns}
	if g.pg() {
		def := g.ident(c.Name) + " " + c.Type
		if c.Default != "" {
			def += " DEFAULT " + c.Default
		}
		if !c.Nullable {
			def += " NOT NULL"
			if c.Default == "" {
				ch.Note = "NOT NULL with no default fails when the table has rows: fill it in steps, or give it a default"
			}
		}
		ch.SQL = []string{alter + "ADD COLUMN " + def}
		if c.Comment != "" {
			ch.SQL = append(ch.SQL, "COMMENT ON COLUMN "+g.table(table)+"."+g.ident(c.Name)+" IS "+quoteText(c.Comment))
		}
	} else {
		ch.SQL = []string{alter + "ADD COLUMN " + c.Def}
	}
	g.add(ch)
}

func (g *gen) changeColumn(table, alter string, want, have Column) {
	text := "column " + want.Name + " changed"
	if !g.pg() {
		if space(want.Def) != space(have.Def) {
			g.add(Change{Object: table, Text: text + ": " + space(want.Def), Note: "MySQL rewrites the table for most changes, locking it meanwhile",
				SQL: []string{alter + "MODIFY COLUMN " + want.Def}, phase: phaseColumns})
		}
		return
	}
	col := "ALTER COLUMN " + g.ident(want.Name) + " "
	var stmts, what []string
	note := ""
	if want.Type != have.Type {
		stmts = append(stmts, alter+col+"TYPE "+want.Type+" USING "+g.ident(want.Name)+"::"+want.Type)
		what = append(what, "type "+have.Type+" → "+want.Type)
		note = "a new type rewrites the table under an exclusive lock, and fails if a value does not convert"
	}
	if want.Default != have.Default {
		if want.Default == "" {
			stmts = append(stmts, alter+col+"DROP DEFAULT")
		} else {
			stmts = append(stmts, alter+col+"SET DEFAULT "+want.Default)
		}
		what = append(what, "default")
	}
	if want.Nullable != have.Nullable {
		if want.Nullable {
			stmts = append(stmts, alter+col+"DROP NOT NULL")
			what = append(what, "now nullable")
		} else {
			stmts = append(stmts, alter+col+"SET NOT NULL")
			what = append(what, "now NOT NULL")
			if note == "" {
				note = "SET NOT NULL fails while a row holds NULL there, and reads the whole table to check"
			}
		}
	}
	if want.Comment != have.Comment {
		val := "NULL"
		if want.Comment != "" {
			val = quoteText(want.Comment)
		}
		stmts = append(stmts, "COMMENT ON COLUMN "+g.table(table)+"."+g.ident(want.Name)+" IS "+val)
		what = append(what, "comment")
	}
	if len(stmts) > 0 {
		g.add(Change{Object: table, Text: text + ": " + strings.Join(what, ", "), Note: note, SQL: stmts, phase: phaseColumns})
	}
}

// partsDiff compares constraints (cons) or indexes.
func (g *gen) partsDiff(table, alter string, want, have []Part, cons bool) {
	w, h := parts(want), parts(have)
	for _, n := range sortedKeys(h) {
		hp := h[n]
		wp, ok := w[n]
		if ok && wp.Kind == hp.Kind && g.same(wp.Def, hp.Def) {
			continue
		}
		g.add(Change{Object: table, Text: g.partName(hp) + " dropped", SQL: []string{g.dropPart(table, alter, hp, cons)}, phase: g.dropPhase(hp)})
	}
	for _, n := range sortedKeys(w) {
		wp := w[n]
		hp, ok := h[n]
		if ok && wp.Kind == hp.Kind && g.same(wp.Def, hp.Def) {
			continue
		}
		text := g.partName(wp) + " added"
		if ok {
			text = g.partName(wp) + " changed"
		}
		ch := Change{Object: table, Text: text, SQL: []string{g.addPart(alter, wp, cons)}, phase: g.addPhase(wp)}
		switch wp.Kind {
		case "f":
			ch.Note = "fails while a row points at nothing; checking reads both tables"
		case "u", "p":
			ch.Note = "fails while values repeat"
		case "c":
			ch.Note = "fails while a row breaks the check"
		case "i":
			if g.pg() {
				ch.Note = "blocks writes to the table while it builds: on a busy table, CREATE INDEX CONCURRENTLY outside a transaction"
			}
		}
		g.add(ch)
	}
}

func (g *gen) partName(p Part) string {
	switch p.Kind {
	case "p":
		return "primary key"
	case "u":
		return "unique constraint " + p.Name
	case "c":
		return "check " + p.Name
	case "f":
		return "foreign key " + p.Name
	}
	return "index " + p.Name
}

func (g *gen) dropPhase(p Part) int {
	if p.Kind == "f" {
		return phaseDropFKs
	}
	return phaseDropKeys
}

func (g *gen) addPhase(p Part) int {
	if p.Kind == "f" {
		return phaseAddFKs
	}
	return phaseAddKeys
}

func (g *gen) dropPart(table, alter string, p Part, cons bool) string {
	if g.pg() {
		if cons {
			return alter + "DROP CONSTRAINT " + g.ident(p.Name)
		}
		return "DROP INDEX " + g.ident(g.have.Schema) + "." + g.ident(p.Name)
	}
	switch p.Kind {
	case "p":
		return alter + "DROP PRIMARY KEY"
	case "f":
		return alter + "DROP FOREIGN KEY " + g.ident(p.Name)
	case "c":
		return alter + "DROP CHECK " + g.ident(p.Name)
	}
	return alter + "DROP INDEX " + g.ident(p.Name)
}

func (g *gen) addPart(alter string, p Part, cons bool) string {
	if g.pg() {
		if cons {
			return alter + "ADD CONSTRAINT " + g.ident(p.Name) + " " + g.moved(p.Def)
		}
		return g.moved(p.Def)
	}
	return alter + "ADD " + g.moved(p.Def)
}

// views compares views, dropping a changed one first and creating it
// last, as a view can stop a column it reads from changing.
func (g *gen) views() {
	want, have := map[string]*View{}, map[string]*View{}
	for _, v := range g.want.Views {
		want[v.Name] = v
	}
	for _, v := range g.have.Views {
		have[v.Name] = v
	}
	drop := func(v *View) string {
		kind := "VIEW "
		if v.Materialized {
			kind = "MATERIALIZED VIEW "
		}
		return "DROP " + kind + g.table(v.Name)
	}
	// SQLite cannot rename a rebuilt table into place while a view reads
	// it: when a table is rebuilt, every view is dropped and created again.
	rebuilt := false
	for _, c := range g.out {
		rebuilt = rebuilt || c.phase == phaseRebuild
	}
	again := func(n string) bool { return rebuilt && want[n] != nil && have[n] != nil }
	for _, n := range sortedKeys(have) {
		hv := have[n]
		wv, ok := want[n]
		switch {
		case ok && again(n) && g.same(wv.Def, hv.Def):
			g.add(Change{Object: n, Text: "view dropped while tables are rebuilt", SQL: []string{drop(hv)}, phase: phaseDropViews})
		case !ok:
			ch := Change{Object: n, Text: "view dropped", SQL: []string{drop(hv)}, phase: phaseDropViews}
			if hv.Materialized {
				ch.Destroys, ch.Note = true, "its stored rows go; they can be refreshed from its query"
			}
			g.add(ch)
		case !g.same(wv.Def, hv.Def) || wv.Materialized != hv.Materialized:
			g.add(Change{Object: n, Text: "view changed: dropped, then created again", SQL: []string{drop(hv)}, phase: phaseDropViews})
		}
	}
	for _, n := range sortedKeys(want) {
		wv := want[n]
		hv, ok := have[n]
		if ok && g.same(wv.Def, hv.Def) && wv.Materialized == hv.Materialized {
			if again(n) {
				g.add(Change{Object: n, Text: "view created again", SQL: []string{strings.TrimRight(wv.Create, "; \n")}, phase: phaseCreateViews})
			}
			continue
		}
		text := "view added"
		if ok {
			text = "view changed"
		}
		g.add(Change{Object: n, Text: text, SQL: []string{strings.TrimRight(g.moved(wv.Create), "; \n")}, phase: phaseCreateViews})
	}
}

// sqlite compares SQLite schemas. SQLite alters little in place: a table
// whose columns or constraints changed is built again, as its manual
// describes (create the new table, copy the rows, drop the old one,
// rename the new one, create its indexes and triggers again).
func (g *gen) sqlite() {
	want, have := tablesByName(g.want.Tables), tablesByName(g.have.Tables)
	for _, n := range sortedKeys(want) {
		w := want[n]
		h := have[n]
		if h == nil {
			sql := []string{strings.TrimRight(w.Create, "; \n")}
			for _, p := range append(append([]Part{}, w.Indexes...), w.Triggers...) {
				sql = append(sql, strings.TrimRight(p.Def, "; \n"))
			}
			g.add(Change{Object: n, Text: "table added", SQL: sql, phase: phaseCreateTables})
			continue
		}
		if createBody(w.Create) != createBody(h.Create) {
			g.rebuild(w, h)
			continue
		}
		g.sqliteParts(n, w.Indexes, h.Indexes, "index", "INDEX")
		g.sqliteParts(n, w.Triggers, h.Triggers, "trigger", "TRIGGER")
	}
	for _, n := range sortedKeys(have) {
		if want[n] == nil {
			g.add(Change{Object: n, Text: "table dropped", Destroys: true, Note: "its rows go with it",
				SQL: []string{"DROP TABLE " + g.ident(n)}, phase: phaseDropTables})
		}
	}
}

func (g *gen) sqliteParts(table string, want, have []Part, what, kw string) {
	w, h := parts(want), parts(have)
	for _, n := range sortedKeys(h) {
		if wp, ok := w[n]; !ok || space(wp.Def) != space(h[n].Def) {
			g.add(Change{Object: table, Text: what + " " + n + " dropped", SQL: []string{"DROP " + kw + " " + g.ident(n)}, phase: phaseDropKeys})
		}
	}
	for _, n := range sortedKeys(w) {
		if hp, ok := h[n]; !ok || space(w[n].Def) != space(hp.Def) {
			text := what + " " + n + " added"
			if ok {
				text = what + " " + n + " changed"
			}
			g.add(Change{Object: table, Text: text, SQL: []string{strings.TrimRight(w[n].Def, "; \n")}, phase: phaseAddKeys})
		}
	}
}

func (g *gen) rebuild(w, h *Table) {
	var what []string
	var common []string
	destroys := false
	for _, c := range w.Columns {
		hc := h.column(c.Name)
		switch {
		case hc == nil:
			what = append(what, c.Name+" added")
		case space(hc.Def) != space(c.Def):
			what = append(what, c.Name+" changed")
			common = append(common, g.ident(c.Name))
		default:
			common = append(common, g.ident(c.Name))
		}
	}
	for _, c := range h.Columns {
		if w.column(c.Name) == nil {
			what = append(what, c.Name+" dropped")
			destroys = true
		}
	}
	if len(what) == 0 {
		what = append(what, "constraints changed")
	}
	tmp := "_quarry_new_" + w.Name
	create, ok := renameCreate(w.Create, tmp)
	if !ok {
		g.add(Change{Object: w.Name, Text: "table changed (" + strings.Join(what, ", ") + ")",
			Note: "its CREATE TABLE could not be read to rebuild it: write the rebuild by hand", phase: phaseRebuild})
		return
	}
	cols := strings.Join(common, ", ")
	sql := []string{
		create,
		"INSERT INTO " + g.ident(tmp) + " (" + cols + ") SELECT " + cols + " FROM " + g.ident(w.Name),
		"DROP TABLE " + g.ident(w.Name),
		"ALTER TABLE " + g.ident(tmp) + " RENAME TO " + g.ident(w.Name),
	}
	for _, p := range append(append([]Part{}, w.Indexes...), w.Triggers...) {
		sql = append(sql, strings.TrimRight(p.Def, "; \n"))
	}
	note := "rebuilt: a new table, the rows copied, the old one dropped and the new one renamed"
	if destroys {
		note += "; the values of dropped columns are lost"
	}
	g.add(Change{Object: w.Name, Text: "table changed (" + strings.Join(what, ", ") + ")", Destroys: destroys, Note: note, SQL: sql, phase: phaseRebuild})
}

// splitCreate splits CREATE [TEMP] TABLE [IF NOT EXISTS] [schema.]name
// rest into the name's position and what follows it.
func splitCreate(create string) (at, end int, ok bool) {
	var toks []sqltext.Token
	for _, t := range sqltext.Lex(create, sqltext.SQLite) {
		if t.Kind != sqltext.Space && t.Kind != sqltext.Comment {
			toks = append(toks, t)
		}
	}
	i := 0
	next := func(kw ...string) bool {
		for _, k := range kw {
			if i < len(toks) && toks[i].Is(k) {
				i++
				return true
			}
		}
		return false
	}
	if !next("CREATE") {
		return 0, 0, false
	}
	next("TEMP", "TEMPORARY")
	if !next("TABLE") {
		return 0, 0, false
	}
	if next("IF") {
		if !next("NOT") || !next("EXISTS") {
			return 0, 0, false
		}
	}
	if i+2 < len(toks) && toks[i+1].Text == "." {
		i += 2
	}
	if i >= len(toks) || (toks[i].Kind != sqltext.Word && toks[i].Kind != sqltext.Quoted && toks[i].Kind != sqltext.String) {
		return 0, 0, false
	}
	return toks[i].Pos, toks[i].Pos + len(toks[i].Text), true
}

// renameCreate rewrites CREATE TABLE name … to create the table as name.
func renameCreate(create, name string) (string, bool) {
	at, end, ok := splitCreate(create)
	if !ok {
		return "", false
	}
	return strings.TrimRight(create[:at]+Ident(name, "sqlite")+create[end:], "; \n"), true
}

// createBody is a CREATE TABLE's definition without its name, whose
// quoting SQLite changes when it renames a table.
func createBody(create string) string {
	if _, end, ok := splitCreate(create); ok {
		return space(create[end:])
	}
	return space(create)
}

// Reschema rewrites the schema qualifier from as to in sql: "from".t and
// from.t become to.t. Text in strings and comments is left alone.
func Reschema(sql, from, to, dialect string) string {
	if from == to || from == "" {
		return sql
	}
	d := sqltext.Postgres
	if dialect == "mysql" {
		d = sqltext.MySQL
	}
	toks := sqltext.Lex(sql, d)
	var b strings.Builder
	for i, t := range toks {
		if (t.Kind == sqltext.Word || t.Kind == sqltext.Quoted) && i+1 < len(toks) && toks[i+1].Text == "." {
			name := sqltext.Ident(t)
			match := name == from
			if t.Kind == sqltext.Word {
				// PostgreSQL folds an unquoted name to lower case; MySQL's
				// database names follow the file system, so either case.
				if dialect == "mysql" {
					match = strings.EqualFold(name, from)
				} else {
					match = strings.ToLower(name) == from
				}
			}
			if match {
				if to == "\x00" {
					b.WriteString("\x00")
				} else {
					b.WriteString(Ident(to, dialect))
				}
				continue
			}
		}
		b.WriteString(t.Text)
	}
	return b.String()
}

// Migration writes changes as a script to run against have. PostgreSQL
// and SQLite run it in one transaction; MySQL commits each DDL statement
// as it runs, which the header says.
func Migration(want, have *Snapshot, changes []Change, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "-- Migration: make %s like %s\n", oneLine(have.Label), oneLine(want.Label))
	fmt.Fprintf(&b, "-- Written by quarry on %s. Read it before running it.\n", now.Format("2006-01-02 15:04"))
	destroys := 0
	for _, c := range changes {
		if c.Destroys {
			destroys++
		}
	}
	if destroys > 0 {
		fmt.Fprintf(&b, "-- %d change(s) below destroy data: marked DESTROYS DATA.\n", destroys)
	}
	b.WriteString("-- A rename shows as a drop and an add: rewrite those as RENAME to keep the data.\n")
	if len(changes) == 0 {
		b.WriteString("\n-- The schemas match: nothing to do.\n")
		return b.String()
	}
	switch want.Dialect {
	case "postgres":
		b.WriteString("\nBEGIN;\n")
	case "mysql":
		b.WriteString("-- MySQL commits each statement that changes a table as it runs: a failure part-way leaves the\n-- statements before it applied.\n")
	case "sqlite":
		b.WriteString("\nPRAGMA foreign_keys = OFF;\nBEGIN;\n")
	}
	for _, c := range changes {
		b.WriteString("\n-- " + oneLine(c.Object) + ": " + oneLine(c.Text))
		if c.Destroys {
			b.WriteString(" -- DESTROYS DATA")
		}
		b.WriteString("\n")
		if c.Note != "" {
			b.WriteString("-- " + oneLine(c.Note) + "\n")
		}
		if len(c.SQL) == 0 {
			b.WriteString("-- (nothing written: see above)\n")
		}
		for _, s := range c.SQL {
			b.WriteString(s + ";\n")
		}
	}
	switch want.Dialect {
	case "postgres":
		b.WriteString("\nCOMMIT;\n")
	case "sqlite":
		b.WriteString("\nPRAGMA foreign_key_check;\nCOMMIT;\nPRAGMA foreign_keys = ON;\n")
	}
	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
