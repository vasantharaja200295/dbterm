# dbterm: decisions during the build

The spec and the plan left some points open. The builder decided them during the build on 2026-12-22 and 2026-12-23.
Each line has the decision, the reason, and the cost if the decision is wrong. A later line can replace an earlier one, and then it says so.

## Decisions

### Task 1

- git init, branch and .gitignore exist already — setup needed them — no cost.
- SQLite triggers end at `; END ;`, not at a depth counter — SQLite's own sqlite3_complete uses this rule, and a column named `end` breaks a counter — cost: none known.
- At() before the first token returns the statement only if the comment does not start on the previous delimiter's line and there is no blank line between the cursor and the token. A cursor in a comment on the delimiter's line gives the previous statement — spec: never run a statement the user did not choose — cost: small.
- the PostgreSQL CREATE RULE parenthesis case moves from deferred to the fix round, because the cursor can run a DELETE alone. Use a parenthesis depth, as psql does — cost: an open "(" joins later statements into one syntax error.

### Task 2

- FirstKeyword and Tx take a Dialect first: FirstKeyword(d, stmt), Tx(d, stmt) — MySQL "#" comments need it — Tasks 4 and 7 use the new signatures.
- EditableTable folds unquoted PostgreSQL names to lower case, rejects double quotes for MySQL, and rejects GROUP/HAVING/UNION/INTERSECT/EXCEPT/WINDOW/INTO at depth 0 anywhere — the folded name must match the catalog — no cost.
- ReturnsRows also accepts "(", FETCH, EXECUTE, and for MySQL CHECK/ANALYZE/OPTIMIZE/REPAIR/CHECKSUM — these return rows — no cost. Tx: ABORT ends; COMMIT/ROLLBACK AND CHAIN gives TxNone; PREPARE TRANSACTION ends.

### Task 3

- Load errors give the line only for TOML syntax errors; an unknown driver or duplicate name gives the file and the connection name — the TOML library has no key positions — no cost.
- Load refuses unknown keys, because Save would remove them; max_rows below 1 is an error, absent is 1000 — prevents silent data loss — cost: a newer file does not open in an older version.
- the 10,000 limit counts text area rows, so 10,000 lines plus a final newline is not editable; control characters and U+FFFD also block edits — the text area would change them — no cost.

### Task 4

- TxOpen must be true state after an error. SQLite: probe with BEGIN (an error means still open; a success gives ROLLBACK and closed), because SQLite can roll back a transaction by itself after an interrupt. PostgreSQL (Task 9): read PgConn().TxStatus(). MySQL (Task 9): track, ROLLBACK always ends — a stale "TX open" lets writes commit by accident — cost: one extra statement after an error.
- maxRows <= 0 means no limit — Task 13 needs it — no cost.
- Browse uses the pool as the plan says, so it does not show uncommitted changes of the user session. README must say so.
- table columns come from table_xinfo so that generated columns show — no cost.
- the SQLite cancel reads the private `db` field of the modernc connection with reflect and calls sqlite3_interrupt — the driver interrupts only the first step, so cancel and Close hung; the version is pinned and a test covers it — cost: a driver update can break cancel, and the test then fails.
- a SQLite BOOLEAN column shows 1 or 0, the stored value — no cost.
- modernc.org/libc as a direct line in go.mod is accepted — same version, already required by the SQLite driver — no cost.

### Task 5

- New accepts openFile, but Task 5 only selects the file in the Files panel; Task 6 opens it — the editor comes later — no cost.
- a SQLite file argument gives a temporary connection that is current and is never saved; its name is the file name, made unique if the workspace has the same name — the spec gives no name — no cost.
- with no current connection the Schema panel shows "No connection" until Task 10 adds the list — no cost.
- cleanCell also replaces bidirectional control characters, and all outside text (file names, table names, errors) goes through it — they can also change the screen — no cost.
- enter on a table keeps the focus in Schema; ctrl+q in a dialog answers no; Lip Gloss is not used yet — the spec is silent — no cost.

