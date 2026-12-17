# Changelog

All notable changes to quarry. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and
versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.12.0] - 2026-12-17

### Added
- `m` in a check measures the statement: it runs several times, with the value written and with the most common and the
  rarest values its table holds, and shows how long a call takes, the rows read, whether the plan changes with the
  value, and how many calls a second a core can answer. Only statements that read are run, in a read-only transaction
  that is rolled back, each stopped after 10 seconds; ones that lock rows or call a function that may do more than read
  are refused, and production asks first.
- `quarry check --measure` does the same for SQL files, and `--max-time 50ms` fails when a call usually takes longer.
- A Learn topic on why one value can be a hundred times slower than another.

### Fixed
- PostgreSQL's schema is read again when another session drops a table at that moment, instead of failing with "could
  not open relation".

## [0.11.1] - 2026-12-17

### Fixed
- `connections.toml` refuses a connection whose name is only spaces or tabs, and keeps a tab inside a name when it is
  written back.

## [0.11.0] - 2026-12-17

### Added
- In a terminal, `quarry check` draws its results as the app does: a table of each file's statements, and a card for
  each one that is risky or could not be checked. `--theme` and `--cards` style them. Piped output and CI logs stay
  plain text; `--format cards` or `--format text` asks for one or the other.

## [0.10.1] - 2026-12-17

### Fixed
- `[` and `]` keep switching tabs when pressed again: the tab they opened could have its editor in focus, and typed
  them there. It now takes the focus of the tab left.
- With vi keys, `[` and `]` switch tabs in normal mode, after one `esc`, and so do vim's own `gt` and `gT`.

## [0.10.0] - 2026-12-17

### Added
- `quarry check connection files...` gives every statement of SQL files the Check view's verdict, without running any,
  on a read-only connection. It exits 1 when one is risky (`--fail-on bad` for only the worst) and 2 when something
  could not be checked, so a wrong path or a broken query never passes. Placeholders take a typical value from
  `--param name=value` or a `-- quarry: param name = value` comment; `-- quarry: allow reason` accepts a risk. Output
  is text, JSON, or GitHub Actions notes on the pull request's lines.

### Changed
- A check on an empty table says so, instead of counting 0 rows, and trusts an index that fits whatever share of a
  handful of rows matches.

### Fixed
- On a read-only MySQL connection, the check and the Plan view can plan a statement that writes, which the server
  refused. It is planned in a transaction that is rolled back, and the session stays read-only.
- MySQL stops planning at a unique key no row has. The check now calls that a fine lookup when it is the only table,
  and otherwise says to try a value that exists.

## [0.9.2] - 2026-12-17

### Fixed
- `ctrl+n` goes to the next query tab, round to the first after the last, and `[` and `]` to the previous and next
  once out of the editor (`esc`): the keys there were, `alt+[` and `alt+]`, cannot be typed on every keyboard. In the
  editor `ctrl+n` was another down arrow.

## [0.9.1] - 2026-12-17

### Fixed
- `ctrl+f` checks the statement under the cursor: `f9` and `alt+c`, which still do, cannot be typed on every keyboard.
  In the editor it was another right arrow, and with vi keys a page down, which `pgdn` still is.

## [0.9.0] - 2026-12-17

### Added
- Check a statement before it runs: `f9` (or `alt+c`) in the editor, `c` in the Plan view. Without running it, quarry
  says whether it looks good, risky or bad: what it reads to answer, whether that stays flat or grows with the data,
  why no index serves a condition and which one would, sorts and OFFSETs that read rows to throw them away, results
  without a LIMIT, joins without a condition. For a write: what it locks, the foreign keys it sets off (one without an
  index reads its whole table for every row deleted, which no plan shows), the indexes and triggers each row costs.
  On PostgreSQL it also plans the statement with sequential scans discouraged, so a small development database still
  shows which index is missing. `f` opens the suggested SQL in a tab, `x` runs a read for real times.

### Fixed
- `WITH x AS (DELETE … RETURNING *) SELECT …` was taken for a read: `ctrl+x` ran it as EXPLAIN ANALYZE, which carried
  out the delete, and `ctrl+r` did not ask about a missing WHERE. INSERT, UPDATE, DELETE and MERGE inside a WITH now
  count as writes everywhere.
- The plan of a MySQL UPDATE or DELETE of one table was only `<not executable by iterator executor>`; it now names the
  table and how it is read.

## [0.8.0] - 2026-12-16

### Added
- `--cards filled` draws each card on a background barely off the terminal's, instead of a border, as in the sibling
  tools. Bordered stays the default.

