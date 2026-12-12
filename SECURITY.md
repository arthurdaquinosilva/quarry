# Security policy

## Supported versions

Only the latest release gets security fixes.

## Reporting a vulnerability

Please do not open a public issue. Use GitHub's private vulnerability reporting instead: on the repository, open
**Security → Report a vulnerability**. You should hear back within a week. Include steps to reproduce and the impact
you expect.

## What is in scope

quarry holds database credentials and draws data written by other people:

- **Passwords.** A password must never reach the screen, a log, the history, an error message or a file quarry
  writes. quarry keeps it out of the interface (main hands the UI a function that connects) and scrubs it from every
  error. A way to make it show one is in scope.
- **Data is hostile.** Values, table and column names, comments and server messages are chosen by whoever wrote to
  the database. Bugs where such text moves the cursor, changes colours, sets the terminal's title, writes to the
  clipboard, reorders text, crashes quarry or makes it allocate without bound are in scope.
- **Writes.** quarry runs a statement only on a key you press, and asks first before DROP, TRUNCATE, and DELETE or
  UPDATE without WHERE. With `--read-only` it must run no statement that writes. Sorting and filtering wrap your
  statement in a SELECT; a way to make that run a write is in scope.
- **Temporary files.** Big results spill to a file in the system's temporary folder, created readable only by you
  and unlinked at once. A way to leave one behind, or make it readable by others, is in scope.

Out of scope: what the database server itself does with the statements you run.
