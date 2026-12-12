package db

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// Backend is one session on the server: a client's connection, or a
// server process such as an autovacuum worker.
type Backend struct {
	ID       int64
	User     string
	Database string
	App      string        // application_name
	Client   string        // address, or "local"
	Kind     string        // "client backend", "autovacuum worker", …; "" for clients on MySQL
	State    string        // active, idle, idle in transaction, …
	WaitType string        // Lock, LWLock, IO, Client, …
	Wait     string        // the event within the type: relation, DataFileRead, ClientRead
	Xact     time.Duration // how long its transaction has been open; -1 when none
	Query    time.Duration // how long the current (or last) statement has run; -1 when none
	Since    time.Duration // how long it has been in this state; -1 when not known
	Text     string        // the statement, as the server reports it
	Blocked  []int64       // the sessions it waits for
	Self     bool          // the connection that asked
}

// Active reports whether the backend is running a statement now.
func (b Backend) Active() bool { return b.State == "active" }

// Sessions lists the server's sessions. Without all, it leaves out the
// server's own background processes, except autovacuum. note says what
// could not be read, such as lock waits without the rights to see them.
func (d *DB) Sessions(ctx context.Context, all bool) (out []Backend, note string, err error) {
	switch d.Dialect {
	case sqltext.Postgres:
		out, err = d.pgSessions(ctx, all)
	case sqltext.MySQL:
		out, note, err = d.mysqlSessions(ctx, all)
	default:
		return nil, "", errors.New("SQLite runs inside quarry: there is no server, and no other sessions to see")
	}
	return out, note, d.scrub(err)
}

func secs(f *float64) time.Duration {
	if f == nil {
		return -1
	}
	return time.Duration(*f * float64(time.Second))
}

