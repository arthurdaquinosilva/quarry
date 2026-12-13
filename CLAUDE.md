# quarry

A terminal UI for SQL databases (PostgreSQL, MySQL, SQLite), sibling of pulse, harbor and grove (../pulse,
../harbor, ../grove), built on tuikit (../tuikit). It must look and behave like them: follow tuikit's DESIGN.md, and
put shared UI changes in tuikit, not here.

## Goal

Everything data and database engineers use DataGrip or DBeaver for, in the terminal, and like pulse it explains what
it shows. Agreed 2026-12-12; build it in stages, each released on its own:

1. **Core:** connections (TLS, SSH tunnels, keychain, per-environment colours with a warning before writing to
   production), a schema browser, an editor with schema-aware completion (joins on foreign keys, aliases), several
   query tabs, run the statement under the cursor, and a result grid that streams rows (sort, filter, frozen
   columns), never loading a whole result into memory.
2. **pulse's DNA:** a plan viewer for EXPLAIN ANALYZE as a tree of cards (time per step, estimate vs actual rows,
   why a sequential scan was chosen), and an Activity view: live sessions, running queries, locks and who blocks
   whom, table and index sizes, cancel a query.
3. **Power tools:** edit cells (queued, applied as one transaction), import and export (CSV, JSON, Parquet, SQL),
   schema diff with a generated migration, ER diagrams, history and saved queries.

Learn topics along the way: pages and B-trees, MVCC, isolation levels, how the planner estimates rows, locks,
vacuum, replication.

## Relation to :sql

`../sql-term` is the user's earlier TypeScript REPL client (`:sql`): vim mode, aliases, ERD, AI explanation.
quarry is a separate, full-screen tool; :sql stays as the quick REPL. Port its ideas, not its code. Its NOTES.md
lists lessons that apply here:

- Never let a password reach the screen, history, logs or error messages (`conn.Parse` drops it; keep it that way,
  `TestPasswordNeverShown` checks).
- Confirm before DROP, TRUNCATE, and DELETE or UPDATE without WHERE; offer a read-only mode.
- Cancel long queries (`pg_cancel_backend`, `KILL QUERY`), stream big results, reconnect on a dropped connection.
- No silent failures (keychain unavailable, TLS refused): say why, as pulse's `doctor` does.

## Working here

- Pure-Go drivers keep the binary static: pgx, go-sql-driver/mysql, modernc.org/sqlite.
- Test against real databases (Postgres and MySQL in Docker via colima, SQLite in-process), not only fakes. A made-up
  demo database drives screenshots and `--demo`.
- Data from a database (values, names, comments) is hostile text: strip control characters before drawing it, and
  fuzz anything that parses.
- `make check` before committing; `make frames` to look at every view as text; `make fuzz` for the parsers.
- Every view must fill every size in every theme (`frametest`), and mono must stay readable.
- quarry and tuikit are public: commit as the GitHub noreply address (set in each repo's git config), never a
  personal email.
