# quarry

A terminal UI for PostgreSQL, MySQL and SQLite that explains what it shows: an editor that knows your schema, a
result grid for millions of rows, a schema browser, query plans that say where the time went and why, and live
sessions with who blocks whom, in the style of [pulse](https://github.com/arthurdaquinosilva/pulse).

![a query, streaming](docs/query.svg)

## What works

- **Saved connections** in `~/.config/quarry/connections.toml`: quarry lists them when started without one, and
  `quarry shop-prod` opens one. Each names its environment; production shows as `▲ production` in the header, and
  quarry asks before every statement that writes to it. Passwords live in the system keychain, asked for once.
  `ssh = "me@bastion"` reaches a database through an SSH tunnel, checking `~/.ssh/known_hosts`.

  ```toml
  [shop-prod]
  url = "postgres://app@db.internal:5432/shop?sslmode=verify-full"
  env = "production"
  ssh = "me@bastion.example.com"
  ```

- **`quarry doctor shop-prod`** checks each step of connecting and says which fails, and why.
- **Connect** to PostgreSQL, MySQL or a SQLite file with pure-Go drivers (one static binary). Passwords come from
  the keychain, a prompt, `PGPASSWORD`, `~/.pgpass` or `MYSQL_PWD`, and never reach the screen or an error message.
  TLS through the usual parameters: `?sslmode=verify-full`, `?tls=true`. `--read-only` refuses writes, and asks the
  server to refuse them too.
- **Query**: an editor with SQL highlighting that marks the statement under the cursor; `ctrl+r` runs it, `ctrl+c`
  cancels it (`pg_cancel_backend`, `KILL QUERY`) and the session survives. `ctrl+g` runs the whole script, stopping
  at the first error. Each tab is its own session, so `BEGIN`, `SET` and temporary tables carry over between
  statements.
- **Completion** (`ctrl+space`) from the catalog: tables after FROM, a table's columns after its alias, and after
  JOIN whole clauses along foreign keys: `customers c on c.id = o.customer_id`.
- **Results stream**: quarry reads rows as you scroll and spills big results to a temporary file, so a SELECT of
  millions of rows needs no LIMIT. Sort (`s`) and filter (`/`, a WHERE condition) run on the server; `f` freezes
  columns; `enter` shows a value in full.
- **Plan** (`ctrl+x`): EXPLAIN ANALYZE as a tree, with the time in each step, rows against the planner's estimate,
  and a card per step that explains it: the scan an index would help, and the one it would not; an estimate a
  hundred times off, and the CREATE STATISTICS that fixes it; a sort that spilled to disk. Writes are planned, never
  run.

  ![a plan](docs/plan.svg)

- **Check** (`ctrl+f`) a query before it goes into an app, without running it: looks good, risky or bad, and why. What it
  reads to answer and whether that grows with the table; the index that is missing (`f` opens the CREATE INDEX); an
  OFFSET, a sort or a missing LIMIT that will hurt later. For a write, what it locks, and the foreign key without an
  index that reads a whole table for each row deleted, which no plan shows. On PostgreSQL it sees a missing index even
  in a development database too small for the plan to show it.
- **Measure** (`m` in a check) how long it really takes: quarry runs a query that reads a few times, read-only, with
  your value and with the most common and the rarest one in your table, since the same query can be a hundred times
  slower for one of them. It shows the usual and the slowest time, the rows read, whether the plan changed, and how
  many calls a second a core of the server can answer. It asks first on production.
- **`quarry check shop-dev queries/`** does the same for every statement of your SQL files, and exits 1 when one is
  risky: [in CI](#checking-queries-in-ci), a slow query stops at the pull request.
- **Activity**: live sessions, each waiting one under the session that holds its lock, the transaction left open
  in a console that is behind it, and `c` to cancel or `K` to end. `z` shows the biggest tables with their indexes,
  dead rows and last vacuum.

  ![who blocks whom](docs/activity.svg)

- **Edit** the rows of a SELECT from one table: `c` changes a value, `N` sets NULL, `D` deletes the row. Changes are
  queued in the grid, `w` shows them as SQL and applies them in one transaction. Each row is found by its primary
  key, locked and checked first: if someone changed a value since you saw it, nothing is applied.

  ![changes queued in the grid](docs/edits.svg)

- **Export** a result or a table (`x`) to CSV, TSV, JSON, JSON lines, SQL, Markdown or Parquet, streaming the values
  themselves; **import** (`i` in the schema browser) CSV, TSV, JSON or Parquet into a table, all rows or none.
- **Write preview**: `ctrl+r` on an UPDATE, DELETE or INSERT first runs it in a transaction that is rolled back and
  shows what it would do (rows written, cascades and triggers, old → new values, locks), then `enter` runs it.
- **Transactions**: the tab shows an open transaction, `C` commits and `R` rolls back; `T` switches to manual commit,
  where nothing is kept until you commit.
- **Command palette** (`ctrl+p`): find any command by name.
- **Completion of values**: `status = '` offers the column's values (enum labels, most common values).
- **Schema map** (`m` in Schema): every table, laid out by its references.
- **Column profile** (`p` in a result) and **Top queries** (`t` in Activity): what a column holds, and which
  statements cost the server most time.
- **Formatting** (`ctrl+q`), **parameters** (`:name`, `$1`, `?` are asked for), and tabs that come back as you left
  them.
- **Vi keys** (`ctrl+v`, remembered): normal, insert and visual modes, counts, operators with motions and text
  objects (`ciw`, `di(`, `ya"`, `3dd`, `gUiw`), `/` search, `.` to repeat. `ctrl+r` still runs the statement under
  the cursor; redo is `ctrl+y`.
- **History** (`ctrl+l`): every statement run, passwords masked, and the queries you saved by name (`ctrl+s`), as
  `.sql` files you can keep in git.
- **Relations** (`r` in the schema browser): the table, the tables it references on the left and those referencing
  it on the right, a line from each foreign key's column to the key it meets. `enter` walks to a neighbour; `x`
  writes the whole schema as a Mermaid diagram (which GitHub draws) or Graphviz DOT.

  ![a table's relations](docs/relations.svg)

- **Compare** (`=` in the schema browser) the schema with another saved connection's: every table, column, key,
  constraint, index, view, enum type, sequence, function, procedure and trigger that differs, what changing it does (locks, rewrites, data lost), and the
  migration that makes one like the other, ordered so it runs. A schema does not record renames: where a dropped
  column or table and an added one look alike, quarry says so, and `r` makes the pair a rename, which keeps the
  data. `s` swaps sides, `w` writes the migration to a file, `e` opens it in the editor. quarry never runs it on
  its own.

  ![two schemas compared](docs/compare.svg)

- **Asks first** before DROP, TRUNCATE, and DELETE or UPDATE without WHERE.
- **Schema**: tables and views with their size, estimated rows, columns, indexes, foreign keys both ways, and DDL.
- **Learn**: what pages, B-trees, statistics, plans, locks, MVCC, VACUUM, isolation levels and replication have to
  do with what you see.

Values from a database are hostile text: quarry shows control characters as `␛`, `␇`, `↵` rather than letting a
value retitle your terminal (the demo's customer 1337 tries).

With Homebrew, on macOS or Linux: `brew install arthurdaquinosilva/quarry/quarry` (the man page comes too).

Release binaries for Linux and macOS (amd64, arm64) are on the
[releases page](https://github.com/arthurdaquinosilva/quarry/releases), with `SHA256SUMS`. With Go 1.26 or newer:
`go install github.com/arthurdaquinosilva/quarry/cmd/quarry@latest`. From source:

```sh
make demo                                       # a made-up shop database, in SQLite
./bin/quarry                                    # pick a saved connection
./bin/quarry postgres://me@localhost:5432/shop  # name a database
./bin/quarry doctor shop-prod                   # why does it not connect?
./bin/quarry check shop-dev queries/            # is any of these queries risky?
./bin/quarry app.db                             # or a SQLite file
make check                                      # gofmt, vet, tests
make live                                       # tests against PostgreSQL and MySQL in Docker
make playground                                 # a made-up shop in that PostgreSQL, to try quarry on
make fuzz                                       # the lexer, splitter, completion and more
```

## Checking queries in CI

`quarry check` judges the statements of SQL files without running them, on a read-only connection. Point it at a
database with your migrations applied. An empty one is enough to find missing indexes, though only a database of production's size
shows a query that is slow for the rows it matches. On MySQL, give joins a key that exists: it plans no further than a
missing one.

```yaml
- run: go install github.com/arthurdaquinosilva/quarry/cmd/quarry@latest
- run: quarry check "postgres://postgres@localhost:5432/app?sslmode=disable" queries/
  env:
    PGPASSWORD: ${{ secrets.DB_PASSWORD }}
```

In GitHub Actions each risky query is marked on its line of the pull request. It exits 0 when all is well, 1 when a
statement is risky (`--fail-on bad` for only the worst), and 2 when something could not be checked. In a terminal the
results are cards, as in the app (`--format cards`); piped, they are plain text, and `--format json` is for other
tools. Comments above a statement give its placeholders a typical value, or accept the risk:

```sql
-- name: ListOrders :many
-- quarry: param status = paid
select * from orders where status = :status order by created_at desc limit 20;

-- quarry: allow the nightly export needs every row
select * from orders;
```

`--max-time 50ms` also runs the statements that read, with common and rare values from your data, and fails when a call
usually takes longer; `--measure` only shows the times. They say what they say about the database they ran on, so use
one with data like production's. On a connection saved as production, they need `--production` as well.

## Next

All three stages are done. Next: what using quarry every day asks for.

It shares its look with pulse, harbor and grove through [tuikit](https://github.com/arthurdaquinosilva/tuikit).
