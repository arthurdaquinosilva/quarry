package db

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/schemadiff"
	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Snapshot describes schema for schemadiff: its tables with their
// columns, constraints and indexes, and its views, in the database's own
// words. An empty schema is the current one.
func (d *DB) Snapshot(ctx context.Context, schema string) (*schemadiff.Snapshot, error) {
	var s *schemadiff.Snapshot
	var err error
	switch d.Dialect {
	case sqltext.MySQL:
		s, err = d.mySnapshot(ctx, schema)
	case sqltext.SQLite:
		s, err = d.liteSnapshot(ctx)
	default:
		s, err = d.pgSnapshot(ctx, schema)
	}
	if err != nil {
		return nil, d.scrub(err)
	}
	sort.Slice(s.Tables, func(i, j int) bool { return s.Tables[i].Name < s.Tables[j].Name })
	sort.Slice(s.Views, func(i, j int) bool { return s.Views[i].Name < s.Views[j].Name })
	return s, nil
}

func (d *DB) pgSnapshot(ctx context.Context, schema string) (*schemadiff.Snapshot, error) {
	if schema == "" {
		if err := d.pool.QueryRowContext(ctx, "select coalesce(current_schema(), 'public')").Scan(&schema); err != nil {
			return nil, err
		}
	}
	s := &schemadiff.Snapshot{Dialect: "postgres", Schema: schema}
	// With only pg_catalog on the search path, the catalog's functions
	// name every type, table and function of the schema with the schema
	// in front, whichever schema the connection works in: both sides of a
	// comparison read alike, and what is created lands in the right one.
	tx, err := d.pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "select set_config('search_path', 'pg_catalog', true)"); err != nil {
		return nil, err
	}
	types := map[string]*schemadiff.Type{}
	var name, kind, comment, def string
	var label sql.NullString
	if err := each(ctx, tx, `
		select t.typname, e.enumlabel
		from pg_type t join pg_namespace n on n.oid = t.typnamespace
		left join pg_enum e on e.enumtypid = t.oid
		where n.nspname = $1 and t.typtype = 'e'
		order by t.typname, e.enumsortorder`, []any{schema},
		func() error {
			ty := types[name]
			if ty == nil {
				ty = &schemadiff.Type{Name: name}
				types[name] = ty
				s.Types = append(s.Types, ty)
			}
			if label.Valid {
				ty.Labels = append(ty.Labels, label.String)
			}
			return nil
		}, &name, &label); err != nil {
		return nil, err
	}
	tables := map[string]*schemadiff.Table{}
	if err := each(ctx, tx, `
		select c.relname, c.relkind::text, coalesce(obj_description(c.oid, 'pg_class'), ''),
		       case when c.relkind in ('v', 'm') then pg_get_viewdef(c.oid, true) else '' end
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relkind in ('r', 'p', 'v', 'm') and not c.relispartition`, []any{schema},
		func() error {
			switch kind {
			case "v", "m":
				v := &schemadiff.View{Name: name, Materialized: kind == "m", Def: strings.TrimRight(strings.TrimSpace(def), ";")}
				what := "VIEW "
				if v.Materialized {
					what = "MATERIALIZED VIEW "
				}
				v.Create = "CREATE " + what + schemadiff.Ident(schema, "postgres") + "." + schemadiff.Ident(name, "postgres") + " AS\n" + v.Def
				s.Views = append(s.Views, v)
			default:
				t := &schemadiff.Table{Name: name, Comment: comment}
				tables[name] = t
				s.Tables = append(s.Tables, t)
			}
			return nil
		}, &name, &kind, &comment, &def); err != nil {
		return nil, err
	}
	var col, typ, identity, generated string
	var nullable bool
	if err := each(ctx, tx, `
		select c.relname, a.attname, format_type(a.atttypid, a.atttypmod), not a.attnotnull,
		       coalesce(pg_get_expr(ad.adbin, ad.adrelid), ''), coalesce(col_description(c.oid, a.attnum), ''),
		       a.attidentity::text, a.attgenerated::text
		from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum
		where n.nspname = $1 and a.attnum > 0 and not a.attisdropped and c.relkind in ('r', 'p')
		order by c.relname, a.attnum`, []any{schema},
		func() error {
			if t := tables[name]; t != nil {
				t.Columns = append(t.Columns, schemadiff.Column{Name: col, Type: typ, Nullable: nullable, Default: def, Comment: comment,
					Identity: identity, Generated: generated == "s"})
			}
			return nil
		}, &name, &col, &typ, &nullable, &def, &comment, &identity, &generated); err != nil {
		return nil, err
	}
	if err := each(ctx, tx, `
		select c.relname, con.conname, con.contype::text, pg_get_constraintdef(con.oid)
		from pg_constraint con join pg_class c on c.oid = con.conrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and con.contype in ('p', 'u', 'c', 'f', 'x') order by 1, 2`, []any{schema},
		func() error {
			if t := tables[name]; t != nil {
				if kind == "x" {
					kind = "c"
				}
				t.Constraints = append(t.Constraints, schemadiff.Part{Name: col, Kind: kind, Def: def})
			}
			return nil
		}, &name, &col, &kind, &def); err != nil {
		return nil, err
	}
	if err := each(ctx, tx, `
		select t.relname, i.relname, pg_get_indexdef(ix.indexrelid)
		from pg_index ix join pg_class t on t.oid = ix.indrelid join pg_class i on i.oid = ix.indexrelid
		join pg_namespace n on n.oid = t.relnamespace
		where n.nspname = $1 and t.relkind in ('r', 'p')
		  and not exists (select 1 from pg_constraint c where c.conindid = ix.indexrelid and c.conrelid = ix.indrelid)
		order by 1, 2`, []any{schema},
		func() error {
			if t := tables[name]; t != nil {
				t.Indexes = append(t.Indexes, schemadiff.Part{Name: col, Kind: "i", Def: def})
			}
			return nil
		}, &name, &col, &def); err != nil {
		return nil, err
	}
	for _, t := range s.Tables {
		t.Create = pgCreate(schema, t)
	}
	return s, nil
}

