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
		Title:  "Measure with the value that hurts",
		Source: "PostgreSQL: pg_stats (most_common_vals, most_common_freqs) · MySQL: histograms in information_schema.column_statistics",
		Body: []string{
			"The same statement can take 0.2 ms for one value and a second for another. WHERE status = 'paid' ORDER BY placed_at DESC LIMIT 20 walks the newest orders until 20 are paid: at once when most are, and through the whole table when almost none are. A developer tries the common value, sees it fly, and a customer finds the rare one.",
			"So in a check, m runs the statement with the most common and the rarest value your table holds, as well as the one you wrote. It runs each several times and shows the middle time, as a single run says as much about the moment as about the statement. The first is often slower: it reads pages from disk that the next ones find in memory.",
			"Time also says how much load a statement is. One that keeps a core busy for 20 ms can run 50 times a second on it, and no more, however many connections the app opens: past that calls wait in line. Ten calls a second of it keep a fifth of a core busy.",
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
		Title:  "Reading a plan",
		Source: "EXPLAIN (ANALYZE, BUFFERS) · EXPLAIN ANALYZE in MySQL 8 · EXPLAIN QUERY PLAN in SQLite",
		Body: []string{
			"SQL says what you want, not how to get it. The planner chooses the how (which index, which join order, hash join or nested loop) from the statistics it keeps about each column, and EXPLAIN shows its choice as a tree: each step takes rows from the steps under it and hands rows to the step above. Rows flow upward; the top step returns the result.",
			"With ANALYZE the statement really runs, and each step reports its real rows and time beside the planner's estimate. The Plan view shows time spent in each step alone, so the slow step stands out, and marks estimates ten or more times off: when the planner thinks a step returns 10 rows and it returns 100,000, every choice above it was made for the wrong size. quarry runs ANALYZE only for statements that read; a write is planned but not run, since ANALYZE would carry it out.",
			"A sequential scan is not a mistake by itself. Reading a whole table in order is cheap per page; an index lookup jumps to a random page for each row. When a filter keeps more than a few percent of the rows, reading everything wins, and on a table of a few pages it always does. It is a scan that reads 200,000 rows to keep 40 that wants an index.",
			"Joins come in three kinds: a nested loop runs its inner side once per outer row (fast with an index and few outer rows), a hash join builds a hash table from one side and probes it with the other, and a merge join walks two sorted inputs together. Sorts and hash tables that outgrow work_mem spill to temporary files on disk; the plan says so.",
		},
	},
	{
		Title:  "Locks: who waits for whom",
		Source: "PostgreSQL: pg_locks, pg_blocking_pids() · MySQL: performance_schema.data_lock_waits",
		Body: []string{
			"An UPDATE or DELETE locks the rows it changes until its transaction ends. Another transaction that wants to change the same rows waits, and keeps waiting, with no error, until the first commits or rolls back. Readers do not wait: they see the last committed version.",
			"The Activity view draws each waiting session under the one it waits for. The usual culprit is not the waiter, which is innocent, but a session idle in a transaction: someone ran BEGIN and an UPDATE in a console and went to lunch. Its locks stay held as long as its transaction is open. Cancelling its statement (c) does nothing when it runs none; ending the session (K) rolls the transaction back and frees the locks.",
			"Two transactions that each wait for a lock the other holds are a deadlock. The server notices within a second (deadlock_timeout in PostgreSQL, at once in InnoDB) and fails one of them, which must retry.",
		},
	},
	{
		Title:  "MVCC, dead rows and VACUUM",
		Source: "PostgreSQL: pg_stat_user_tables.n_dead_tup, last_autovacuum · InnoDB: the undo log, information_schema.tables.data_free",
		Body: []string{
			"PostgreSQL never changes a row in place. An UPDATE writes a new version and marks the old one dead from that transaction on; a DELETE only marks. Each transaction sees the versions that were committed when it started, so readers never block writers: multiversion concurrency control.",
			"The dead versions stay in the table's pages until VACUUM finds that no open transaction can still see them and marks their space free for new rows. Autovacuum does that in the background once dead rows pass a fifth of the table. A transaction left open for hours holds back the horizon: nothing deleted after it began can be removed, and tables bloat. The Activity view's Sizes (z) shows each table's dead rows and when it was last vacuumed.",
			"InnoDB keeps old versions in its undo log instead, and purges them in the background; the table's own pages hold only the newest. Space freed by deletes stays in the file (data_free) for reuse until OPTIMIZE TABLE rebuilds it.",
		},
	},
	{
		Title:  "Isolation levels and the lost update",
		Source: "PostgreSQL: default READ COMMITTED · MySQL InnoDB: default REPEATABLE READ · SQLite: SERIALIZABLE",
		Body: []string{
			"Two people read a row, each changes a value in their copy and writes it back: the second write silently undoes the first. That is a lost update, and no error says it happened. The isolation level decides what a transaction can see of others running at the same time, and so which of these accidents can happen.",
			"READ COMMITTED, PostgreSQL's default, shows each statement what was committed when it started: two statements in one transaction can see different values. REPEATABLE READ, InnoDB's default, shows the whole transaction one snapshot; PostgreSQL's REPEATABLE READ then fails a transaction that tries to change a row someone else changed since its snapshot, where InnoDB's quietly writes on the newest version. SERIALIZABLE makes the result the same as if the transactions ran one after the other, failing some of them so that they must retry. SQLite lets one writer in at a time, which is serializable by construction.",
			"The grid's edits are safe at any level. When you apply them, each row is read again with SELECT … FOR UPDATE, which locks it until the transaction ends, and each value you change must still be the value you saw: if someone changed it meanwhile, the whole transaction is rolled back and their change is kept. This is optimistic concurrency: no lock is held while you think, only while the changes are written.",
		},
	},
	{
		Title:  "Replication: the same writes, somewhere else",
		Source: "PostgreSQL: pg_stat_replication, pg_replication_slots · MySQL: SHOW REPLICA STATUS",
		Body: []string{
			"A database already writes every change twice: first to its log, then to the tables. The log is what makes a crash survivable: on restart, the database replays it. Replication sends that same log to other servers, which replay it too. PostgreSQL ships its write-ahead log (WAL) a page of bytes at a time; MySQL ships its binary log, the changes as rows. A replica is a server that never stops recovering.",
			"Asynchronous replication, the default, commits on the primary and sends the change afterwards: a commit is fast, but if the primary dies, the last changes may not have left it. Synchronous replication waits until a replica has the change before saying COMMIT: nothing acknowledged is lost, and every commit pays a round trip. PostgreSQL's synchronous_commit and MySQL's semi-synchronous plugin choose, per transaction or per server.",
			"Lag is the distance between them. Reading from a replica means reading the past: a user who saves a form and reloads it from a replica may not see what they just wrote. pg_stat_replication on the primary shows each replica's sent, written, flushed and replayed positions, and how many seconds behind each is; a replica's pg_last_xact_replay_timestamp() says how old what it shows is.",
			"A replication slot makes the primary keep the log until a replica has read it, so a replica that falls behind can catch up. A replica that is gone for good, with its slot left behind, makes the primary keep log forever, until its disk fills: an inactive slot in pg_replication_slots holding gigabytes is one of the classic ways a healthy database stops. Logical replication (publications and subscriptions in PostgreSQL) sends changes as rows rather than pages, so it can copy some tables, or move them between major versions.",
		},
	},
}
