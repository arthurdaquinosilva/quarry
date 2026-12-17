package ui

import "github.com/arthurdaquinosilva/tuikit/chrome"

// The keys follow DataGrip's where a terminal allows (ctrl+space to
// complete, the statement under the cursor runs) and readline's in the
// editor; outside it, the family's: numbers switch views, ? helps, q quits.
// Every alt key has a ctrl or function key too: macOS terminals send alt
// only when told to treat Option as Meta.
var helpGroups = []chrome.Group{
	{Title: "Everywhere", Items: []chrome.Binding{
		{Keys: "1 – 5  tab", Desc: "Query · Schema · Plan · Activity · Learn"},
		{Keys: "↑↓ j k", Desc: "select; scroll"},
		{Keys: "pgup pgdn  , .", Desc: "a page up or down"},
		{Keys: "home end  < >", Desc: "first, last"},
		{Keys: "ctrl+p", Desc: "find any command by name and do it"},
		{Keys: "?", Desc: "toggle this help"},
		{Keys: "q  ctrl+c", Desc: "quit (ctrl+c first cancels a running statement)"},
	}},
	{Title: "Editor", Items: []chrome.Binding{
		{Keys: "ctrl+r  f5", Desc: "run the statement under the cursor (marked ▎)"},
		{Keys: "ctrl+space", Desc: "complete: tables, columns, joins along foreign keys"},
		{Keys: "ctrl+g  alt+r  f6", Desc: "run the whole script, stopping at the first error"},
		{Keys: "ctrl+x  alt+e  f7", Desc: "explain the statement under the cursor, in the Plan view"},
		{Keys: "ctrl+f  alt+c  f9", Desc: "check the statement without running it: what it reads, how that grows with the data, what it locks, what would help"},
		{Keys: "ctrl+q  f8", Desc: "format the statement under the cursor (ctrl+z undoes it)"},
		{Keys: "ctrl+l  alt+h", Desc: "history and saved queries: type to find, enter to the editor"},
		{Keys: "ctrl+s  alt+s", Desc: "save the statement under the cursor by name"},
		{Keys: "ctrl+c", Desc: "cancel the running statement"},
		{Keys: "esc", Desc: "leave the editor for the result; then 1 – 5 switch views"},
		{Keys: "alt+1 – alt+5", Desc: "switch views from anywhere, the editor too (or esc, then 1 – 5)"},
		{Keys: "ctrl+o", Desc: "the connections: switch, add (a), edit the file (e)"},
		{Keys: "ctrl+t  ctrl+w", Desc: "new tab, close tab"},
		{Keys: "ctrl+n", Desc: "the next tab, then round to the first; outside the editor (esc), or in vi's normal mode, [ and ] too (also alt+[ ], ctrl+pgup, ctrl+pgdn)"},
		{Keys: "ctrl+z  ctrl+y", Desc: "undo, redo"},
		{Keys: "ctrl+a  ctrl+e", Desc: "start, end of the line"},
		{Keys: "ctrl+k  ctrl+u", Desc: "delete to the end, the start of the line"},
		{Keys: "alt+← alt+→", Desc: "a word left, right; alt+backspace deletes one"},
	}},
	{Title: "Vi keys (ctrl+v turns them on and off)", Items: []chrome.Binding{
		{Keys: "esc  i a I A o O", Desc: "normal mode; back to typing"},
		{Keys: "gt  gT", Desc: "in normal mode, the next and previous tab, as ] and ["},
		{Keys: "h j k l w b e 0 ^ $", Desc: "move; gg G { } % f t ; , too, with counts"},
		{Keys: "d c y > <  gu gU g~", Desc: "operators: dw, ciw, di(, ya\", 3dd, >>, gUiw"},
		{Keys: "x X s S r J p P ~ D C Y", Desc: "edit in place"},
		{Keys: "v V", Desc: "select characters, lines; then an operator"},
		{Keys: "/ ? n N * #", Desc: "search"},
		{Keys: "u  ctrl+y  .", Desc: "undo, redo (ctrl+r runs), repeat the last change"},
	}},
	{Title: "Result", Items: []chrome.Binding{
		{Keys: "↑↓←→  h j k l", Desc: "move between cells"},
		{Keys: "0  $", Desc: "first, last column"},
		{Keys: "enter", Desc: "the value in full"},
		{Keys: "s", Desc: "sort by the column: ascending, descending, off"},
		{Keys: "/", Desc: "filter with a WHERE condition"},
		{Keys: "p", Desc: "profile the column: nulls, distinct values, range, most common"},
		{Keys: "C  R", Desc: "commit, roll back the tab's transaction"},
		{Keys: "T", Desc: "manual commit: begin a transaction before the first write"},
		{Keys: "f", Desc: "freeze the columns up to this one"},
		{Keys: "y", Desc: "copy the value"},
		{Keys: "x", Desc: "export the rows, sorted and filtered as shown: .csv .tsv .json .jsonl .sql .md .parquet"},
		{Keys: "c", Desc: "change the value: queued, applied with the others in one transaction"},
		{Keys: "N  D", Desc: "set the value to NULL; delete the row (again: keep it)"},
		{Keys: "u  U", Desc: "undo the last change; discard them all"},
		{Keys: "w", Desc: "review the changes as SQL, then apply them in one transaction"},
		{Keys: "r", Desc: "run again"},
		{Keys: "e  i  esc", Desc: "back to the editor"},
	}},
	{Title: "Plan", Items: []chrome.Binding{
		{Keys: "↑↓", Desc: "a step: its times, rows, and why"},
		{Keys: "c", Desc: "check the statement without running it; again: the plan behind the report"},
		{Keys: "pgdn  pgup", Desc: "in a check: scroll the finding's text"},
		{Keys: "f", Desc: "in a check: open the suggested SQL in a new tab"},
		{Keys: "m", Desc: "in a check: run a statement that reads with common and rare values from your data: how long a call takes, and how many a second the server can answer"},
		{Keys: "x", Desc: "in a check: run a statement that reads once, for its steps' real times (EXPLAIN ANALYZE)"},
		{Keys: "r", Desc: "explain, or check, again"},
		{Keys: "e", Desc: "back to the editor"},
	}},
	{Title: "Activity", Items: []chrome.Binding{
		{Keys: "c", Desc: "cancel the selected session's statement"},
		{Keys: "K", Desc: "end the selected session"},
		{Keys: "z", Desc: "sizes: tables, indexes, dead rows; z again for sessions"},
		{Keys: "t", Desc: "top queries: statements by total time (e opens one, X resets)"},
		{Keys: "a", Desc: "the server's own processes too"},
		{Keys: "p  space", Desc: "pause, resume the refresh (every 2 s)"},
	}},
	{Title: "Schema", Items: []chrome.Binding{
		{Keys: "enter", Desc: "browse a table's rows; open or close a schema"},
		{Keys: "→  ←", Desc: "into the detail, back"},
		{Keys: "d", Desc: "the table's DDL, or its structure"},
		{Keys: "/", Desc: "find tables by name"},
		{Keys: "R", Desc: "read the catalog again"},
		{Keys: "x", Desc: "export the table to a file"},
		{Keys: "m", Desc: "schema map: every table, right of the tables it references; enter opens one's relations"},
		{Keys: "r", Desc: "relations: the table, the tables it references and those referencing it, joined column to column; enter walks to one, x writes the schema's diagram (Mermaid or Graphviz)"},
		{Keys: "=", Desc: "compare the schema with another connection's, and write the migration: r renames a pair that looks alike, s swaps sides, w writes it, e opens it in the editor"},
		{Keys: "i", Desc: "import a .csv .tsv .json .jsonl or .parquet file into the table, in one transaction"},
	}},
}

// helpNote is said under the keys.
var helpNote = []string{
	"Rows stream: quarry fetches them as you scroll, and keeps big results in a temporary file, so a SELECT of millions of rows needs no LIMIT. Sorting and filtering run on the server.",
	"Before DROP, TRUNCATE, and DELETE or UPDATE without WHERE, quarry asks. Start it with --read-only to refuse every write.",
}
