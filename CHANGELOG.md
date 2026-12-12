# Changelog

All notable changes to quarry. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and
versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added
- Connect to PostgreSQL, MySQL and SQLite with pure-Go drivers. Passwords come from `PGPASSWORD`, `~/.pgpass` or
  `MYSQL_PWD`, never reach the interface, and are scrubbed from errors. `--read-only` refuses writes and asks the
  server to refuse them too.
- Query: an editor with SQL highlighting that marks the statement under the cursor; `ctrl+r` runs it, `ctrl+c`
  cancels it through a second connection, and the session survives. Each tab is its own session.
- Completion from the catalog, with whole join clauses along foreign keys.
- A result grid that streams rows as it scrolls and spills big results to a temporary file; server-side sort and
  filter, frozen columns, a value in full, copy. `ctrl+c` on a paused result stops it and keeps the rows that came.
- Confirmation before DROP, TRUNCATE, and DELETE or UPDATE without WHERE.
- Schema: tables and views with size, estimated rows, columns, indexes, foreign keys both ways, and DDL.
- Learn: pages, B-trees, streaming, estimates, foreign keys, sessions, NULL, and terminal escapes in data.
- `--demo`: a made-up shop database.
