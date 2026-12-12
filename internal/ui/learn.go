package ui

import "github.com/arthurdaquinosilva/tuikit/learn"

// topics explain what quarry shows. Each names its exact source, so a
// curious reader can go and look.
var topics = []learn.Topic{
	{
		Title:  "A table is pages on disk",
		Source: "PostgreSQL: pg_relation_filepath(), pg_total_relation_size() · InnoDB: <table>.ibd · SQLite: the dbstat table",
		Body: []string{
			"A database stores each table as a file of fixed-size pages (8 KiB in PostgreSQL, 16 KiB in InnoDB, 4 KiB by default in SQLite), and every read or write moves whole pages between disk and memory. A query's cost is mostly how many pages it touches.",
			"The Schema view's size is the table's pages plus its indexes' pages: the cost of keeping that data, and the most a full read of it can move.",
		},
	},
	{
		Title:  "An index is a B-tree",
		Source: "PostgreSQL: pg_index, pg_am · MySQL: information_schema.statistics · SQLite: pragma index_list",
		Body: []string{
			"An index keeps a column's values sorted in a B-tree: a tree of pages whose inner pages hold keys that point to the pages below. Finding one value reads one page per level, three or four even for millions of rows, instead of every page of the table.",
			"An index on (status, placed_at) is sorted by status, then by placed_at within each status: it helps WHERE status = 'paid' AND placed_at > …, and WHERE status = 'paid' alone, but not WHERE placed_at > … alone, as a phone book sorted by surname does not help find a first name.",
			"In SQLite an INTEGER PRIMARY KEY is the rowid, and the table itself is the B-tree keyed by it: that is why the Schema view lists its primary key as the table's own B-tree. InnoDB does the same with every primary key: the table is a clustered index.",
		},
	},
	{
		Title:  "Rows stream, they are not loaded",
		Source: "The protocols: PostgreSQL's DataRow messages, MySQL's text resultset, sqlite3_step()",
		Body: []string{
			"A server sends a result as a stream of rows over the connection, and a client reads them as fast as it wants. quarry reads the first thousand, then more as you scroll, and stops reading when you stop: a SELECT of a billion rows costs what you look at.",
			"The rows it has read go to a temporary file once they pass 16 MiB, unlinked as soon as it is made, so scrolling back needs no memory and leaves nothing behind. Rows still unread wait on the server; closing the result cancels the statement first, as otherwise the client would have to read every remaining row to free the connection.",
		},
	},
	{
		Title:  "The estimate in \"rows, estimated\"",
		Source: "PostgreSQL: pg_class.reltuples · MySQL: information_schema.tables.table_rows · SQLite: sqlite_stat1",
		Body: []string{
			"Counting a table's rows means reading all of it, so databases keep an estimate instead, refreshed by ANALYZE (and in PostgreSQL by autovacuum). It is what the planner uses to choose between an index and a full read. InnoDB's figure comes from sampling a few pages and can be off by half; PostgreSQL's is usually close after an ANALYZE.",
			"A table that was never analyzed has no estimate: quarry shows ?. When a query is slow, a stale estimate is the first suspect: the planner thought a step would return 10 rows, it returned a million, and every choice after that was made for the wrong size.",
		},
	},
	{
		Title:  "Foreign keys and joins",
		Source: "PostgreSQL: pg_constraint (contype 'f') · MySQL: information_schema.referential_constraints · SQLite: pragma foreign_key_list",
		Body: []string{
			"A foreign key says a column's values must exist in another table's key: orders.customer_id must be some customers.id. The database checks it on every write, and ON DELETE CASCADE deletes a customer's orders along with the customer.",
			"Foreign keys are also the joins a schema was designed for, which is why completion offers whole join clauses along them. SQLite checks them only when PRAGMA foreign_keys is on (quarry turns it on), and MySQL ignores a REFERENCES written on a column rather than as a table constraint.",
		},
	},
	{
		Title:  "Sessions: why each tab has its own connection",
		Source: "PostgreSQL: pg_backend_pid() · MySQL: CONNECTION_ID()",
		Body: []string{
			"Much of SQL's state belongs to a connection, not the database: an open transaction (BEGIN … COMMIT), SET search_path or time zone, temporary tables, prepared statements. Each query tab keeps one connection, a session, so what one statement sets up is there for the next, as in psql.",
			"Cancelling a statement goes through a second connection: pg_cancel_backend(pid) in PostgreSQL, KILL QUERY id in MySQL. The server stops the statement and the session survives; killing the connection instead would lose its transaction.",
		},
	},
	{
		Title:  "NULL is not a value",
		Source: "SQL standard: three-valued logic",
		Body: []string{
			"NULL means unknown, so comparing with it gives unknown, not true or false: NULL = NULL is unknown, and WHERE x <> 'paid' skips the rows where x is NULL. Use IS NULL and IS DISTINCT FROM. COUNT(column) skips NULLs; COUNT(*) does not.",
			"quarry draws NULL faint, so it reads apart from the text 'NULL', which is a value.",
		},
	},
	{
		Title:  "Why a value can't take over the terminal",
		Source: "ECMA-48 control functions; OSC 0 sets a window's title",
		Body: []string{
			"A terminal obeys escape sequences in what it prints: ESC ] 0 ; text BEL retitles the window, others move the cursor, clear the screen or write to the clipboard. A database holds whatever anyone wrote into it, so a value printed raw could do any of that.",
			"quarry draws every value, name and comment through a filter that shows control characters as visible stand-ins: ESC as ␛, BEL as ␇, a newline as ↵. The demo's customer 1337 has such a name.",
		},
	},
	{
		Title:  "Why a query plan matters",
		Source: "EXPLAIN (ANALYZE, BUFFERS) · EXPLAIN ANALYZE in MySQL 8 · EXPLAIN QUERY PLAN in SQLite",
		Body: []string{
			"SQL says what you want, not how to get it. The planner chooses the how (which index, which join order, hash join or nested loop) from the statistics it keeps about each column, and EXPLAIN shows its choice. The Plan view, next, draws it as a tree.",
		},
	},
}
