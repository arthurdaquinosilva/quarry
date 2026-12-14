// Package schemadiff compares two schemas of the same kind of database
// and writes the migration that makes one like the other.
//
// It compares tables, their columns (identity and generated ones too),
// keys, unique and check constraints, foreign keys and indexes, views,
// PostgreSQL's enum types and SQLite's triggers. It does not compare
// other types, functions, sequences, triggers outside SQLite, or grants.
//
// A schema does not record renames: a renamed column looks like one
// dropped and another added, which loses its data. Where a dropped column
// (or table) and an added one look alike, the changes say so, and
// Options.Renames turns the pair into a rename. The migration notes what
// to know before running it, so it is read before it is run.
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
	Types   []*Type // PostgreSQL's enum types
	// Sequences are PostgreSQL's, but for those behind identity columns.
	Sequences []*Sequence
	// Routines are functions and procedures, but for an extension's.
	Routines []*Routine
}

// Sequence is a sequence's settings; where it has got to is data, and
// is not compared.
type Sequence struct {
	Name    string
	Def     string // AS bigint INCREMENT BY 1 MINVALUE 1 …
	OwnedBy string // table.column, for a serial column's
}

// Routine is a function or procedure.
type Routine struct {
	Key  string // its name and argument types: a function may be overloaded
	Kind string // FUNCTION or PROCEDURE
	Drop string // what DROP FUNCTION or PROCEDURE takes: name(argument types), in want's schema
	Def  string // the statement that creates it, CREATE OR REPLACE on PostgreSQL
}

// Type is an enum type and its values, in order.
type Type struct {
	Name   string
	Labels []string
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
	Triggers    []Part // kind t: each its whole CREATE TRIGGER
}

// Column is a column. Def, when set, is its whole definition as the
// database writes it, and is what is compared (MySQL, SQLite).
type Column struct {
	Name     string
	Type     string
	Nullable bool
	Default  string // for a generated column, its expression
	Comment  string
	Def      string
	// PostgreSQL's: a for GENERATED ALWAYS AS IDENTITY, d for BY DEFAULT.
	Identity string
	// PostgreSQL's GENERATED ALWAYS AS (Default) STORED.
	Generated bool
}

// PGColumn writes a PostgreSQL column's definition, as CREATE TABLE and
// ADD COLUMN take it.
func PGColumn(c Column) string {
	l := Ident(c.Name, "postgres") + " " + c.Type
	switch {
	case c.Generated:
		l += " GENERATED ALWAYS AS (" + c.Default + ") STORED"
	case c.Identity != "":
		l += " GENERATED " + identity(c.Identity) + " AS IDENTITY"
	case c.Default != "":
		l += " DEFAULT " + c.Default
	}
	if !c.Nullable {
		l += " NOT NULL"
	}
	return l
}

func identity(kind string) string {
	if kind == "d" {
		return "BY DEFAULT"
	}
	return "ALWAYS"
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
	// Renames are the keys of the renames this change is, or may be: give
	// them to Options.Renames to rename, take them out to drop and add.
	Renames []string
	phase   int
}

// Options steers Diff.
type Options struct {
	// Renames holds the keys of suggested renames to make: a pair of a
	// dropped and an added column, or table, is renamed instead.
	Renames map[string]bool
}

