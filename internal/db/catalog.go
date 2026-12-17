package db

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/safe"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Catalog is what a database holds: its schemas and their tables and
// views, with columns, indexes and foreign keys. Every name and comment in
// it has been made safe to draw.
type Catalog struct {
	Schemas []*Schema
	Current string // the schema unqualified names resolve to: search_path, database(), main
}

// Schema is a namespace of tables.
type Schema struct {
	Name   string
	Tables []*Table // sorted by name
}

// Table is a table, view or materialized view.
type Table struct {
	Schema, Name string
	Kind         string // table, view, materialized view, foreign table, partitioned table
	Comment      string
	Rows         int64 // the planner's estimate; -1 when unknown
	Bytes        int64 // on disk, indexes included; -1 when unknown
	Columns      []Column
	Indexes      []Index
	FKs          []ForeignKey
	Refs         []ForeignKey // foreign keys in other tables that point here
}

// Column is a column of a table. (A result's columns are Fields.)
type Column struct {
	Name     string
	Type     string
	Nullable bool
	Default  string
	Comment  string
	PK       bool // part of the primary key
}

// Index is an index on a table.
type Index struct {
	Name    string
	Columns []string // columns or expressions, in order
	Unique  bool
	Primary bool
	Partial bool   // it holds only the rows its WHERE keeps (PostgreSQL, SQLite)
	Method  string // btree, hash, gin…
}

// ForeignKey is a reference from Columns of Table to RefColumns of
// RefTable.
type ForeignKey struct {
	Name                string
	Schema, Table       string
	Columns             []string
	RefSchema, RefTable string
	RefColumns          []string
	OnDelete, OnUpdate  string // CASCADE, SET NULL… ("" for NO ACTION)
}

// IsView reports whether t holds no rows of its own.
func (t *Table) IsView() bool { return t.Kind == "view" }

// Column returns the column called name, or nil.
func (t *Table) Column(name string) *Column {
	for i := range t.Columns {
		if strings.EqualFold(t.Columns[i].Name, name) {
			return &t.Columns[i]
		}
	}
	return nil
}

// Table finds a table by schema and name; an empty schema means Current
// first, then any.
func (c *Catalog) Table(schema, name string) *Table {
	var found *Table
	for _, s := range c.Schemas {
		if schema != "" && !strings.EqualFold(s.Name, schema) {
			continue
		}
		for _, t := range s.Tables {
			if strings.EqualFold(t.Name, name) {
				if schema != "" || s.Name == c.Current {
					return t
				}
				if found == nil {
					found = t
				}
			}
		}
	}
	return found
}

// sep joins lists in one column of catalog queries: the unit separator,
// which no sane name contains.
const sep = "\x1f"

// Catalog reads the catalog.
func (d *DB) Catalog(ctx context.Context) (*Catalog, error) {
	var c *Catalog
	var err error
	switch d.Dialect {
	case sqltext.Postgres:
		// A table another session drops while it is read is an error: read
		// again, now that it is gone.
		for try := 0; try < 5; try++ {
			if c, err = d.pgCatalog(ctx); err == nil || !droppedMeanwhile(err) {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(20*(try+1)) * time.Millisecond):
			}
		}
	case sqltext.MySQL:
		c, err = d.myCatalog(ctx)
	default:
		c, err = d.liteCatalog(ctx)
	}
	if err != nil {
		return nil, d.scrub(fmt.Errorf("reading the catalog: %w", err))
	}
	c.link()
	return c, nil
}

// droppedMeanwhile says whether PostgreSQL lost a table it was describing.
func droppedMeanwhile(err error) bool {
	return strings.Contains(err.Error(), "could not open relation with OID") || strings.Contains(err.Error(), "cache lookup failed for")
}

// link sorts the catalog and records each foreign key on the table it
// points to as well.
func (c *Catalog) link() {
	sort.Slice(c.Schemas, func(i, j int) bool {
		if (c.Schemas[i].Name == c.Current) != (c.Schemas[j].Name == c.Current) {
			return c.Schemas[i].Name == c.Current
		}
		return c.Schemas[i].Name < c.Schemas[j].Name
	})
	for _, s := range c.Schemas {
		sort.Slice(s.Tables, func(i, j int) bool { return s.Tables[i].Name < s.Tables[j].Name })
		for _, t := range s.Tables {
			for _, fk := range t.FKs {
				if r := c.Table(fk.RefSchema, fk.RefTable); r != nil {
					r.Refs = append(r.Refs, fk)
				}
			}
		}
	}
}

