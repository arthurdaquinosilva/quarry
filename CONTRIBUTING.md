# Contributing to quarry

Thanks for helping. quarry aims to be correct, safe with your data and credentials, and to explain what it shows, so
changes are judged on those.

## Getting started

```sh
make demo             # build and open the made-up shop database
make check            # gofmt + vet + tests: run before every commit
make live             # the same tests against PostgreSQL and MySQL in Docker
make lint             # staticcheck, govulncheck, the man page
```

Go 1.26 or newer (go.mod asks for the 1.27.5 toolchain, which go fetches). The UI kit,
[tuikit](https://github.com/arthurdaquinosilva/tuikit), is a private module for now: you need read access, and Go must
fetch it directly rather than through the public proxy. The Makefile sets this up; for plain `go` commands, run
`go env -w GOPRIVATE=github.com/arthurdaquinosilva/*` once. To change quarry and tuikit together, check tuikit out next
to quarry and run `go work init . ../tuikit` (go.work is not committed).

## How the code is laid out

- `internal/conn`: reads connection strings. Never connects, never keeps a password.
- `internal/db`: opens databases, reads the catalog and DDL, runs statements in sessions whose results stream.
- `internal/spill`: keeps a result's rows, in memory up to a budget, then in an unlinked temporary file.
- `internal/sqltext`: a lexer per dialect; splits scripts, finds the statement under the cursor, classifies it.
- `internal/complete`: completion from the catalog.
- `internal/editor`: the SQL editor and its highlighting.
- `internal/safe`: makes text from a database safe to draw.
- `internal/demo`: the made-up shop database behind `--demo`, tests and screenshots.
- `internal/ui`: the views, built from tuikit. `theme.go` says what each colour means.

## Making a change

- **Real databases.** Test against PostgreSQL and MySQL, not only SQLite: `make live` runs them in Docker, and CI
  runs the oldest and newest versions quarry supports (PostgreSQL 13 and 17, MySQL 8.0 and 8.4).
- **Text from the database** goes through `safe.Line` or `safe.Text` before it is drawn. Anything that parses is
  fuzzed (`make fuzz`) and must never panic.
- **Passwords** never reach the UI, logs or errors: `TestPasswordNeverShown` and `TestScrub` check.
- **UI.** Follow tuikit's DESIGN.md. Every view must fill every terminal size in every theme (`frametest`); mono must
  stay readable. Look at what you changed: `make screenshots` writes docs/*.svg.
- Shared UI belongs in tuikit, not here.
- Add a line to CHANGELOG.md under Unreleased.