## [0.7.0] - 2026-12-14

### Added
- Schema map: `m` in the Schema view shows every table of the schema in columns, each to the right of the tables it
  references (a reference that closes a cycle is left out). The selected table's references and the tables
  referencing it are marked, a card lists them, and `enter` opens its relations.
- Schema diff compares sequences (their settings, not where they have got to), functions and procedures, and
  triggers, on PostgreSQL and MySQL. Sequences and functions are created before the tables that use them, with
  PostgreSQL's body checks off so a function may read a table made later; triggers come once their tables and
  functions exist. What an extension or an identity column owns is left out.
- A Homebrew tap: `brew install arthurdaquinosilva/quarry/quarry`, with the man page. `make tap` points it at a new
  release.

### Fixed
- Schema diff: a serial column copied to another schema kept drawing on the first schema's sequence
  (`nextval('dev.t_id_seq'::regclass)`); the name in a regclass cast now moves with the schema.
- Plurals of "index" and words ending in s, x or ch ("4 indexs").

## [0.6.0] - 2026-12-14

### Added
- Vi keys in the editor: `ctrl+v` turns them on and off, and quarry remembers it in `settings.toml`. Normal, insert,
  visual and visual-line modes; counts; `d c y > < gu gU g~` with motions (`w b e W B E 0 ^ $ gg G { } % f t F T ;
  ,`) and text objects (`iw aw i" a" i' i( a( i[ i{ ip`); `x X s S r J p P ~ D C Y o O`; `/ ? n N * #`; `.` repeats
  the last change. A whole insert undoes as one step. The editor card shows the mode. `ctrl+r` still runs the
  statement under the cursor, so redo is `ctrl+y`.
- Write preview: `ctrl+r` on an UPDATE, DELETE or INSERT runs it first in a transaction that is rolled back, and
  shows what it would do: the rows it writes; on PostgreSQL, the rows written in other tables through cascades and
  triggers; a sample of the rows, an UPDATE's as old → new; the locks it takes. `enter` runs it, `esc` drops it.
  A write that fails, a foreign key refusing a delete, fails in the preview and writes nothing. On by default
  (`preview_writes` in `settings.toml`).
- Transactions: the editor card shows when the tab has a transaction open (or failed), `C` commits and `R` rolls
  back from the result, and quarry asks before closing a tab or quitting with one open. `T` turns on manual commit:
  a transaction begins before the first write, so nothing is kept until `C`.
- SQL formatting: `ctrl+q` (or `f8`) lays out the statement under the cursor, a clause a line, conditions under
  WHERE, subqueries indented, keywords in upper case. Only spacing and the case of keywords change, which a fuzz
  test holds it to; `ctrl+z` undoes it.
- Query parameters: a statement with `:name`, `$1` (PostgreSQL) or `?` (MySQL, SQLite) asks for each value before it
  runs or is explained, offering the one last typed. Text is quoted, so a value cannot add to the statement.
- Tabs come back: each connection's query tabs and cursors are kept when quarry quits or switches connection, and
  put back when it opens again (`restore_tabs`). Strings are masked in a statement that may carry a secret.
- A crash writes what happened to `~/.local/state/quarry/crash-*.txt`, keeps the tabs, and says where the report is;
  the terminal is put back as it was.
- Completion of values: in a string after `=`, `<>` or `IN (`, the column's values are offered: PostgreSQL's enum
  labels in their order, else the most common values from its statistics, else the most common among the rows,
  counted in at most a second. Each column is read once.
- Column profile: `p` on a result's column reads the whole result again, in a read-only transaction, and shows its
  nulls, distinct values (and whether it could be a key), range, text lengths and most common values as bars.
- Top queries: `t` in Activity lists this database's statements by the time they took in all, from
  `pg_stat_statements` or MySQL's `performance_schema`: calls, mean, rows, pages in memory, and rows read for each
  row returned. `e` opens one in a tab; `X` resets the statistics. When the extension is missing it says how to
  add it.
- Command palette: `ctrl+p`, then words of what to do; it shows each command's own key too.
- The plan's index advice names the columns, equality before range: `CREATE INDEX ON orders (status, total);`, and
  gives up on an OR, which one index does not serve. Explaining the same statement again compares the two runs:
  "Last time 30.2 ms, now 7.31 ms: 4.1× faster. orders: Seq Scan → Bitmap Heap Scan."
- Closing the terminal window (SIGHUP) or a kill (SIGTERM) ends quarry as `q` does, so the tabs are kept.
- `settings.toml` beside `connections.toml`, for quarry's own preferences.