// builder collects tables by schema while catalog queries are read.
type builder struct {
	c      *Catalog
	schema map[string]*Schema
	table  map[[2]string]*Table
}

func newBuilder(current string) *builder {
	return &builder{c: &Catalog{Current: safe.Line(current)}, schema: map[string]*Schema{}, table: map[[2]string]*Table{}}
}

func (b *builder) addSchema(name string) *Schema {
	name = safe.Line(name)
	s := b.schema[name]
	if s == nil {
		s = &Schema{Name: name}
		b.schema[name] = s
		b.c.Schemas = append(b.c.Schemas, s)
	}
	return s
}

func (b *builder) addTable(schema, name, kind, comment string, rows, bytes int64) *Table {
	s := b.addSchema(schema)
	t := &Table{Schema: s.Name, Name: safe.Line(name), Kind: kind, Comment: safe.Line(comment), Rows: rows, Bytes: bytes}
	s.Tables = append(s.Tables, t)
	b.table[[2]string{s.Name, t.Name}] = t
	return t
}

func (b *builder) get(schema, name string) *Table {
	return b.table[[2]string{safe.Line(schema), safe.Line(name)}]
}

func list(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, sep)
	for i, p := range parts {
		parts[i] = safe.Line(p)
	}
	return parts
}

// querier is a pool, a connection or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// each runs q and calls f for every row, scanning into dest.
func each(ctx context.Context, db querier, q string, args []any, f func() error, dest ...any) error {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		if err := f(); err != nil {
			return err
		}
	}
	return rows.Err()
}

const pgUser = `n.nspname !~ '^pg_' and n.nspname <> 'information_schema'`

func (d *DB) pgCatalog(ctx context.Context) (*Catalog, error) {
	var cur string
	if err := d.pool.QueryRowContext(ctx, "select coalesce(current_schema(), '')").Scan(&cur); err != nil {
		return nil, err
	}
	b := newBuilder(cur)
	var schema, name, kind, comment, col, typ, def string
	var rows, bytes int64
	var nullable, unique, primary, partial bool
	if err := each(ctx, d.pool, `select nspname from pg_namespace n where `+pgUser+` order by 1`, nil,
		func() error { b.addSchema(schema); return nil }, &schema); err != nil {
		return nil, err
	}
	kinds := map[string]string{"r": "table", "v": "view", "m": "materialized view", "f": "foreign table", "p": "partitioned table"}
	err := each(ctx, d.pool, `
		select n.nspname, c.relname, c.relkind::text, coalesce(obj_description(c.oid, 'pg_class'), ''),
		       c.reltuples::bigint,
		       -- NULL when the table is dropped while this runs
		       coalesce(case when c.relkind in ('r', 'm', 'p') then pg_total_relation_size(c.oid) end, -1)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'v', 'm', 'f', 'p') and not c.relispartition and `+pgUser, nil,
		func() error { b.addTable(schema, name, kinds[kind], comment, rows, bytes); return nil },
		&schema, &name, &kind, &comment, &rows, &bytes)
	if err != nil {
		return nil, err
	}
	err = each(ctx, d.pool, `
		select n.nspname, c.relname, a.attname, format_type(a.atttypid, a.atttypmod), not a.attnotnull,
		       coalesce(pg_get_expr(ad.adbin, ad.adrelid), ''), coalesce(col_description(c.oid, a.attnum), '')
		from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum
		where a.attnum > 0 and not a.attisdropped and c.relkind in ('r', 'v', 'm', 'f', 'p') and `+pgUser+`
		order by n.nspname, c.relname, a.attnum`, nil,
		func() error {
			if t := b.get(schema, name); t != nil {
				t.Columns = append(t.Columns, Column{Name: safe.Line(col), Type: safe.Line(typ), Nullable: nullable,
					Default: safe.Line(def), Comment: safe.Line(comment)})
			}
			return nil
		}, &schema, &name, &col, &typ, &nullable, &def, &comment)
	if err != nil {
		return nil, err
	}
	var cols string
	err = each(ctx, d.pool, `
		select n.nspname, t.relname, i.relname, ix.indisunique, ix.indisprimary, ix.indpred is not null, am.amname,
		       coalesce((select string_agg(pg_get_indexdef(ix.indexrelid, k, true), chr(31) order by k)
		                 from generate_series(1, ix.indnkeyatts) k), '')
		from pg_index ix join pg_class t on t.oid = ix.indrelid join pg_class i on i.oid = ix.indexrelid
		join pg_namespace n on n.oid = t.relnamespace join pg_am am on am.oid = i.relam
		where `+pgUser+` order by 1, 2, ix.indisprimary desc, 3`, nil,
		func() error {
			if t := b.get(schema, name); t != nil {
				ix := Index{Name: safe.Line(col), Unique: unique, Primary: primary, Partial: partial, Method: kind, Columns: list(cols)}
				t.Indexes = append(t.Indexes, ix)
				if primary {
					markPK(t, ix.Columns)
				}
			}
			return nil
		}, &schema, &name, &col, &unique, &primary, &partial, &kind, &cols)
	if err != nil {
		return nil, err
	}
	var refSchema, refTable, refCols, onDel, onUpd string
	actions := map[string]string{"a": "", "r": "RESTRICT", "c": "CASCADE", "n": "SET NULL", "d": "SET DEFAULT"}
	err = each(ctx, d.pool, `
		select n.nspname, c.relname, con.conname,
		       (select string_agg(a.attname, chr(31) order by k.ord) from unnest(con.conkey) with ordinality k(att, ord)
		        join pg_attribute a on a.attrelid = con.conrelid and a.attnum = k.att),
		       fn.nspname, f.relname,
		       (select string_agg(a.attname, chr(31) order by k.ord) from unnest(con.confkey) with ordinality k(att, ord)
		        join pg_attribute a on a.attrelid = con.confrelid and a.attnum = k.att),
		       con.confdeltype::text, con.confupdtype::text
		from pg_constraint con join pg_class c on c.oid = con.conrelid join pg_namespace n on n.oid = c.relnamespace
		join pg_class f on f.oid = con.confrelid join pg_namespace fn on fn.oid = f.relnamespace
		where con.contype = 'f' and `+pgUser+` order by 1, 2, 3`, nil,
		func() error {
			if t := b.get(schema, name); t != nil {
				t.FKs = append(t.FKs, ForeignKey{Name: safe.Line(col), Schema: t.Schema, Table: t.Name, Columns: list(cols),
					RefSchema: safe.Line(refSchema), RefTable: safe.Line(refTable), RefColumns: list(refCols),
					OnDelete: actions[onDel], OnUpdate: actions[onUpd]})
			}
			return nil
		}, &schema, &name, &col, &cols, &refSchema, &refTable, &refCols, &onDel, &onUpd)
	if err != nil {
		return nil, err
	}
	return b.c, nil
}