### Task 6

- after the load, a tab compares its text with the file text and refuses to open if they differ — a last guard against changed text — no cost.
- saves run in Update, reads run in a command — File.Write changes the File, so a command would race with edits — cost: a slow network drive blocks the screen during a save.
- ctrl+n opens an unsaved tab; ctrl+s creates the file — the spec does not say when — no cost.
- a paste that contains the tab mark is refused with a message — it would become a tab on save — no cost.
- accept slow keys in large files (0.1 s at 2,000 lines, 0.55 s at 10,000 lines) in version 1 — the text area library draws all lines in Update and View, and the fix is a different editor component — cost: slow typing in large files. README must say so.
- ctrl+k, ctrl+u and ctrl+d are off in the editor — they delete text and are not in the spec key table — no cost.

### Task 7

- the Results panel shows the results of the current connection (each connection keeps its own results and table view) — one run per connection is active, so two runs must not mix — no cost.
- ctrl+r, ctrl+l and f5 work only with the focus in the editor — the app must not run SQL that the user did not choose — cost: one more key after a look at the results.
- a line run asks if the statements of the line alone are not the same statements, at the same offsets, as in the split of the full text — this also covers a line inside a comment, a string or a DELIMITER block — no cost.
- r in Files uses @conn, then the choice, then the default of THAT file, and runs the exact text that the question counted; it tells the user if an open tab of the file has unsaved text — no cost.
- quit also asks if a query is active; the schema tree loads again after CREATE, ALTER, DROP or RENAME — the spec is silent — no cost.
- ctrl+l does not ask if only comments or spaces come before the line in its statement — too many questions teach the user to press y without a look. MySQL /*! */ and similar comments run code, so they still ask — no cost.
- a file run on a connection that is not current shows "Running <file> on <connection>" at its start; alt+x needs that connection to be current — cost: one tab change to cancel such a run.
- sqltext.TrimComments is accepted — the Results panel needs it — no cost.

### Task 8

