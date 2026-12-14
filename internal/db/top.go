package db

import (
	"context"
	"database/sql"
	"strings"

	"github.com/arthurdaquinosilva/quarry/internal/sqltext"
)

// TopQuery is a statement, its literals taken out, and what all its runs
// cost since the statistics were last reset.
type TopQuery struct {
	Query    string
	Calls    int64
	Total    float64 // milliseconds, all runs
	Mean     float64 // milliseconds a run
	Rows     int64   // returned or changed
	Examined int64   // rows read to get them (MySQL); -1 when not known
	HitPct   float64 // pages found in memory, 0–100 (PostgreSQL); -1 when not known
}

// TopQueries lists this database's statements by the time they took in
// all: where tuning pays most. note says why there are none, when the
// server keeps no such statistics or they are off.
func (d *DB) TopQueries(ctx context.Context) (out []TopQuery, note string, err error) {
	switch d.Dialect {
	case sqltext.Postgres:
		return d.pgTop(ctx)
	case sqltext.MySQL:
		return d.myTop(ctx)
	}
	return nil, "SQLite keeps no statistics of the statements run: there is no server to keep them.", nil
}

func (d *DB) pgTop(ctx context.Context) ([]TopQuery, string, error) {
	schema, err := d.pgStatSchema(ctx)
	if err != nil {
		return nil, "", err
	}
	if schema == "" {
		return nil, "pg_stat_statements is not installed in this database. It must be in shared_preload_libraries " +
			"(postgresql.conf, then a restart), then CREATE EXTENSION pg_stat_statements; here. Managed services " +
			"(RDS, Cloud SQL, Azure) load it already: only the CREATE EXTENSION is needed.", nil
	}
	q := func(total, mean string) string {
		return `SELECT query, calls, ` + total + `, ` + mean + `, rows,
			CASE WHEN shared_blks_hit + shared_blks_read > 0
				THEN 100.0 * shared_blks_hit / (shared_blks_hit + shared_blks_read) ELSE -1 END
			FROM ` + QuoteIdent(d.Dialect, schema) + `.pg_stat_statements
			WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
			ORDER BY 3 DESC LIMIT 100`
	}
	rows, err := d.pool.QueryContext(ctx, q("total_exec_time", "mean_exec_time"))
	if err != nil && containsFold(err.Error(), "42703") { // before PostgreSQL 13 the columns had other names
		rows, err = d.pool.QueryContext(ctx, q("total_time", "mean_time"))
	}
	if err != nil {
		if isMissingLibrary(err) {
			return nil, "pg_stat_statements is installed but not loaded: add it to shared_preload_libraries and restart the server.", nil
		}
		return nil, "", d.scrub(err)
	}
	defer rows.Close()
	var out []TopQuery
	for rows.Next() {
		t := TopQuery{Examined: -1}
		var query sql.NullString
		if err := rows.Scan(&query, &t.Calls, &t.Total, &t.Mean, &t.Rows, &t.HitPct); err != nil {
			return nil, "", d.scrub(err)
		}
		t.Query = query.String
		if !query.Valid {
			t.Query = "(the text is hidden: it belongs to another user)"
		}
		out = append(out, t)
	}
	return out, "", d.scrub(rows.Err())
}

// isMissingLibrary is PostgreSQL saying pg_stat_statements must be
// loaded via shared_preload_libraries.
func isMissingLibrary(err error) bool {
	return err != nil && (containsFold(err.Error(), "shared_preload_libraries") || containsFold(err.Error(), "55000"))
}

func (d *DB) myTop(ctx context.Context) ([]TopQuery, string, error) {
	rows, err := d.pool.QueryContext(ctx, `SELECT DIGEST_TEXT, COUNT_STAR, SUM_TIMER_WAIT / 1e9, AVG_TIMER_WAIT / 1e9,
		SUM_ROWS_SENT + SUM_ROWS_AFFECTED, SUM_ROWS_EXAMINED
		FROM performance_schema.events_statements_summary_by_digest
		WHERE SCHEMA_NAME = DATABASE() AND DIGEST_TEXT IS NOT NULL
		ORDER BY SUM_TIMER_WAIT DESC LIMIT 100`)
	if err != nil {
		return nil, "performance_schema cannot be read (" + d.scrub(err).Error() + "): it must be on (performance_schema = ON, the default) and the user needs SELECT on it.", nil
	}
	defer rows.Close()
	var out []TopQuery
	for rows.Next() {
		t := TopQuery{HitPct: -1}
		if err := rows.Scan(&t.Query, &t.Calls, &t.Total, &t.Mean, &t.Rows, &t.Examined); err != nil {
			return nil, "", d.scrub(err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, "", d.scrub(err)
	}
	if len(out) == 0 {
		return nil, "performance_schema has no statements for this database yet.", nil
	}
	return out, "", nil
}

// ResetTopQueries starts the statistics again, to measure from now.
func (d *DB) ResetTopQueries(ctx context.Context) error {
	var err error
	switch d.Dialect {
	case sqltext.Postgres:
		var schema string
		if schema, err = d.pgStatSchema(ctx); err == nil && schema != "" {
			_, err = d.pool.ExecContext(ctx, "SELECT "+QuoteIdent(d.Dialect, schema)+".pg_stat_statements_reset()")
		}
	case sqltext.MySQL:
		_, err = d.pool.ExecContext(ctx, "TRUNCATE TABLE performance_schema.events_statements_summary_by_digest")
	}
	return d.scrub(err)
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// pgStatSchema is the schema pg_stat_statements was installed in, which
// the connection's search_path may not hold; "" when it is not installed.
func (d *DB) pgStatSchema(ctx context.Context) (string, error) {
	var schema string
	err := d.pool.QueryRowContext(ctx, `SELECT n.nspname FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
		WHERE e.extname = 'pg_stat_statements'`).Scan(&schema)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return schema, d.scrub(err)
}