// pgCreate writes a table's CREATE TABLE: its columns, primary key,
// unique and check constraints. Foreign keys and indexes come after.
func pgCreate(schema string, t *schemadiff.Table) string {
	var lines []string
	for _, c := range t.Columns {
		lines = append(lines, "    "+schemadiff.PGColumn(c))
	}
	for _, p := range t.Constraints {
		if p.Kind != "f" {
			lines = append(lines, "    CONSTRAINT "+schemadiff.Ident(p.Name, "postgres")+" "+p.Def)
		}
	}
	return "CREATE TABLE " + schemadiff.Ident(schema, "postgres") + "." + schemadiff.Ident(t.Name, "postgres") + " (\n" + strings.Join(lines, ",\n") + "\n)"
}

var myAutoIncrement = regexp.MustCompile(` AUTO_INCREMENT=\d+`)

func (d *DB) mySnapshot(ctx context.Context, schema string) (*schemadiff.Snapshot, error) {
	if schema == "" {
		var cur sql.NullString
		if err := d.pool.QueryRowContext(ctx, "select database()").Scan(&cur); err != nil {
			return nil, err
		}
		if !cur.Valid {
			return nil, fmt.Errorf("no database chosen: name one in the connection")
		}
		schema = cur.String
	}
	s := &schemadiff.Snapshot{Dialect: "mysql", Schema: schema}
	var names []string
	var name, kind, def string
	if err := each(ctx, d.pool, `select table_name, table_type from information_schema.tables where table_schema = ? order by 1`, []any{schema},
		func() error {
			if kind == "BASE TABLE" {
				names = append(names, name)
			}
			return nil
		}, &name, &kind); err != nil {
		return nil, err
	}
	for _, n := range names {
		var tn, create string
		if err := d.pool.QueryRowContext(ctx, "show create table "+QuoteIdent(sqltext.MySQL, schema)+"."+QuoteIdent(sqltext.MySQL, n)).Scan(&tn, &create); err != nil {
			return nil, err
		}
		s.Tables = append(s.Tables, myTable(n, create))
	}
	if err := each(ctx, d.pool, `select table_name, view_definition from information_schema.views where table_schema = ? order by 1`, []any{schema},
		func() error {
			s.Views = append(s.Views, &schemadiff.View{Name: name, Def: def,
				Create: "CREATE OR REPLACE VIEW " + schemadiff.Ident(name, "mysql") + " AS " + def})
			return nil
		}, &name, &def); err != nil {
		return nil, err
	}
	return s, nil
}