### Fixed
- Reading the PostgreSQL catalog failed ("converting NULL to int64") when a table was dropped while it ran.
- Characters that arrived together, as a paste without bracketed paste sends them, were read as one key when they
  spelled a key's name: pasting `delete from …` lost the word `delete`, and `end` jumped to the line's end. In the
  editor they are now text; elsewhere, single keys.
- A password that could not be saved because the macOS keychain is locked, which it stays inside tmux or ssh where
  it cannot ask to be unlocked, said only "exit status 36". It now says so and what to run (`security
  unlock-keychain`), and `quarry doctor` finds it before connecting.

## [0.5.0] - 2026-12-14

### Added
- Schema diff compares PostgreSQL's enum types: a new type is created before the columns that use it, new values
  are added in place, and a type whose values were removed or reordered is made again with every column of it
  converted.
- Schema diff compares identity and generated columns. A column that becomes an identity gets its sequence set past
  the largest value already there, so new rows do not collide.
- Renames: where a dropped column or table and an added one look alike, the diff says so, and `r` makes the pair a
  rename, which keeps the data. A constraint or index that differs only by its name is renamed, not rebuilt.
- `ctrl+x` explains, `ctrl+g` runs the whole script, `ctrl+l` opens the history and `ctrl+s` saves the query:
  macOS terminals send the alt keys only when Option is set to act as Meta. The alt and function keys still work.
- `make playground` loads a made-up shop into the test PostgreSQL, with an older copy of its schema to compare.

### Fixed
- Schema diff on PostgreSQL read names relative to the connection's search path, so a schema on the path and one
  off it never matched, and a view created from one could read the other's tables. It now reads every name with
  its schema.
- Changing a column's type kept a default of the old type, which PostgreSQL refuses: the default comes off first
  and goes back on after.
- The lexer read `::schema.type` as a `:schema` parameter.

## [0.4.1] - 2026-12-13

### Changed
- quarry and tuikit are public: `go install github.com/arthurdaquinosilva/quarry/cmd/quarry@latest` works, and
  building needs no access to anything private.

### Fixed
- SQLite: connecting no longer reads the whole file. Table sizes come from dbstat, which reads every page; they are
  now read after connecting and fill in when ready. The Activity view reads them once per visit (`r` again) rather
  than every two seconds.
- Reading a large catalog has its own two minutes, rather than sharing the 30 seconds given to connecting.
- Saving a query under a name differing only in case replaced it on macOS but kept both on Linux; it replaces on
  both now, and writes to a temporary file first.
- `quarry --version` says the version when installed with `go install`, not "dev".

## [0.4.0] - 2026-12-12

### Added
- Relations: `r` in the Schema view draws the table between the tables it references and those that reference it,
  a line from each foreign key's column to the column it meets; `enter` walks to a neighbour and `esc` back. `x`
  writes the schema's diagram as Mermaid (`.md`, `.mmd`) or Graphviz DOT (`.dot`), names escaped for each.
- Schema diff: `=` in the Schema view compares the open connection's schema with another saved connection's, and
  lists the differences: tables, columns (type, default, NULL, comment), primary keys, unique and check constraints,
  foreign keys, indexes (partial and expression ones too) and views. Each says what running it does, and those that
  destroy data are marked. `s` swaps which side becomes like the other; `w` writes the migration to a file; `e` opens
  it in the editor to read and run as a script. The migration is ordered so that it runs: views dropped before the
  tables they read change and created after, foreign keys added once every table exists. PostgreSQL and SQLite run
  it in one transaction; for MySQL, which commits each table change, the header says so. SQLite tables that change
  are rebuilt as its manual describes. A rename shows as a drop and an add; types, functions, sequences and grants
  are not compared.
- Learn: replication, the write-ahead and binary logs, synchronous or not, lag, and the slot that fills a disk.

## [0.3.0] - 2026-12-12

### Added
- History: every statement run, alone or in a script, is kept in `$XDG_STATE_HOME/quarry/history.jsonl` (when, on
  which connection, how long, rows changed or the error), readable only by you and trimmed as it grows. A statement
  that may carry a secret (a PASSWORD, IDENTIFIED BY, a URL with a password, a token or key) has its strings masked
  before it is written. `alt+h` lists saved queries and history, newest first: type to narrow it, `enter` puts the
  statement in the editor.
- Saved queries: `alt+s` saves the statement under the cursor by name, as a `.sql` file in
  `$XDG_CONFIG_HOME/quarry/queries` that you can edit or keep in git; `ctrl+d` in the list deletes one.