// Phases order a migration: what depends on something is dropped before
// it changes and created after.
const (
	phaseDropViews = iota
	// An enum made again converts columns by have's names: before renames.
	phaseCreateTypes
	// Sequences and functions come before the tables whose defaults use
	// them.
	phaseCreateSequences
	phaseRoutines
	// Renames come early: what follows names tables and columns as want does.
	phaseRenames
	phaseDropFKs
	phaseDropKeys
	phaseCreateTables
	phaseColumns
	phaseRebuild
	phaseAddKeys
	phaseAddFKs
	phaseTriggers
	phaseDropTables
	phaseDropRoutines
	phaseDropSequences
	phaseDropTypes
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
func Diff(want, have *Snapshot) ([]Change, error) { return DiffWith(want, have, Options{}) }

// DiffWith is Diff, steered by o.
func DiffWith(want, have *Snapshot, o Options) ([]Change, error) {
	if want.Dialect != have.Dialect {
		return nil, fmt.Errorf("a %s schema cannot be compared with a %s one: a migration is written for one kind of database", want.Dialect, have.Dialect)
	}
	g := gen{want: want, have: have, opts: o}
	switch want.Dialect {
	case "sqlite":
		g.sqlite()
	default:
		g.types()
		g.sequences()
		g.routines()
		g.tables()
		g.triggers()
	}
	g.views()
	sort.SliceStable(g.out, func(i, j int) bool { return g.out[i].phase < g.out[j].phase })
	return g.out, nil
}

type gen struct {
	want, have *Snapshot
	opts       Options
	out        []Change
	renamed    map[string]*Table // want's name to have's table, for tables renamed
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
	renamed, maybe := g.tableRenames(want, have)
	g.renamed = renamed
	var created []*Table
	for _, n := range sortedKeys(want) {
		if have[n] == nil && renamed[n] == nil {
			created = append(created, want[n])
		}
	}
	for _, t := range orderByRefs(created) {
		create := g.moved(t.Create)
		if !g.pg() {
			create = noAutoIncrement.ReplaceAllString(create, "")
		}
		g.add(maybe.mark(Change{Object: t.Name, Text: "table added", SQL: []string{strings.TrimRight(create, "; \n")}, phase: phaseCreateTables}, t.Name, false))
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
		if want[n] == nil && !renamedFrom(renamed, n) {
			g.add(maybe.mark(Change{Object: n, Text: "table dropped", Destroys: true, Note: "its rows go with it",
				SQL: []string{"DROP TABLE " + g.table(n)}, phase: phaseDropTables}, n, true))
			// Its foreign keys go with it; drop those of other tables
			// that point at it first, which the loop below does when
			// want lacks them.
		}
	}
	for _, n := range sortedKeys(want) {
		switch {
		case have[n] != nil:
			g.table2(want[n], have[n])
		case renamed[n] != nil:
			h := *renamed[n]
			h.Name = n
			g.table2(want[n], &h)
		}
	}
}

func renamedFrom(renamed map[string]*Table, n string) bool {
	for _, t := range renamed {
		if t.Name == n {
			return true
		}
	}
	return false
}

// tableRenames pairs tables dropped and added that look alike. The pairs
// Options.Renames holds are renamed: the result maps their new names to
// have's tables. The others are suggested.
func (g *gen) tableRenames(want, have map[string]*Table) (map[string]*Table, suggestions) {
	var dropped, added []cand
	for _, n := range sortedKeys(have) {
		if want[n] == nil && len(have[n].Columns) > 0 {
			dropped = append(dropped, cand{name: n, shape: g.tableShape(have[n], g.have)})
		}
	}
	for _, n := range sortedKeys(want) {
		if have[n] == nil && len(want[n].Columns) > 0 {
			added = append(added, cand{name: n, shape: g.tableShape(want[n], g.want)})
		}
	}
	renamed := map[string]*Table{}
	maybe := suggestions{}
	for _, p := range pairUp(dropped, added) {
		key := renameKey("", p.from, p.to)
		if !g.opts.Renames[key] {
			maybe.add(key, p, "table")
			continue
		}
		renamed[p.to] = have[p.from]
		sql := "ALTER TABLE " + g.table(p.from) + " RENAME TO " + g.ident(p.to)
		switch g.want.Dialect {
		case "mysql":
			sql = "RENAME TABLE " + g.ident(p.from) + " TO " + g.ident(p.to)
		case "sqlite":
			sql = "ALTER TABLE " + g.ident(p.from) + " RENAME TO " + g.ident(p.to)
		}
		g.add(Change{Object: p.to, Text: "table " + p.from + " renamed to " + p.to, SQL: []string{sql}, Renames: []string{key},
			Note: "its rows stay; r drops it and adds " + p.to + " instead", phase: phaseRenames})
	}
	return renamed, maybe
}

// tableShape is a table's columns, for spotting a renamed table.
func (g *gen) tableShape(t *Table, s *Snapshot) string {
	var b strings.Builder
	for _, c := range t.Columns {
		b.WriteString(c.Name + "\x00" + g.colShape(c, s) + "\x00")
	}
	return b.String()
}

// colShape is a column's type, for spotting a renamed column.
func (g *gen) colShape(c Column, s *Snapshot) string {
	switch g.want.Dialect {
	case "mysql":
		return strings.ToLower(myType(c.Def))
	case "sqlite":
		typ, _, _ := strings.Cut(c.Def, "|")
		return strings.ToLower(typ)
	}
	return space(Reschema(c.Type, s.Schema, "\x00", "postgres"))
}

// myType is the type in a MySQL column's definition: what follows its
// name, up to the first space outside parentheses and quotes.
func myType(def string) string {
	_, rest, _ := strings.Cut(def, " ")
	if strings.HasPrefix(def, "`") {
		rest = def[backtickEnd(def):]
	}
	rest = strings.TrimSpace(rest)
	depth, quote := 0, byte(0)
	for i := 0; i < len(rest); i++ {
		switch ch := rest[i]; {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '(':
			depth++
		case ch == ')':
			depth--
		case ch == ' ' && depth == 0:
			return rest[:i]
		}
	}
	return rest
}

// backtickEnd is where the `name` def starts with ends.
func backtickEnd(def string) int {
	for i := 1; i < len(def); i++ {
		if def[i] == '`' {
			if i+1 < len(def) && def[i+1] == '`' {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(def)
}

// renameKey names a rename for Options.Renames; table is empty for a
// table's own.
func renameKey(table, from, to string) string { return table + "\x00" + from + "\x00" + to }

// cand is a dropped or added column or table, for pairing renames.
type cand struct{ name, shape, prev string }

type pair struct{ from, to string }

// pairUp pairs dropped with added: those of the same shape, and among
// several of one shape, the pair with the same column before them, or
// whose names hold one another. A pair is made only when each is the
// other's one best match.
func pairUp(dropped, added []cand) []pair {
	score := func(d, a cand) int {
		if d.shape != a.shape {
			return -1
		}
		s := 0
		if d.prev != "" && d.prev == a.prev {
			s += 2
		}
		dn, an := strings.ToLower(d.name), strings.ToLower(a.name)
		if len(dn) >= 3 && len(an) >= 3 && (strings.Contains(dn, an) || strings.Contains(an, dn)) {
			s++
		}
		return s
	}
	best := func(x cand, ys []cand, f func(x, y cand) int) int {
		at, top, ties := -1, -1, 0
		for i, y := range ys {
			switch s := f(x, y); {
			case s > top:
				at, top, ties = i, s, 1
			case s == top && s >= 0:
				ties++
			}
		}
		if top < 0 || ties > 1 {
			return -1
		}
		return at
	}
	var out []pair
	for _, d := range dropped {
		i := best(d, added, score)
		if i < 0 {
			continue
		}
		if j := best(added[i], dropped, func(a, d cand) int { return score(d, a) }); j >= 0 && dropped[j].name == d.name {
			out = append(out, pair{from: d.name, to: added[i].name})
		}
	}
	return out
}

// suggestions are renames that could be, by the names on either side.
type suggestions map[string]suggestion

type suggestion struct {
	key, other, what string
}

func (s suggestions) add(key string, p pair, what string) {
	s["-"+p.from] = suggestion{key: key, other: p.to, what: what}
	s["+"+p.to] = suggestion{key: key, other: p.from, what: what}
}

// mark notes on a drop or an add that it may be half a rename.
func (s suggestions) mark(c Change, name string, dropped bool) Change {
	sg, ok := s["+"+name]
	if dropped {
		sg, ok = s["-"+name]
	}
	if !ok {
		return c
	}
	c.Renames = []string{sg.key}
	why := "maybe renamed to " + sg.other + ": r renames it instead, which keeps its data"
	if !dropped {
		why = "maybe " + sg.other + " renamed: r renames that " + sg.what + " instead, which keeps its data"
	}
	if c.Note != "" {
		why = c.Note + "; " + why
	}
	c.Note = why
	return c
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
	// Columns, after the renames among them.
	var dropped, added []cand
	prev := ""
	for _, c := range want.Columns {
		if have.column(c.Name) == nil {
			added = append(added, cand{name: c.Name, shape: g.colShape(c, g.want), prev: prev})
		}
		prev = c.Name
	}
	prev = ""
	for _, c := range have.Columns {
		if want.column(c.Name) == nil {
			dropped = append(dropped, cand{name: c.Name, shape: g.colShape(c, g.have), prev: prev})
		}
		prev = c.Name
	}
	renamed := map[string]string{} // new name to old
	maybe := suggestions{}
	for _, p := range pairUp(dropped, added) {
		key := renameKey(name, p.from, p.to)
		if !g.opts.Renames[key] {
			maybe.add(key, p, "column")
			continue
		}
		renamed[p.to] = p.from
		g.add(Change{Object: name, Text: "column " + p.from + " renamed to " + p.to, Renames: []string{key},
			Note: "its values stay; r drops it and adds " + p.to + " instead",
			SQL:  []string{alter + "RENAME COLUMN " + g.ident(p.from) + " TO " + g.ident(p.to)}, phase: phaseRenames})
	}
	for _, c := range want.Columns {
		h := have.column(c.Name)
		if from, ok := renamed[c.Name]; ok {
			hc := *have.column(from)
			hc.Name = c.Name
			if hc.Def != "" && !g.pg() {
				hc.Def = Ident(c.Name, "mysql") + hc.Def[backtickEnd(hc.Def):]
			}
			h = &hc
		}
		if h == nil {
			g.add(maybe.mark(g.addColumn(name, alter, c), c.Name, false))
			continue
		}
		g.changeColumn(name, alter, c, *h)
	}
	gone := map[string]bool{}
	for _, from := range renamed {
		gone[from] = true
	}
	for _, h := range have.Columns {
		if want.column(h.Name) == nil && !gone[h.Name] {
			g.add(maybe.mark(Change{Object: name, Text: "column " + h.Name + " dropped", Destroys: true,
				Note: "its values are lost",
				SQL:  []string{alter + "DROP COLUMN " + g.ident(h.Name)}, phase: phaseColumns}, h.Name, true))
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

func (g *gen) addColumn(table, alter string, c Column) Change {
	ch := Change{Object: table, Text: "column " + c.Name + " added", phase: phaseColumns}
	if g.pg() {
		if !c.Nullable && c.Default == "" && c.Identity == "" {
			ch.Note = "NOT NULL with no default fails when the table has rows: fill it in steps, or give it a default"
		}
		ch.SQL = []string{alter + "ADD COLUMN " + g.moved(PGColumn(c))}
		if c.Comment != "" {
			ch.SQL = append(ch.SQL, "COMMENT ON COLUMN "+g.table(table)+"."+g.ident(c.Name)+" IS "+quoteText(c.Comment))
		}
	} else {
		ch.SQL = []string{alter + "ADD COLUMN " + c.Def}
	}
	return ch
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
	if want.Generated || have.Generated {
		if want.Generated != have.Generated || !g.same(want.Default, have.Default) || !g.same(want.Type, have.Type) {
			ch := Change{Object: table, Text: text + ": generated", phase: phaseColumns,
				Note: "a generated column cannot change in place: it is dropped and added again, its values computed anew",
				SQL:  []string{alter + "DROP COLUMN " + g.ident(want.Name), alter + "ADD COLUMN " + g.moved(PGColumn(want))}}
			if !have.Generated {
				ch.Destroys, ch.Note = true, "a column cannot become generated in place: it is dropped and added again, so its stored values are lost"
			}
			g.add(ch)
			return
		}
	}
	var stmts, what, notes []string
	typed := !g.same(want.Type, have.Type)
	defaulted := !want.Generated && !g.same(want.Default, have.Default)
	if typed {
		// A default of the old type may not convert to the new one: it
		// comes off first, and want's goes back on after.
		if have.Default != "" {
			stmts = append(stmts, alter+col+"DROP DEFAULT")
		}
		typ := g.moved(want.Type)
		stmts = append(stmts, alter+col+"TYPE "+typ+" USING "+g.ident(want.Name)+"::"+typ)
		what = append(what, "type "+g.shortType(have.Type, g.have)+" → "+g.shortType(want.Type, g.want))
		notes = append(notes, "a new type rewrites the table under an exclusive lock, and fails if a value does not convert")
	}
	if defaulted || (typed && have.Default != "" && !want.Generated) {
		switch {
		case want.Default != "":
			stmts = append(stmts, alter+col+"SET DEFAULT "+g.moved(want.Default))
		case !typed || have.Default == "":
			stmts = append(stmts, alter+col+"DROP DEFAULT")
		}
		if defaulted {
			what = append(what, "default")
		}
	}
	if want.Nullable != have.Nullable {
		if want.Nullable {
			stmts = append(stmts, alter+col+"DROP NOT NULL")
			what = append(what, "now nullable")
		} else {
			stmts = append(stmts, alter+col+"SET NOT NULL")
			what = append(what, "now NOT NULL")
			notes = append(notes, "SET NOT NULL fails while a row holds NULL there, and reads the whole table to check")
		}
	}
	if want.Identity != have.Identity {
		switch {
		case have.Identity == "":
			stmts = append(stmts, alter+col+"ADD GENERATED "+identity(want.Identity)+" AS IDENTITY",
				"SELECT setval(pg_get_serial_sequence("+quoteText(g.table(table))+", "+quoteText(want.Name)+"), coalesce(max("+g.ident(want.Name)+"), 0) + 1, false) FROM "+g.table(table))
			what = append(what, "now an identity")
			notes = append(notes, "the identity's sequence is set past the largest value already there, so new rows do not collide")
		case want.Identity == "":
			stmts = append(stmts, alter+col+"DROP IDENTITY")
			what = append(what, "no longer an identity")
		default:
			stmts = append(stmts, alter+col+"SET GENERATED "+identity(want.Identity))
			what = append(what, "identity now generated "+strings.ToLower(identity(want.Identity)))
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
		g.add(Change{Object: table, Text: text + ": " + strings.Join(what, ", "), Note: strings.Join(notes, "; "), SQL: stmts, phase: phaseColumns})
	}
}

// shortType is a type as people read it: without its schema when that is
// the snapshot's own.
func (g *gen) shortType(typ string, s *Snapshot) string {
	return strings.ReplaceAll(Reschema(typ, s.Schema, "\x00", "postgres"), "\x00.", "")
}

// partsDiff compares constraints (cons) or indexes.
func (g *gen) partsDiff(table, alter string, want, have []Part, cons bool) {
	w, h := parts(want), parts(have)
	if g.pg() {
		// One that differs only by its name, as a renamed table's primary
		// key does, is renamed: dropping it would rebuild its index, and
		// fail while a foreign key needs it.
		for _, hn := range sortedKeys(h) {
			hp := h[hn]
			if _, ok := w[hn]; ok {
				continue
			}
			for _, wn := range sortedKeys(w) {
				wp := w[wn]
				if _, ok := h[wn]; ok || wp.Kind != hp.Kind || !g.same(wp.Def, renamedPart(hp.Def, hn, wn)) {
					continue
				}
				stmt := alter + "RENAME CONSTRAINT " + g.ident(hn) + " TO " + g.ident(wn)
				if !cons {
					stmt = "ALTER INDEX " + g.ident(g.have.Schema) + "." + g.ident(hn) + " RENAME TO " + g.ident(wn)
				}
				g.add(Change{Object: table, Text: g.partName(hp) + " renamed to " + wn, SQL: []string{stmt}, phase: phaseRenames})
				delete(h, hn)
				delete(w, wn)
				break
			}
		}
	}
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

// renamedPart is an index's definition under another name: CREATE INDEX
// writes the name, a constraint's definition does not.
func renamedPart(def, from, to string) string {
	for _, f := range []string{Ident(from, "postgres"), from} {
		if at := strings.Index(def, "INDEX "+f+" ON "); at >= 0 {
			return def[:at] + "INDEX " + Ident(to, "postgres") + " ON " + def[at+len("INDEX "+f+" ON "):]
		}
	}
	return def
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
	renamed, maybe := g.tableRenames(want, have)
	for _, n := range sortedKeys(want) {
		w := want[n]
		h := have[n]
		if r := renamed[n]; r != nil {
			c := *r
			c.Name = n
			h = &c
		}
		if h == nil {
			sql := []string{strings.TrimRight(w.Create, "; \n")}
			for _, p := range append(append([]Part{}, w.Indexes...), w.Triggers...) {
				sql = append(sql, strings.TrimRight(p.Def, "; \n"))
			}
			g.add(maybe.mark(Change{Object: n, Text: "table added", SQL: sql, phase: phaseCreateTables}, n, false))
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
		if want[n] == nil && !renamedFrom(renamed, n) {
			g.add(maybe.mark(Change{Object: n, Text: "table dropped", Destroys: true, Note: "its rows go with it",
				SQL: []string{"DROP TABLE " + g.ident(n)}, phase: phaseDropTables}, n, true))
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
	var dropped, added []cand
	prev := ""
	for _, c := range w.Columns {
		if h.column(c.Name) == nil {
			added = append(added, cand{name: c.Name, shape: g.colShape(c, g.want), prev: prev})
		}
		prev = c.Name
	}
	prev = ""
	for _, c := range h.Columns {
		if w.column(c.Name) == nil {
			dropped = append(dropped, cand{name: c.Name, shape: g.colShape(c, g.have), prev: prev})
		}
		prev = c.Name
	}
	renamed := map[string]string{} // new name to old
	var keys, maybe []string
	for _, p := range pairUp(dropped, added) {
		key := renameKey(w.Name, p.from, p.to)
		keys = append(keys, key)
		if g.opts.Renames[key] {
			renamed[p.to] = p.from
		} else {
			maybe = append(maybe, p.from+" to "+p.to)
		}
	}
	gone := map[string]bool{}
	for _, from := range renamed {
		gone[from] = true
	}
	var what, common, from []string
	destroys := false
	for _, c := range w.Columns {
		hc := h.column(c.Name)
		if old, ok := renamed[c.Name]; ok {
			what = append(what, old+" renamed to "+c.Name)
			common, from = append(common, g.ident(c.Name)), append(from, g.ident(old))
			continue
		}
		switch {
		case hc == nil:
			what = append(what, c.Name+" added")
		case space(hc.Def) != space(c.Def):
			what = append(what, c.Name+" changed")
			common, from = append(common, g.ident(c.Name)), append(from, g.ident(c.Name))
		default:
			common, from = append(common, g.ident(c.Name)), append(from, g.ident(c.Name))
		}
	}
	for _, c := range h.Columns {
		if w.column(c.Name) == nil && !gone[c.Name] {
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
	sql := []string{
		create,
		"INSERT INTO " + g.ident(tmp) + " (" + strings.Join(common, ", ") + ") SELECT " + strings.Join(from, ", ") + " FROM " + g.ident(w.Name),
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
	switch {
	case len(maybe) > 0:
		note += "; maybe renamed: " + strings.Join(maybe, ", ") + ": r renames instead, which keeps their data"
	case len(renamed) > 0:
		note += "; r drops and adds the renamed columns instead"
	}
	g.add(Change{Object: w.Name, Text: "table changed (" + strings.Join(what, ", ") + ")", Destroys: destroys, Note: note, SQL: sql, Renames: keys, phase: phaseRebuild})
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
// from.t become to.t. Text in comments is left alone, and so is text in
// strings, but for a name cast to regclass, as in
// nextval('from.t_id_seq'::regclass).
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
		regclass := i+2 < len(toks) && toks[i+1].Text == "::" && toks[i+2].Is("regclass")
		if t.Kind == sqltext.String && regclass && strings.HasPrefix(t.Text, "'") && strings.HasSuffix(t.Text, "'") && len(t.Text) >= 2 {
			inner := t.Text[1 : len(t.Text)-1]
			if !strings.Contains(inner, "'") && !strings.ContainsAny(inner, " \t\n") {
				if r := Reschema(inner, from, to, dialect); r != inner && len(sqltext.Lex(inner, d)) == 3 {
					b.WriteString("'" + r + "'")
					continue
				}
			}
		}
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
	maybe := 0
	for _, c := range changes {
		if len(c.Renames) > 0 && strings.Contains(c.Note, "maybe ") {
			maybe++
		}
	}
	if maybe > 0 {
		b.WriteString("-- A schema does not record renames: the changes marked \"maybe renamed\" below may be one, which\n-- keeps the data. In quarry's Compare view, r makes them renames.\n")
	}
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

// types compares PostgreSQL's enum types. A type is created before the
// tables that use it and dropped after them.
func (g *gen) types() {
	want, have := map[string]*Type{}, map[string]*Type{}
	for _, t := range g.want.Types {
		want[t.Name] = t
	}
	for _, t := range g.have.Types {
		have[t.Name] = t
	}
	for _, n := range sortedKeys(want) {
		w, h := want[n], have[n]
		switch {
		case h == nil:
			g.add(Change{Object: n, Text: "enum type added", SQL: []string{"CREATE TYPE " + g.table(n) + " AS ENUM (" + labels(w.Labels) + ")"}, phase: phaseCreateTypes})
		case !slicesEqual(w.Labels, h.Labels):
			g.enumChanged(w, h)
		}
	}
	for _, n := range sortedKeys(have) {
		if want[n] == nil {
			g.add(Change{Object: n, Text: "enum type dropped", Note: "fails while a column still uses it",
				SQL: []string{"DROP TYPE " + g.table(n)}, phase: phaseDropTypes})
		}
	}
}

func labels(ls []string) string {
	q := make([]string, len(ls))
	for i, l := range ls {
		q[i] = quoteText(l)
	}
	return strings.Join(q, ", ")
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// enumChanged changes an enum type's values. Values only added, the old
// ones still in order, are added in place; PostgreSQL cannot drop or
// reorder values, so otherwise the type is made again and every column
// of it converted.
func (g *gen) enumChanged(w, h *Type) {
	typ := g.table(w.Name)
	had := map[string]bool{}
	for _, l := range h.Labels {
		had[l] = true
	}
	kept := []string{}
	for _, l := range w.Labels {
		if had[l] {
			kept = append(kept, l)
		}
	}
	if slicesEqual(kept, h.Labels) {
		var stmts, added []string
		for i, l := range w.Labels {
			if had[l] {
				continue
			}
			s := "ALTER TYPE " + typ + " ADD VALUE " + quoteText(l)
			switch {
			case i > 0:
				s += " AFTER " + quoteText(w.Labels[i-1])
			case len(h.Labels) > 0:
				s += " BEFORE " + quoteText(h.Labels[0])
			}
			stmts = append(stmts, s)
			added = append(added, l)
		}
		g.add(Change{Object: w.Name, Text: "enum type: " + strings.Join(added, ", ") + " added", SQL: stmts,
			Note: "a value added in a transaction cannot be used until it commits: a statement below that writes it fails", phase: phaseCreateTypes})
		return
	}
	old := w.Name + "__quarry_old"
	stmts := []string{
		"ALTER TYPE " + typ + " RENAME TO " + g.ident(old),
		"CREATE TYPE " + typ + " AS ENUM (" + labels(w.Labels) + ")",
	}
	for _, t := range g.have.Tables {
		for _, c := range t.Columns {
			schema, name, array := typeRef(c.Type)
			if schema != g.have.Schema || name != w.Name {
				continue
			}
			alter := "ALTER TABLE " + g.table(t.Name) + " ALTER COLUMN " + g.ident(c.Name) + " "
			if c.Default != "" {
				stmts = append(stmts, alter+"DROP DEFAULT")
			}
			cast := "::text::" + typ
			to := typ
			if array {
				cast, to = "::text[]::"+typ+"[]", typ+"[]"
			}
			stmts = append(stmts, alter+"TYPE "+to+" USING "+g.ident(c.Name)+cast)
			if c.Default != "" {
				stmts = append(stmts, alter+"SET DEFAULT "+c.Default)
			}
		}
	}
	stmts = append(stmts, "DROP TYPE "+g.ident(g.have.Schema)+"."+g.ident(old))
	g.add(Change{Object: w.Name, Text: "enum type: values removed or reordered", SQL: stmts,
		Note:  "PostgreSQL cannot drop or reorder an enum's values: the type is made again and each column of it converted, which rewrites those tables and fails while a row holds a value that is gone",
		phase: phaseCreateTypes})
}

// typeRef reads a type as format_type writes it: [schema.]name[[]].
func typeRef(typ string) (schema, name string, array bool) {
	typ, array = strings.CutSuffix(strings.TrimSpace(typ), "[]")
	var words []string
	for _, t := range sqltext.Lex(typ, sqltext.Postgres) {
		switch t.Kind {
		case sqltext.Word, sqltext.Quoted:
			words = append(words, sqltext.Ident(t))
		case sqltext.Space:
		default:
			if t.Text != "." {
				return "", "", false
			}
		}
	}
	switch len(words) {
	case 1:
		return "", words[0], array
	case 2:
		return words[0], words[1], array
	}
	return "", "", false
}

// sequences compares PostgreSQL's sequences: created before the tables
// whose defaults draw on them, settings changed in place, dropped after
// the tables (a serial column's goes with its table).
func (g *gen) sequences() {
	want, have := map[string]*Sequence{}, map[string]*Sequence{}
	for _, q := range g.want.Sequences {
		want[q.Name] = q
	}
	for _, q := range g.have.Sequences {
		have[q.Name] = q
	}
	for _, n := range sortedKeys(want) {
		w, h := want[n], have[n]
		switch {
		case h == nil:
			g.add(Change{Object: n, Text: "sequence added", SQL: []string{"CREATE SEQUENCE " + g.table(n) + " " + w.Def}, phase: phaseCreateSequences})
		case w.Def != h.Def:
			g.add(Change{Object: n, Text: "sequence changed", SQL: []string{"ALTER SEQUENCE " + g.table(n) + " " + w.Def}, phase: phaseCreateSequences})
		}
		if w.OwnedBy != "" && (h == nil || h.OwnedBy != w.OwnedBy) {
			t, c, _ := strings.Cut(w.OwnedBy, ".")
			g.add(Change{Object: n, Text: "sequence owned by " + w.OwnedBy, SQL: []string{"ALTER SEQUENCE " + g.table(n) + " OWNED BY " + g.table(t) + "." + g.ident(c)}, phase: phaseAddKeys})
		}
	}
	for _, n := range sortedKeys(have) {
		if want[n] == nil {
			g.add(Change{Object: n, Text: "sequence dropped", Note: "where it had got to goes with it",
				SQL: []string{"DROP SEQUENCE IF EXISTS " + g.table(n)}, phase: phaseDropSequences})
		}
	}
}

// routines compares functions and procedures by their definitions.
func (g *gen) routines() {
	want, have := map[string]*Routine{}, map[string]*Routine{}
	for _, r := range g.want.Routines {
		want[r.Key] = r
	}
	for _, r := range g.have.Routines {
		have[r.Key] = r
	}
	kind := func(r *Routine) string { return strings.ToLower(r.Kind) }
	create := func(r *Routine) []string {
		def := g.moved(r.Def)
		if g.pg() {
			// A body may read tables the migration has not made yet.
			return []string{"SET LOCAL check_function_bodies = off", def}
		}
		return []string{def}
	}
	drop := func(r *Routine, schema string) string {
		if g.pg() {
			return "DROP " + r.Kind + " " + g.ident(g.have.Schema) + "." + r.Drop
		}
		return "DROP " + r.Kind + " IF EXISTS " + r.Drop
	}
	for _, n := range sortedKeys(want) {
		w, h := want[n], have[n]
		switch {
		case h == nil:
			g.add(Change{Object: n, Text: kind(w) + " added", SQL: create(w), phase: phaseRoutines})
		case !g.same(w.Def, h.Def):
			ch := Change{Object: n, Text: kind(w) + " changed", phase: phaseRoutines}
			if g.pg() {
				ch.SQL = create(w)
				ch.Note = "CREATE OR REPLACE cannot change what it returns: if that changed, drop it first"
			} else {
				ch.SQL = append([]string{drop(h, g.have.Schema)}, create(w)...)
			}
			g.add(ch)
		}
	}
	for _, n := range sortedKeys(have) {
		if want[n] == nil {
			g.add(Change{Object: n, Text: kind(have[n]) + " dropped", Note: "fails while something still uses it",
				SQL: []string{drop(have[n], g.have.Schema)}, phase: phaseDropRoutines})
		}
	}
}

// triggers compares each table's triggers, PostgreSQL's and MySQL's: a
// changed one is dropped and created again, once its table and the
// functions it runs are in place. A dropped table's go with it.
func (g *gen) triggers() {
	want, have := tablesByName(g.want.Tables), tablesByName(g.have.Tables)
	for _, n := range sortedKeys(want) {
		w := want[n]
		hs := map[string]Part{}
		if h := have[n]; h != nil {
			hs = parts(h.Triggers)
		} else if h := g.renamed[n]; h != nil {
			hs = parts(h.Triggers) // a renamed table keeps its triggers
		}
		ws := parts(w.Triggers)
		for _, tn := range sortedKeys(ws) {
			wt := ws[tn]
			ht, ok := hs[tn]
			if ok && g.same(wt.Def, ht.Def) {
				continue
			}
			text := "trigger " + tn + " added"
			if ok {
				text = "trigger " + tn + " changed: dropped, then created again"
				g.add(Change{Object: n, Text: "trigger " + tn + " dropped to be created again", SQL: []string{g.dropTrigger(n, tn)}, phase: phaseDropKeys})
			}
			g.add(Change{Object: n, Text: text, SQL: []string{g.moved(wt.Def)}, phase: phaseTriggers})
		}
		for _, tn := range sortedKeys(hs) {
			if _, ok := ws[tn]; !ok {
				g.add(Change{Object: n, Text: "trigger " + tn + " dropped", SQL: []string{g.dropTrigger(n, tn)}, phase: phaseDropKeys})
			}
		}
	}
}

func (g *gen) dropTrigger(table, name string) string {
	if g.pg() {
		return "DROP TRIGGER " + g.ident(name) + " ON " + g.table(table)
	}
	return "DROP TRIGGER IF EXISTS " + g.ident(name)
}