func markPK(t *Table, cols []string) {
	for _, n := range cols {
		if c := t.Column(n); c != nil {
			c.PK = true
		}
	}
}

const mySystem = `not in ('mysql', 'information_schema', 'performance_schema', 'sys')`

func (d *DB) myCatalog(ctx context.Context) (*Catalog, error) {
	var cur sql.NullString
	if err := d.pool.QueryRowContext(ctx, "select database()").Scan(&cur); err != nil {
		return nil, err
	}
	b := newBuilder(cur.String)
	var schema, name, kind, comment, col, typ, key string
	var def sql.NullString
	var rows, bytes int64
	var nullable, unique bool
	if err := each(ctx, d.pool, `select schema_name from information_schema.schemata where schema_name `+mySystem+` order by 1`, nil,
		func() error { b.addSchema(schema); return nil }, &schema); err != nil {
		return nil, err
	}
	kinds := map[string]string{"BASE TABLE": "table", "VIEW": "view", "SYSTEM VIEW": "view"}
	err := each(ctx, d.pool, `
		select table_schema, table_name, table_type, coalesce(table_comment, ''),
		       coalesce(table_rows, -1), coalesce(data_length + index_length, -1)
		from information_schema.tables where table_schema `+mySystem, nil,
		func() error {
			k := kinds[kind]
			if k == "" {
				k = strings.ToLower(kind)
			}
			if k == "view" {
				rows, bytes, comment = -1, -1, ""
			}
			b.addTable(schema, name, k, comment, rows, bytes)
			return nil
		}, &schema, &name, &kind, &comment, &rows, &bytes)
	if err != nil {
		return nil, err
	}
	err = each(ctx, d.pool, `
		select table_schema, table_name, column_name, column_type, is_nullable = 'YES', column_default,
		       coalesce(column_comment, ''), column_key
		from information_schema.columns where table_schema `+mySystem+`
		order by table_schema, table_name, ordinal_position`, nil,
		func() error {
			if t := b.get(schema, name); t != nil {
				t.Columns = append(t.Columns, Column{Name: safe.Line(col), Type: safe.Line(typ), Nullable: nullable,
					Default: safe.Line(def.String), Comment: safe.Line(comment), PK: key == "PRI"})
			}
			return nil
		}, &schema, &name, &col, &typ, &nullable, &def, &comment, &key)
	if err != nil {
		return nil, err
	}
	var cols string
	err = each(ctx, d.pool, `
		select table_schema, table_name, index_name, non_unique = 0, lower(index_type),
		       group_concat(coalesce(column_name, '(expression)') order by seq_in_index separator '`+sep+`')
		from information_schema.statistics where table_schema `+mySystem+`
		group by table_schema, table_name, index_name, non_unique, index_type
		order by 1, 2, index_name = 'PRIMARY' desc, 3`, nil,
		func() error {
			if t := b.get(schema, name); t != nil {
				t.Indexes = append(t.Indexes, Index{Name: safe.Line(col), Unique: unique, Primary: col == "PRIMARY",
					Method: kind, Columns: list(cols)})
			}
			return nil
		}, &schema, &name, &col, &unique, &kind, &cols)
	if err != nil {
		return nil, err
	}
	var refSchema, refTable, refCols, onDel, onUpd string
	err = each(ctx, d.pool, `
		select k.table_schema, k.table_name, k.constraint_name,
		       group_concat(k.column_name order by k.ordinal_position separator '`+sep+`'),
		       k.referenced_table_schema, k.referenced_table_name,
		       group_concat(k.referenced_column_name order by k.ordinal_position separator '`+sep+`'),
		       r.delete_rule, r.update_rule
		from information_schema.key_column_usage k
		join information_schema.referential_constraints r
		  on r.constraint_schema = k.constraint_schema and r.constraint_name = k.constraint_name and r.table_name = k.table_name
		where k.referenced_table_name is not null and k.table_schema `+mySystem+`
		group by k.table_schema, k.table_name, k.constraint_name, k.referenced_table_schema, k.referenced_table_name,
		         r.delete_rule, r.update_rule
		order by 1, 2, 3`, nil,
		func() error {
			if t := b.get(schema, name); t != nil {
				t.FKs = append(t.FKs, ForeignKey{Name: safe.Line(col), Schema: t.Schema, Table: t.Name, Columns: list(cols),
					RefSchema: safe.Line(refSchema), RefTable: safe.Line(refTable), RefColumns: list(refCols),
					OnDelete: noAction(onDel), OnUpdate: noAction(onUpd)})
			}
			return nil
		}, &schema, &name, &col, &cols, &refSchema, &refTable, &refCols, &onDel, &onUpd)
	if err != nil {
		return nil, err
	}
	return b.c, nil
}