func (d *DB) pgSessions(ctx context.Context, all bool) ([]Backend, error) {
	q := `select pid, coalesce(usename, ''), coalesce(datname, ''), coalesce(application_name, ''),
		coalesce(host(client_addr), case when client_port = -1 then 'local' else '' end),
		coalesce(backend_type, ''), coalesce(state, ''), coalesce(wait_event_type, ''), coalesce(wait_event, ''),
		extract(epoch from now() - xact_start)::float8, extract(epoch from now() - query_start)::float8,
		extract(epoch from now() - state_change)::float8,
		coalesce(query, ''), pg_blocking_pids(pid)::text, pid = pg_backend_pid()
		from pg_stat_activity`
	if !all {
		q += ` where backend_type in ('client backend', 'autovacuum worker', 'parallel worker') or backend_type is null`
	}
	rows, err := d.pool.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Backend
	for rows.Next() {
		var b Backend
		var xact, query, since *float64
		var blocked string
		if err := rows.Scan(&b.ID, &b.User, &b.Database, &b.App, &b.Client, &b.Kind, &b.State, &b.WaitType, &b.Wait,
			&xact, &query, &since, &b.Text, &blocked, &b.Self); err != nil {
			return nil, err
		}
		b.Xact, b.Query, b.Since = secs(xact), secs(query), secs(since)
		for _, f := range strings.FieldsFunc(blocked, func(r rune) bool { return r == '{' || r == '}' || r == ',' }) {
			if id, err := strconv.ParseInt(f, 10, 64); err == nil {
				b.Blocked = append(b.Blocked, id)
			}
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (d *DB) mysqlSessions(ctx context.Context, all bool) ([]Backend, string, error) {
	rows, err := d.pool.QueryContext(ctx, `select id, coalesce(user, ''), coalesce(host, ''), coalesce(db, ''),
		coalesce(command, ''), coalesce(time, 0), coalesce(state, ''), coalesce(info, ''), id = connection_id()
		from information_schema.processlist`)
	if err != nil {
		return nil, "", err
	}
	var out []Backend
	for rows.Next() {
		var b Backend
		var cmd, state string
		var t int64
		if err := rows.Scan(&b.ID, &b.User, &b.Client, &b.Database, &cmd, &t, &state, &b.Text, &b.Self); err != nil {
			rows.Close()
			return nil, "", err
		}
		if !all && (cmd == "Daemon" || cmd == "Binlog Dump" || b.User == "system user" || b.User == "event_scheduler") {
			continue
		}
		b.Xact, b.Query, b.Since = -1, -1, time.Duration(t)*time.Second
		switch cmd {
		case "Sleep":
			b.State = "idle"
		case "Query", "Execute":
			b.State, b.Query = "active", b.Since
		default:
			b.State = strings.ToLower(cmd)
		}
		if state != "" {
			b.WaitType, b.Wait = "State", state
			if strings.Contains(state, "lock") {
				b.WaitType = "Lock"
			}
		}
		out = append(out, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	byID := map[int64]*Backend{}
	for i := range out {
		byID[out[i].ID] = &out[i]
	}
	var notes []string
	// Open InnoDB transactions, and their age.
	if tr, err := d.pool.QueryContext(ctx, `select trx_mysql_thread_id, timestampdiff(microsecond, trx_started, now()) / 1e6
		from information_schema.innodb_trx`); err == nil {
		for tr.Next() {
			var id int64
			var age float64
			if tr.Scan(&id, &age) == nil {
				if b := byID[id]; b != nil {
					b.Xact = time.Duration(age * float64(time.Second))
					if b.State == "idle" {
						b.State = "idle in transaction"
					}
				}
			}
		}
		tr.Close()
	} else {
		notes = append(notes, "open transactions need the PROCESS privilege")
	}
	// Row lock waits: who waits for whom.
	if lw, err := d.pool.QueryContext(ctx, `select r.processlist_id, b.processlist_id
		from performance_schema.data_lock_waits w
		join performance_schema.threads r on r.thread_id = w.requesting_thread_id
		join performance_schema.threads b on b.thread_id = w.blocking_thread_id`); err == nil {
		for lw.Next() {
			var waiter, holder int64
			if lw.Scan(&waiter, &holder) == nil {
				if b := byID[waiter]; b != nil && !contains(b.Blocked, holder) {
					b.Blocked = append(b.Blocked, holder)
				}
			}
		}
		lw.Close()
	} else {
		notes = append(notes, "who blocks whom needs performance_schema (MySQL 8.0) and the rights to read it")
	}
	return out, strings.Join(notes, "; "), nil
}

func contains(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// Signal cancels the statement session id is running, or, with
// terminate, ends the session: pg_cancel_backend or pg_terminate_backend
// in PostgreSQL, KILL QUERY or KILL in MySQL.
func (d *DB) Signal(ctx context.Context, id int64, terminate bool) error {
	switch d.Dialect {
	case sqltext.Postgres:
		fn := "pg_cancel_backend"
		if terminate {
			fn = "pg_terminate_backend"
		}
		var ok bool
		if err := d.pool.QueryRowContext(ctx, "select "+fn+"($1)", id).Scan(&ok); err != nil {
			return d.scrub(err)
		}
		if !ok {
			return fmt.Errorf("session %d is gone, or is not yours to signal", id)
		}
		return nil
	case sqltext.MySQL:
		q := fmt.Sprintf("kill query %d", id)
		if terminate {
			q = fmt.Sprintf("kill %d", id)
		}
		_, err := d.pool.ExecContext(ctx, q)
		return d.scrub(err)
	}
	return errors.New("SQLite has no other sessions to signal")
}

// RelSize is a table's size on disk, with its indexes, and how much of it
// is dead rows waiting for VACUUM.
type RelSize struct {
	Schema, Name string
	Kind         string // table, materialized view, partitioned table
	Table        int64  // bytes: the table's own pages (and TOAST)
	Indexes      int64  // bytes: all its indexes
	Free         int64  // bytes allocated but unused (MySQL's data_free); -1 when not known
	Rows         float64
	Dead         int64         // rows deleted or updated but not yet vacuumed; -1 when not known
	Vacuumed     time.Duration // since the last vacuum, by hand or autovacuum; -1 never or not known
	Analyzed     time.Duration // since statistics were last gathered; -1 never or not known
}

// Total is the table and its indexes.
func (r RelSize) Total() int64 { return r.Table + r.Indexes }

// Sizes lists the biggest tables, biggest first.
func (d *DB) Sizes(ctx context.Context) ([]RelSize, error) {
	var out []RelSize
	var err error
	switch d.Dialect {
	case sqltext.Postgres:
		out, err = d.pgSizes(ctx)
	case sqltext.MySQL:
		out, err = d.mysqlSizes(ctx)
	default:
		out, err = d.sqliteSizes(ctx)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Total() > out[j].Total() })
	return out, d.scrub(err)
}

func (d *DB) pgSizes(ctx context.Context) ([]RelSize, error) {
	rows, err := d.pool.QueryContext(ctx, `select n.nspname, c.relname,
		case c.relkind when 'm' then 'materialized view' when 'p' then 'partitioned table' else 'table' end,
		pg_table_size(c.oid), pg_indexes_size(c.oid),
		case when c.reltuples < 0 then coalesce(s.n_live_tup, -1) else c.reltuples end::float8,
		coalesce(s.n_dead_tup, -1),
		extract(epoch from now() - greatest(s.last_vacuum, s.last_autovacuum))::float8,
		extract(epoch from now() - greatest(s.last_analyze, s.last_autoanalyze))::float8
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_stat_all_tables s on s.relid = c.oid
		where c.relkind in ('r', 'm', 'p') and n.nspname not in ('pg_catalog', 'information_schema')
			and n.nspname not like 'pg_toast%'
		order by pg_total_relation_size(c.oid) desc limit 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RelSize
	for rows.Next() {
		r := RelSize{Free: -1}
		var vac, an *float64
		if err := rows.Scan(&r.Schema, &r.Name, &r.Kind, &r.Table, &r.Indexes, &r.Rows, &r.Dead, &vac, &an); err != nil {
			return nil, err
		}
		r.Vacuumed, r.Analyzed = secs(vac), secs(an)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) mysqlSizes(ctx context.Context) ([]RelSize, error) {
	rows, err := d.pool.QueryContext(ctx, `select table_schema, table_name, coalesce(data_length, 0),
		coalesce(index_length, 0), coalesce(data_free, 0), coalesce(table_rows, 0)
		from information_schema.tables
		where table_type = 'BASE TABLE'
			and table_schema not in ('mysql', 'sys', 'performance_schema', 'information_schema')
		order by coalesce(data_length, 0) + coalesce(index_length, 0) desc limit 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RelSize
	for rows.Next() {
		r := RelSize{Kind: "table", Dead: -1, Vacuumed: -1, Analyzed: -1}
		if err := rows.Scan(&r.Schema, &r.Name, &r.Table, &r.Indexes, &r.Free, &r.Rows); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// sqliteSizes reads each B-tree's pages from dbstat, and gives each
// index's to its table.
func (d *DB) sqliteSizes(ctx context.Context) ([]RelSize, error) {
	owner := map[string]string{}
	kinds := map[string]string{}
	rows, err := d.pool.QueryContext(ctx, "select type, name, tbl_name from sqlite_schema where type in ('table', 'index')")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var typ, name, tbl string
		if rows.Scan(&typ, &name, &tbl) == nil {
			owner[name], kinds[name] = tbl, typ
		}
	}
	rows.Close()
	rows, err = d.pool.QueryContext(ctx, "select name, sum(pgsize) from dbstat group by name")
	if err != nil {
		return nil, fmt.Errorf("sizes need SQLite's dbstat table: %v", err)
	}
	defer rows.Close()
	by := map[string]*RelSize{}
	var names []string
	for rows.Next() {
		var name string
		var size int64
		if err := rows.Scan(&name, &size); err != nil {
			return nil, err
		}
		tbl := owner[name]
		if tbl == "" {
			tbl = name // sqlite_schema itself, or an autoindex's table
			if strings.HasPrefix(name, "sqlite_autoindex_") {
				tbl = strings.TrimPrefix(name, "sqlite_autoindex_")
				if i := strings.LastIndex(tbl, "_"); i > 0 {
					tbl = tbl[:i]
				}
			}
		}
		r := by[tbl]
		if r == nil {
			r = &RelSize{Schema: "main", Name: tbl, Kind: "table", Free: -1, Rows: -1, Dead: -1, Vacuumed: -1, Analyzed: -1}
			by[tbl] = r
			names = append(names, tbl)
		}
		if kinds[name] == "table" || name == tbl {
			r.Table += size
		} else {
			r.Indexes += size
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Row counts as ANALYZE left them: the first number of each index's
	// statistics is the table's rows.
	if st, err := d.pool.QueryContext(ctx, `select tbl, max(cast(substr(stat, 1, instr(stat || ' ', ' ') - 1) as integer))
		from sqlite_stat1 group by tbl`); err == nil {
		for st.Next() {
			var tbl string
			var n int64
			if st.Scan(&tbl, &n) == nil && by[tbl] != nil {
				by[tbl].Rows = float64(n)
			}
		}
		st.Close()
	}
	var out []RelSize
	for _, n := range names {
		if strings.HasPrefix(n, "sqlite_") { // SQLite's own: the schema, statistics
			continue
		}
		out = append(out, *by[n])
	}
	return out, nil
}