- Export: `x` in the result grid writes the rows, sorted and filtered as shown, and `x` in the schema browser writes
  a whole table, to `.csv`, `.tsv`, `.json`, `.jsonl`, `.sql` (INSERTs), `.md` or `.parquet`. The statement runs
  again on a connection of its own so every value is written whole, never the grid's shortened text; rows stream
  to the file, and a stopped or failed export leaves no half-written file.
- Import: `i` in the schema browser reads a `.csv`, `.tsv`, `.json`, `.jsonl` or `.parquet` file into the table, its
  columns matched by name, all rows in one transaction: either the whole file is in, or none of it, and an error
  says which line failed. Refused on read-only connections; production asks first.
- Editing: in the result of a SELECT from one table with a primary key, `c` changes a value, `N` sets it to NULL and
  `D` deletes the row. Changes are queued and shown in the grid (bold and underlined, deleted rows struck through,
  so mono shows them too); `u` undoes the last, `U` discards them all. `w` shows them as SQL and applies them in one
  transaction. Each row is found by its primary key, read again and locked (`FOR UPDATE`), and each value changed
  must still be what you saw: if someone changed it meanwhile, nothing is applied and the card says what it is now.
  Running the tab again, closing it or quitting asks before dropping changes not applied. Refused on read-only
  connections; production asks first.
- Learn: "Isolation levels and the lost update".

### Fixed
- Text inputs follow the theme: their placeholder was a fixed grey, even in mono.
- A result whose rows wait to be scrolled to no longer counts the time spent reading them as the statement's: it
  shows how long the first rows took.

## [0.2.0] - 2026-12-12

### Added
- Plan view: `alt+e` (or `f7`) explains the statement under the cursor, in its tab's session. A statement that reads
  runs as EXPLAIN ANALYZE (with BUFFERS in PostgreSQL); one that writes is only planned, so nothing changes. The
  steps are drawn as a tree with the time spent in each alone, rows against the planner's estimate, and a card per
  step that says what it does and what its numbers mean: the scan an index would help and the one it would not,
  estimates ten times off (with ANALYZE or CREATE STATISTICS as the cure), sorts and hashes spilled to disk,
  inner loops run once per row, heap fetches a VACUUM would save, parallel workers. Reads PostgreSQL's JSON plans,
  MySQL's EXPLAIN ANALYZE and tree format (and its classic table for UPDATE and DELETE), and SQLite's EXPLAIN QUERY
  PLAN. The parsers are fuzzed.
- Activity view: the server's sessions, refreshed every two seconds, each waiting session drawn under the one
  holding its lock, with how long it has run or sat idle in a transaction, what it waits on, and what that means.
  `c` cancels a session's statement and `K` ends it, after asking. `z` lists the biggest tables with their indexes,
  rows, dead rows and last vacuum. PostgreSQL (pg_stat_activity, pg_blocking_pids) and MySQL (processlist,
  innodb_trx, performance_schema lock waits); for SQLite, the file's tables and indexes from dbstat.
- Learn: reading a plan; locks and who waits for whom; MVCC, dead rows and VACUUM.

## [0.1.0] - 2026-12-12

### Added
- Run a whole script (`alt+r` or `f6`): statement by statement in the tab's session, with progress, stopping at the
  first error (marked in the editor) or on `ctrl+c`. It asks once when any statement destroys data or writes to
  production, and a read-only connection refuses a script that writes.
- `SQLITE_BUSY` explains the lock: an unfinished read in another tab, in rollback-journal mode.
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

[Unreleased]: https://github.com/arthurdaquinosilva/quarry/compare/v0.12.0...HEAD
[0.12.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.11.1...v0.12.0
[0.11.1]: https://github.com/arthurdaquinosilva/quarry/compare/v0.11.0...v0.11.1
[0.11.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.10.1...v0.11.0
[0.10.1]: https://github.com/arthurdaquinosilva/quarry/compare/v0.10.0...v0.10.1
[0.10.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.9.2...v0.10.0
[0.9.2]: https://github.com/arthurdaquinosilva/quarry/compare/v0.9.1...v0.9.2
[0.9.1]: https://github.com/arthurdaquinosilva/quarry/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.4.1...v0.5.0
[0.4.1]: https://github.com/arthurdaquinosilva/quarry/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/arthurdaquinosilva/quarry/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/arthurdaquinosilva/quarry/releases/tag/v0.2.0
[0.1.0]: https://github.com/arthurdaquinosilva/quarry/releases/tag/v0.1.0
