# Changelog

All notable changes to quarry. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and
versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.1.0] - 2026-12-12

### Added
- Run a whole script (`alt+r` or `f6`): statement by statement in the tab's session, with progress, stopping at the
  first error (marked in the editor) or on `ctrl+c`. It asks once when any statement destroys data or writes to
  production, and a read-only connection refuses a script that writes.
- Saved connections in `~/.config/quarry/connections.toml`, listed when quarry starts without one (`ctrl+o` brings
  the list back; `a` adds one, `e` edits the file). Each has an environment: production shows in red in the header and
  asks before every write.
- Passwords in the system keychain (macOS Keychain, Secret Service, Windows Credential Manager): asked once, masked,
  and asked again when refused. A missing keychain is said, and quarry asks instead. A connection file that holds a
  password is refused.
- SSH tunnels through a bastion (`ssh = "user@host"` or `--ssh`), with ssh-agent, the usual keys and
  `~/.ssh/config`; an unknown or changed host key is refused, with its fingerprint.
- A dropped connection opens a new session and says that the open transaction was lost.
- `quarry doctor <connection>` checks each step of connecting (the tunnel, the address, the port, the password, the
  login, TLS, the catalog) and says which one fails and what to do.
- `--env` sets a command-line connection's environment.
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

[Unreleased]: https://github.com/arthurdaquinosilva/quarry/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/arthurdaquinosilva/quarry/releases/tag/v0.1.0
