# quarry

A terminal UI for PostgreSQL, MySQL and SQLite that explains what it shows: an editor that knows your schema, a
result grid for millions of rows, a schema browser, query plans drawn as trees with the reasons behind them, and live
sessions and locks, in the style of [pulse](https://github.com/arthurdaquinosilva/pulse).

Early work: the frame, tabs, help and Learn view are in place, and quarry reads connection strings; the database
views come next. It shares its look with pulse, harbor and grove through
[tuikit](https://github.com/arthurdaquinosilva/tuikit).

```sh
make run                                       # build and start
./bin/quarry postgres://me@localhost:5432/shop # name a database
./bin/quarry chinook.db                        # or a SQLite file
make check                                     # gofmt, vet, tests
```

tuikit is a private module for now: you need read access to it (the Makefile sets `GOPRIVATE`).