// TableSizes says how many bytes each SQLite table takes with its indexes,
// from dbstat when compiled in. It reads every page of the file, so the
// catalog leaves sizes unknown and this fills them in afterwards. Other
// databases' catalogs have their sizes already: it returns nil for them.
func (d *DB) TableSizes(ctx context.Context) (map[string]int64, error) {
	if d.Dialect != sqltext.SQLite {
		return nil, nil
	}
	sizes := map[string]int64{}
	var name string
	var size int64
	err := each(ctx, d.pool, `select coalesce(m.tbl_name, s.name), sum(s.pgsize) from dbstat s left join sqlite_schema m on m.name = s.name group by 1`, nil,
		func() error { sizes[safe.Line(name)] += size; return nil }, &name, &size)
	return sizes, err
}

// SetSizes fills in the sizes TableSizes read.
func (c *Catalog) SetSizes(sizes map[string]int64) {
	for _, s := range c.Schemas {
		if s.Name != "main" {
			continue
		}
		for _, t := range s.Tables {
			if b, ok := sizes[t.Name]; ok && !t.IsView() {
				t.Bytes = b
			}
		}
	}
}

func noAction(s string) string {
	if s == "NO ACTION" {
		return ""
	}
	return s
}

func (d *DB) liteCatalog(ctx context.Context) (*Catalog, error) {
	b := newBuilder("main")
	b.addSchema("main")
	type obj struct{ name, kind string }
	var objs []obj
	var name, kind string
	if err := each(ctx, d.pool, `select name, type from sqlite_schema where type in ('table', 'view') and name not like 'sqlite_%' order by name`, nil,
		func() error { objs = append(objs, obj{name, kind}); return nil }, &name, &kind); err != nil {
		return nil, err
	}
	// Sizes come later, from TableSizes: dbstat reads the whole file.
	sizes := map[string]int64{}
	var size int64
	counts := map[string]int64{}
	_ = each(ctx, d.pool, `select tbl, max(cast(substr(stat, 1, instr(stat || ' ', ' ') - 1) as integer)) from sqlite_stat1 group by tbl`, nil,
		func() error { counts[name] = size; return nil }, &name, &size)
	for _, o := range objs {
		rows, ok := counts[o.name]
		if !ok {
			rows = -1
		}
		bytes, ok := sizes[o.name]
		if !ok || o.kind == "view" {
			bytes = -1
		}
		t := b.addTable("main", o.name, o.kind, "", rows, bytes)
		var cname, ctype string
		var def sql.NullString
		var notnull, pk, hidden int
		err := each(ctx, d.pool, `select name, type, "notnull", dflt_value, pk, hidden from pragma_table_xinfo(?) where hidden <> 1`, []any{o.name},
			func() error {
				t.Columns = append(t.Columns, Column{Name: safe.Line(cname), Type: safe.Line(ctype), Nullable: notnull == 0 && pk == 0,
					Default: safe.Line(def.String), PK: pk > 0})
				return nil
			}, &cname, &ctype, &notnull, &def, &pk, &hidden)
		if err != nil {
			return nil, err
		}
		if o.kind == "view" {
			continue
		}
		var pkCols []string
		for _, c := range t.Columns {
			if c.PK {
				pkCols = append(pkCols, c.Name)
			}
		}
		var iname, origin string
		var uniq, part int
		type ix struct {
			name    string
			unique  bool
			origin  string
			partial bool
		}
		var ixs []ix
		if err := each(ctx, d.pool, `select name, "unique", origin, partial from pragma_index_list(?) order by name`, []any{o.name},
			func() error { ixs = append(ixs, ix{iname, uniq == 1, origin, part == 1}); return nil }, &iname, &uniq, &origin, &part); err != nil {
			return nil, err
		}
		hasPK := false
		for _, x := range ixs {
			var cols []string
			var cn sql.NullString
			if err := each(ctx, d.pool, `select name from pragma_index_info(?) order by seqno`, []any{x.name},
				func() error {
					n := "(expression)"
					if cn.Valid {
						n = safe.Line(cn.String)
					}
					cols = append(cols, n)
					return nil
				}, &cn); err != nil {
				return nil, err
			}
			t.Indexes = append(t.Indexes, Index{Name: safe.Line(x.name), Columns: cols, Unique: x.unique, Primary: x.origin == "pk", Partial: x.partial, Method: "btree"})
			hasPK = hasPK || x.origin == "pk"
		}
		if !hasPK && len(pkCols) > 0 {
			// An INTEGER PRIMARY KEY is the rowid itself: the table's own
			// B-tree is the index.
			t.Indexes = append([]Index{{Name: "rowid", Columns: pkCols, Unique: true, Primary: true, Method: "the table's own B-tree"}}, t.Indexes...)
		}
		var id, seq int
		var ref, from string
		var to sql.NullString
		var onUpd, onDel string
		fks := map[int]*ForeignKey{}
		var order []int
		if err := each(ctx, d.pool, `select id, seq, "table", "from", "to", on_update, on_delete from pragma_foreign_key_list(?) order by id, seq`, []any{o.name},
			func() error {
				fk := fks[id]
				if fk == nil {
					fk = &ForeignKey{Name: fmt.Sprintf("fk_%s_%d", o.name, id), Schema: "main", Table: t.Name, RefSchema: "main",
						RefTable: safe.Line(ref), OnDelete: noAction(onDel), OnUpdate: noAction(onUpd)}
					fks[id] = fk
					order = append(order, id)
				}
				fk.Columns = append(fk.Columns, safe.Line(from))
				fk.RefColumns = append(fk.RefColumns, safe.Line(to.String))
				return nil
			}, &id, &seq, &ref, &from, &to, &onUpd, &onDel); err != nil {
			return nil, err
		}
		for _, i := range order {
			t.FKs = append(t.FKs, *fks[i])
		}
	}
	// A foreign key naming no columns refers to the primary key.
	for _, t := range b.c.Schemas[0].Tables {
		for i, fk := range t.FKs {
			if len(fk.RefColumns) > 0 && fk.RefColumns[0] == "" {
				if r := b.get("main", fk.RefTable); r != nil {
					var pk []string
					for _, c := range r.Columns {
						if c.PK {
							pk = append(pk, c.Name)
						}
					}
					t.FKs[i].RefColumns = pk
				}
			}
		}
	}
	return b.c, nil
}