- New gets a new parameter `store *workspace.Store` in Task 8; nil means no saved state — tests must not touch the real user config — small signature change.
- with a SQLite file argument the app does not restore or save tabs and choices — a saved choice could make a different connection current — cost: no saved tabs in that mode.
- history has one entry for each kept result of a run (the last 50), and none for SQL over 1 MB or for table views — a large script must not fill the history, and cut SQL is dangerous to run again — cost: earlier statements of a long script are absent.
- ctrl+o shows only recent workspaces; a new one opens from the command line — the spec says no more — cost: one start of the app for each new folder.
- state is saved at quit and at a switch — cost: a crash loses the last tab list, not text on disk.
- no file lock for state.json — two dbterm programs that save at the same moment can lose one tab list — cost: a lost tab list, never lost SQL text.
- only the 20 newest workspaces keep a saved state (the plan's limit for Recent) — no cost.

### Task 9

- a run on a lost session returns ErrSessionLost, never runs or repeats SQL by itself, and stops the script; the next run uses a new session. The text says "Open transaction is lost" only if one was open — SQL that runs again by itself can write twice — cost: one more key press.
- MySQL transaction state is tracked: statements with an implicit commit and error 1213 end it, and autocommit=0 counts as open — the driver does not show the server flag — cost: a COMMIT inside a stored procedure leaves "TX open" on the screen.
- PostgreSQL environment variables and password files must not change the target or supply a password — the app must connect only to what the user configured — cost: users of .pgpass type the password one time.
- Browse uses no order for a PostgreSQL or MySQL table without a primary key — an order by ctid sorts the full table — cost: pages of such a table can repeat or miss rows.
- one shared cancel for both servers that waits for its request, in place of the pgx handler — the pgx handler can cancel the next statement — no cost.
- KILL QUERY uses a new connection, not the pool — schema reads can fill the pool — cost: one short connection for each cancel.
- MySQL "TX open" comes from a SAVEPOINT/RELEASE probe, which replaces the earlier tracking ruling — it is exact, also after a commit in a procedure — cost: SHOW WARNINGS is empty after a CALL. README must say so.
- the app removes PG* variables from its own process only — PGSERVICE cannot be switched off in another way — no cost.
- a cancel that costs a session with an open transaction must say "Cancelled. Session restarted. Open transaction is lost." — this replaces "a cancel for the user" — goes in the fix round.
- (changes the spec, section 6 "Result size") on PostgreSQL and MySQL the app cancels after the row limit only if the SELECT calls no unknown function — a function can write, and a cancel undoes those writes with no sign — cost: a SELECT with an own function on a very large table reads all rows; the user can cancel. Update the spec text in Task 14.
- MySQL ZEROFILL and FLOAT/DOUBLE with fixed decimals show without the extra zeros — the driver parses the numbers, and MySQL calls both types deprecated — cost: a code with zeros at the start in a ZEROFILL column looks shorter. README must say so.
- (replaces the list of known functions) at the row limit the app asks the server if a name in the statement is a function that can write (pg_proc volatile, information_schema.routines); if yes or unknown, it reads and discards the rest — the server knows the answer exactly — cost: one short question at the limit; a view that calls such a function is still a limit.
- accept that a right from SET ROLE in the MySQL session is not visible to the function question — the session is busy with the rows, so only the pool can ask — cost: in that rare case the row limit can undo writes of a function.
- accepted limit: a PostgreSQL function that is marked STABLE and calls a function that writes also loses its writes at the row limit — the mark in the database is wrong — cost: rare lost writes.

### Task 10

- if no password is stored, the app asks, and names user, host, port and database; an empty password is allowed; a password goes to the store only after a connect that worked — a wrong password must not be saved — no cost.
- an edit or a delete of a connection with an active query or an open transaction is refused; otherwise the app closes it — no cost.
- a save is refused if workspace.toml changed on disk after the load — else the app removes changes of other people — cost: the user opens the workspace again.
- the first saved connection becomes the default — the spec is silent — no cost.
- after "workspace.toml changed on disk" the user starts dbterm again — a reload with open connections and tabs is more code for a rare case — cost: one restart.
- close the task with these four Minor points and carry them into Task 12 — no Important point is open, and Task 12 changes the same code — no cost.

### Task 11

- new function SessionTable(ctx, schema, name): it asks the user session which table an unqualified name means, and refuses a temporary table, a different MySQL database and an attached SQLite database — a write must go to the table that the result came from — cost: some results are not editable.
- refuse a MySQL table whose engine has no transactions — a rollback would leave a part of the batch — cost: MyISAM tables are not editable.
- if the COMMIT of Apply has no clear answer, the error says that the changes may be saved — the user must check before a second write — no cost.
- SQLite columns without a type keep the storage class of the old value; MySQL BIT is written as a number — a text parameter would change the value — no cost.
- Apply refuses a MySQL table with a TIMESTAMP as its only key column, and a PostgreSQL key of a reg* type (regclass and others) — two rows can show the same text, so a write could go to the wrong row — cost: these rare tables are not editable. Goes in the fix round.
- PostgreSQL rounds a numeric and cuts the time of a date by its own rules, with no message — this is the conversion of the column type; the grid loads the page again after a write and shows the stored value — no cost.
- a delete does not compare binary cells — Old has no binary cells — cost: a change of only a binary value by another person is not a conflict for a delete.
- (replaces the TIMESTAMP ruling) refuse each MySQL key that contains a TIMESTAMP, except with a fixed time zone offset — two rows can show the same text in a repeated hour — cost: such tables are not editable on servers with summer time.
- limits that the user set in the session (read-only, SET ROLE, query_only) make a Run result not editable; the table view uses the settings of the connection — a write must not go around a limit of the user — cost: an edit from the table view does not see a session limit. README must say so.
- text is refused in binary column types — the bytes would not be what the user typed — no cost.
- SQLite uses OR ABORT only if the table SQL contains CONFLICT — else it also replaces the conflict rules inside triggers — cost: a table with both a conflict clause and such a trigger can refuse an edit.
- each PostgreSQL connection starts with DateStyle=ISO — the text of a timestamptz is then exact; other tools do the same — cost: a server default such as "SQL, DMY" does not show in the app until the user sets it.
- (replaces the start parameter) SET DateStyle = ISO directly after each connect — a start parameter loses the server's order of day and month — cost: one statement for each new connection.

### Task 12

- a result is editable only if every result column is a column of the table, with no duplicate names — second check behind EditableTable — no cost.
- the plan forgot the `y` key (copy the cell, spec section 7). Task 12 adds it, and ctrl+c for the editor selection — the spec requires y, and an editor without a copy key is a gap — no cost.
- only the last result of the last run is editable, and SessionTable is asked at the first edit key — a later statement of a script can change what a name means — cost: the user runs one SELECT alone to edit an earlier result.
- with pending changes the app loads no more pages and shows a message; a new table, a new run, a different result, a connection edit, a workspace switch and a quit ask; a tab close does not ask, because the changes belong to the connection and stay — this replaces two points of the brief — no cost.
- the write order is deletes, updates, inserts — a new row can then take the unique value of a deleted row — no cost.
- after a write the table view loads the same number of rows again, and a Run result runs its SELECT again — the user must see the stored values — cost: one more SELECT.
- writes of the row editor do not go to the history — the history has the SQL that the user runs — no cost.
- github.com/atotto/clipboard can be a direct line in go.mod (same version, already required by Bubbles) — the app needs exact text in the clipboard — no cost.
- NULL in place of a binary value is permitted (change in db/edit.go) — the user can clear such a cell, and the raw bytes are compared — no cost.
- with an open transaction the app refuses the first edit key, not only the write — the user would lose the changes to run COMMIT — cost: COMMIT before an edit. Goes in the fix round.
- accepted: after a write to the last result of a script the earlier results are gone; the cell editor refuses CR line endings and values over 1 MB — no cost.
- the cell editor keeps the 1 MB limit for the full value and gets 16 KB for the longest line — cost: a key can take up to 0.9 s in a value of 1 MB, and a paste can make a longer line.

### Task 13

- the export of a SELECT that is not complete runs on the user session (it needs the temporary tables and settings of the session) and is refused in the same way as a run if the session is busy; the question names the connection — the spec says "runs it again without the row limit" — cost: the session is busy during a long export.
- a complete result is exported from memory; the table view exports all rows of the table, not only the loaded pages — the user expects the table — no cost.
- CSV gets UTF-8 without a byte order mark and LF line ends; a text cell that starts with =, +, - or @ stays exact — the file must have the data as it is — cost: a spreadsheet program can read such a cell as a formula. README must say so.
- with pending changes, the export has the rows of the database, and the question says so — no cost.
- in CSV, NULL and an empty string look the same (an empty field); JSON keeps them different — the brief says NULL is an empty field, and encoding/csv does not force quotes — cost: use JSON if this matters. README must say so.
- the app runs a SELECT again for an export only if it is the last result of the last run; an earlier result exports the rows that it has, with the sentence "Only the first N rows are available" — a later statement (USE, SET search_path) can change what a name means — cost: run the SELECT alone for a full export. Goes in the fix round.
- accepted: an export runs a function in the SELECT again (the question says "The app runs it again"); a second ctrl+q can leave a temporary file; a cancelled SELECT with a writing function says "Cancelled" — cost: rare second writes of a function.

### Task 14

- the controller does the manual check of the plan (step 6) as far as a program can: a real terminal session with the built file. The final message tells the user which keys need a check by hand.
- help text and README are the last task; the README has all "README must say so" points of this ledger — no cost.
- autocomplete opens only with ctrl+space, never by itself — tab and enter must keep their normal use in the editor — cost: one key.
- autocomplete does not open a connection; without one it offers only keywords — the spec says when the app connects — no cost.
- the review of Task 14 and the final review of the branch run at the same time, and their findings go into one fix round — both only read, and one round is faster — cost: the final review sees Task 14 before its fixes.

### Final

- a comment at the top of a file that starts with @conn and is not valid runs nothing — a wrong guess writes to the wrong database — cost: the user corrects the comment.
- PostgreSQL BEGIN ATOMIC bodies are split with the rule of psql (count BEGIN, CASE and END in CREATE FUNCTION and CREATE PROCEDURE), in place of a question — it is small and removes the limit — no cost.
- f5 loads the panel again in Files and Schema; in the editor it runs the file — f5 is the usual key for this, and a wrong focus does no harm — no cost.
- the session database or search path shows in the status bar if a run changed it (asked only after statements that can change it) — cost: one question to the server after such a run.
- (replaces the Task 7 ruling about alt+x) alt+x also stops a run on a different connection if the current one has no work — the user must be able to stop a wrong script — no cost.
- accepted as limits in the README: CALL shows only its first result; JSON has numbers and booleans as strings; the history is written at the end of a run and grows without a limit — cost: small.
- one more small fix for this point, although the method has only one fix round — it is the critical failure of the spec, and the reviewer needs no new review if the tests for each form pass; the controller runs the reviewer's probes — cost: a comment that talks about @conn at its start must change its text.

## Small known points that stay

The final review accepted each of these points, or a later task closed it.

### Task 1

- PostgreSQL CREATE RULE ... DO (a; b) splits inside parentheses; the first part is a syntax error, so the run stops.

### Task 2

- Tx does not see MySQL implicit commits or a SQLite RELEASE of the outer savepoint; COMMIT PREPARED gives TxEnd.
- a PostgreSQL or SQLite column named utc_date makes a result read-only.

### Task 3

- Save removes user comments from workspace.toml. README must say so.
- a new file gets 0644 also with a stricter umask; a chain of two links to a missing target replaces the second link.

### Task 5

- the Results title shows the time of the first page only; a connect that finishes during quit is closed only by the process exit.

### Task 6

- keys typed before the clipboard result go in before the paste; U+202E plus U+FE0F gives a line one column too wide in grapheme mode; ctrl+w on the first word also deletes one leading space (library rule).
- ctrl+right over 100 empty lines takes 3.7 s in a 2,000-line file (draws once for each line); ctrl+w inside a combined character deletes all of it; ctrl+n refuses a cloud storage folder that has ModeIrregular and IsDir.

### Task 8

- a second damaged state.json replaces the first state.json.bad, with no message.

### Task 9

- PostgreSQL over TLS has no test. The cancel tests and the UI test have no RED run.
- on a dead network, the state probe after CALL, SET or DDL can wait 10 s, and Close waits too.
- a cancelled CREATE TABLE or CALL that costs the session in an open MySQL transaction says "Open transaction is lost", but the server can have committed it before.

### Task 10

- if the server password changes while a connection is open and the session is lost, runs fail until the user edits the connection or starts the app again.

### Task 11

- the preview text for MySQL with NO_BACKSLASH_ESCAPES has doubled backslashes; Apply is correct.
- a PostgreSQL domain over bytea accepts text; no test for a MySQL server without CURRENT_ROLE() or with only tx_read_only, or for the refusal with max_error_count 0; PostgreSQL before 12 needs SET extra_float_digits = 1 to edit a Run result.

### Task 13

- a cancelled SELECT with a backslash in a string can say that data may have changed; an empty new folder can stay after a failed export.

### Final

- on a dead network, the question for the session database can wait 10 s and alt+x does not stop it.
