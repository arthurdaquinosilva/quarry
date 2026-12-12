package ui

import "github.com/arthurdaquinosilva/tuikit/learn"

// topics explain what quarry shows. Each names its exact source, so a
// curious reader can go and look.
var topics = []learn.Topic{
	{
		Title:  "A table is pages on disk",
		Source: "PostgreSQL: pg_relation_filepath() · MySQL InnoDB: <table>.ibd",
		Body: []string{
			"A database stores each table as a file of fixed-size pages (8 KiB in PostgreSQL, 16 KiB in InnoDB), and every read or write moves whole pages between disk and memory. A query's cost is mostly how many pages it touches. An index is a second structure, usually a B-tree, that lets the database find the few pages holding the rows it wants instead of reading them all.",
		},
	},
	{
		Title:  "Why a query plan matters",
		Source: "EXPLAIN (ANALYZE, BUFFERS) · EXPLAIN ANALYZE in MySQL 8",
		Body: []string{
			"SQL says what you want, not how to get it. The planner chooses the how (which index, which join order, hash join or nested loop) from statistics it keeps about each column, and EXPLAIN shows its choice. When a query is slow, the usual culprit is a wrong row estimate: the planner thought a step would return 10 rows, it returned a million, and every choice after that was made for the wrong size.",
		},
	},
}