// myTable reads SHOW CREATE TABLE's lines: each column, key and
// constraint on a line of its own, then the table's options.
func myTable(name, create string) *schemadiff.Table {
	t := &schemadiff.Table{Name: name, Create: myAutoIncrement.ReplaceAllString(create, "")}
	lines := strings.Split(create, "\n")
	for i, l := range lines {
		if i == 0 {
			continue
		}
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, ")") {
			t.Options = strings.TrimSpace(myAutoIncrement.ReplaceAllString(strings.TrimPrefix(l, ")"), ""))
			break
		}
		l = strings.TrimSuffix(l, ",")
		switch {
		case strings.HasPrefix(l, "`"):
			n := backticked(l)
			t.Columns = append(t.Columns, schemadiff.Column{Name: n, Def: l})
		case strings.HasPrefix(l, "PRIMARY KEY"):
			t.Constraints = append(t.Constraints, schemadiff.Part{Name: "PRIMARY", Kind: "p", Def: l})
		case strings.HasPrefix(l, "UNIQUE KEY"):
			t.Constraints = append(t.Constraints, schemadiff.Part{Name: backticked(strings.TrimPrefix(l, "UNIQUE KEY ")), Kind: "u", Def: l})
		case strings.HasPrefix(l, "CONSTRAINT"):
			k := "c"
			if strings.Contains(l, " FOREIGN KEY ") {
				k = "f"
			}
			t.Constraints = append(t.Constraints, schemadiff.Part{Name: backticked(strings.TrimPrefix(l, "CONSTRAINT ")), Kind: k, Def: l})
		default: // KEY, FULLTEXT KEY, SPATIAL KEY
			if at := strings.Index(l, "`"); at >= 0 {
				t.Indexes = append(t.Indexes, schemadiff.Part{Name: backticked(l[at:]), Kind: "i", Def: l})
			}
		}
	}
	return t
}

// backticked reads the `name` s starts with.
func backticked(s string) string {
	if !strings.HasPrefix(s, "`") {
		return ""
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] == '`' {
			if i+1 < len(s) && s[i+1] == '`' {
				b.WriteByte('`')
				i++
				continue
			}
			break
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func (d *DB) liteSnapshot(ctx context.Context) (*schemadiff.Snapshot, error) {
	s := &schemadiff.Snapshot{Dialect: "sqlite", Schema: "main"}
	tables := map[string]*schemadiff.Table{}
	type obj struct{ typ, name, tbl, sql string }
	var objs []obj
	var o obj
	if err := each(ctx, d.pool, `select type, name, tbl_name, sql from sqlite_schema
		where sql is not null and name not like 'sqlite_%' order by type = 'table' desc, name`, nil,
		func() error { objs = append(objs, o); return nil }, &o.typ, &o.name, &o.tbl, &o.sql); err != nil {
		return nil, err
	}
	for _, o := range objs {
		switch o.typ {
		case "table":
			t := &schemadiff.Table{Name: o.name, Create: o.sql}
			var cname, ctype string
			var notnull, pk, hidden int
			var dflt sql.NullString
			if err := each(ctx, d.pool, `select name, type, "notnull", dflt_value, pk, hidden from pragma_table_xinfo(?) order by cid`, []any{o.name},
				func() error {
					t.Columns = append(t.Columns, schemadiff.Column{Name: cname, Type: ctype, Nullable: notnull == 0, Default: dflt.String,
						Def: fmt.Sprintf("%s|%d|%s|%d|%d", ctype, notnull, dflt.String, pk, hidden)})
					return nil
				}, &cname, &ctype, &notnull, &dflt, &pk, &hidden); err != nil {
				return nil, err
			}
			tables[o.name] = t
			s.Tables = append(s.Tables, t)
		case "index", "trigger":
			if t := tables[o.tbl]; t != nil {
				p := schemadiff.Part{Name: o.name, Kind: "i", Def: o.sql}
				if o.typ == "trigger" {
					p.Kind = "t"
					t.Triggers = append(t.Triggers, p)
				} else {
					t.Indexes = append(t.Indexes, p)
				}
			}
		case "view":
			s.Views = append(s.Views, &schemadiff.View{Name: o.name, Def: o.sql, Create: o.sql})
		}
	}
	return s, nil
}
