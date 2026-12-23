# dbterm: design

`dbterm` is a working name. Change it before Task 1 if you want a different name.

Items marked **(call)** are choices that the author made. The user did not ask for them. Correct any that are wrong.

## 1. Purpose

dbterm is a database tool for the terminal. It does the daily work of DataGrip or DBeaver: browse, query and edit data.
The user already works with terminal tools such as resterm and a Docker TUI.
The assumed reason is one fast tool for the user's own daily work **(call)**.

### Goals

- Open a workspace, which is a folder that contains `.sql` files.
- Run SQL in four ways: the selection, the statement at the cursor, one line, or a whole file.
- Browse the schema and the table data of PostgreSQL, MySQL and SQLite.
- Edit rows, preview the SQL, then write all changes in one transaction.
- Ship as one program file that needs no database client.

### Not in version 1

ER diagrams, SSH tunnels, schema edit forms, other databases, a command-line run mode, file rename and file delete.

### Failures to prevent

- The app runs a statement that the user did not choose.
- The app writes to the wrong database.
- The app loses or changes text in a user's `.sql` file.
- A password goes into a file, a log or the history.

## 2. Approaches

| Way | For | Against |
|---|---|---|
| **Go + Bubble Tea v2 (chosen)** | One program file. The Bubbles text area has selection. | We write the data grid. |
| Python + Textual | It has a table and a text editor. | Users need Python. It starts slower. |
| Extend lazysql | It is the fastest start. | We inherit its design and code. |

The user approved the first way on 2026-12-22. The user also added workspaces, SQL file runs, and a Schema panel that shows only the current database.

## 3. Screen

```
 dbterm   shop-ws    Run   Run file   Stop   Save   New   Connections     ● shop
╭ Schema ──────── ⏻  ↻ ╮╭────────────────────────────────────────────╮
│ shop (postgres)      ││ orders.sql ● ✕   report.sql ✕   +          │
│ ▾ tables             │├────────────────────────────────────────────┤
│   ▸ customers        ││   1 SELECT * FROM orders                   │
│   ▸ orders           ││   2 WHERE status = 'open';                 │
╰──────────────────────╯╰────────────────────────────────────────────╯
╭ Files ───────── +  ↻ ╮╭ Results  1/2  3 rows  12 ms ───────────────╮
│ ▾ reports            ││┌─────┬──────────┬────────┬───────┐         │
│     monthly.sql      │││ id  │ customer │ status │ total │         │
│   orders.sql         ││├─────┼──────────┼────────┼───────┤         │
│                      │││ 101 │ Asha     │ paid * │ 42.00 │         │
│                      ││└─────┴──────────┴────────┴───────┘         │
╰──────────────────────╯╰────────────────────────────────────────────╯
 ctrl+r Run   ctrl+l Run line   f5 Run file       f6 Next pane  f1 Help
 shop-ws │ shop (postgres) │ TX open │ 1 change            Ln 1, Col 8
```

The user asked for this screen on 2026-12-23. One side bar has the Schema panel at the top and the Files panel below. The top bar, the tabs, the lists, the grid, the legend and the dialogs work with the mouse. The user can move the lines between the panels, and the app saves the sizes. The editor has line numbers and SQL colors. The colors are always One Dark, also on a light terminal. The user asked for this on 2026-12-24. The name badge, the segments of the status line, the highlighted current line, the kind of each suggestion and the logo in empty Results follow resterm. The icons come from a Nerd Font, and `DBTERM_ICONS=off` removes them.

The status bar shows the workspace and the current connection. A long message can take their place until the next key.
If a run changed the database (MySQL) or the search path (PostgreSQL) of the session, the status bar shows the new value directly after the connection: `shop (mysql) → final_two`. This part, `READ-ONLY`, `TX open` and the number of changes are always visible.
The Schema panel shows only the database of the current connection. It never shows the other connections.
A read-only connection shows `READ-ONLY`.
If the terminal is smaller than 80 x 20, the app shows a message that asks for a larger window.

## 4. Workspaces

- A workspace is a folder. `dbterm` opens the current folder. `dbterm <folder>` opens that folder.
- `dbterm query.sql` opens the folder of the file, and then opens the file. The focus is in the editor.
- `dbterm app.db` opens the current folder with a temporary connection to that SQLite file. The app identifies SQLite by the file header.
- One workspace is open at a time. `ctrl+o` shows recent workspaces and lets the user switch.
- A switch asks about unsaved files, pending changes and open transactions. Then it closes all connections, and connects again to the current one.
- The connections and the tabs without a file are global: they are the same in all workspaces. The user asked for this on 2026-12-23.
- Two windows can be open. If both change one tab without a file, both texts stay.

### Files

| Location | Content | Share with Git |
|---|---|---|
| `<user config>/dbterm/connections.toml` | Connections without passwords, default connection, `max_rows` | No |
| `<user config>/dbterm/state.json` | Recent workspaces. For each one: open files, active file, cursors, chosen connections. For all: the text of tabs without a file | No |
| `<user config>/dbterm/history/<workspace hash>.jsonl` | Time, connection, SQL, duration, error | No |

`<user config>` is the folder that Go returns from `os.UserConfigDir()`. On Windows it is `%AppData%`.
The app creates `connections.toml` when the user saves a connection, or one time from the `.dbterm/workspace.toml` files of older versions. It keeps the connection of each file: a workspace with a different default keeps its own.

```toml
default = "shop"
max_rows = 1000

[[connection]]
name = "shop"
driver = "postgres"      # postgres, mysql or sqlite
host = "localhost"
port = 5432
user = "app"
database = "shop"
tls = "prefer"           # disable, prefer or require
read_only = false

[[connection]]
name = "local"
driver = "sqlite"
path = "C:/data/app.db"  # a relative path starts at the open workspace
```

The app connects to the current connection when it opens a workspace, and when the user changes the tab or the connection. Without a stored password, it waits for the user. It never connects because of a change in the text, and it does not open a SQLite file on a network path by itself.

## 5. SQL files

- The Files panel shows all `.sql` files in the workspace, in folders. It skips folders that start with a dot, `node_modules`, `AppData`, `go/pkg`, and folders that it cannot read. `f5` loads the list again.
- The user can create, open, edit and save files. Each open file has a tab. A dot shows unsaved text. A new tab needs no file: the user can run its SQL at once, and the first save asks for the name. The app keeps its text for the next start.
- The editor has undo and redo. The Bubbles text area has neither, so the app keeps text snapshots.

### The text must stay the same

- The app keeps the line endings (LF or CRLF) and the byte order mark of the file.
- The text area changes tabs to spaces. The app shows each tab as `→ ` (it holds the character `⿻`) and changes it back when it saves or runs.
- A save writes a temporary file, and then renames it over the original.
- If another program changed the file, the app asks before it replaces the file.
- If the user opens a file again that has a tab, the app reads it again. A clean tab gets the new text and a new undo history. A tab with unsaved text stays, and a message tells that the file is different.
- Some files cannot stay exact in the editor. The limit is 10,000 lines, valid UTF-8, one line-ending style, and no `⿻` in the text.
- The app does not open those files for edits. The user can still run them as a file.

### Connection of a file

The app uses the first match:

1. The `-- @conn <name>` comment before the first statement of the file.
2. The connection that the user picked for this file with `ctrl+t`.
3. The SQLite file of the command line, or else the `default` connection.

The app looks at all comments before the first statement. If a line of a comment there starts with `@conn` in a different form, or if two of them have different names, the app shows an error and runs nothing.
The start is the first letter or digit, with the `@` before it. Thus `--- @conn x` and `-- @connection x` are errors, and `me@conn.example` is not. `-- -- @conn x` is switched off and counts as no comment.

This connection is the current connection. If no file is open, the current connection is the last one that the user picked, or `default`.
If the user goes to a tab with a different connection, the Schema panel changes to that database.
If a file has `@conn`, `ctrl+t` does not replace it. The app shows a message that tells the user to change the comment.
If that `@conn` is not valid or names an unknown connection, `ctrl+t` opens the list, so that the user can add the connection. A pick then shows the message.

If there is no match, the app shows the connection list. If `@conn` or a saved choice names an unknown connection, the app shows an error and runs nothing.

## 6. Run SQL

| Action | Key | What runs |
|---|---|---|
| Run selection | `ctrl+r` with a selection | Exactly the selected text. It can contain many statements. |
| Run statement | `ctrl+r` without a selection | The full statement at the cursor, also if it has many lines |
| Run line | `ctrl+l` | The full statements with a part on the current line |
| Run file | `f5` in the editor | All text in the tab, with unsaved edits |
| Run file from the panel | `r` in the Files panel | The file on disk, without a tab |

`ctrl+enter` does the same as `ctrl+r`, in terminals that send this key.
Outside the editor, these keys run nothing. The app shows "Go to the editor first (alt+3)". In Files and Schema, `f5` loads the panel again.

### Rules

- If the cursor is on a blank line between statements, nothing runs. The app shows "No statement at the cursor".
- `ctrl+l` runs the full statements that have a part on the line. It never runs a part of a statement. The user asked for this on 2026-12-23.
- A run from the Files panel asks first. The question shows the file, the connection and the number of statements **(call)**.
- Statements run in order. The run stops at the first error. The app shows the statement number and the line, and moves the cursor there.
- If a PostgreSQL statement fails in a transaction that the same run started, the app rolls the transaction back. A transaction of an earlier run stays, and the user decides.
- Earlier statements stay committed after an error, unless a transaction is open: from a `BEGIN` in the file, or from an earlier run.
- Each statement has its own result. `[` and `]` move between results. The app keeps the last 50.
- One run is active on each connection. `esc` in the Results panel, or `alt+x` anywhere, cancels it. The same keys cancel a write, an export and the load of a table.
- If the current connection has no work, `alt+x` cancels the run, the write or the export of a different connection, and the message names it. One key press cancels one thing.

### Statement split

The app finds statement ends with a small scanner. It ignores semicolons in:

- string and identifier quotes
- line comments and block comments, with nested block comments in PostgreSQL
- PostgreSQL dollar quotes such as `$body$`
- SQLite trigger bodies
- PostgreSQL `BEGIN ATOMIC` bodies of functions and procedures

It supports the MySQL `DELIMITER` command.

### Session

- Each connection keeps one session for user SQL. Thus `BEGIN`, `SET` and temporary tables work between runs.
- The status bar shows `TX open` after `BEGIN`, until `COMMIT` or `ROLLBACK`.
- If the user quits with an open transaction, the app asks. If the user continues, the transaction rolls back.
- After a statement that can change the database or the search path, the app asks the session for the value and compares it with the value at the start.
- If the app has an internal error during a run, the run ends with that error, and the app opens a new session.
- If the session is lost, the app opens a new one and shows "Session restarted. Open transaction is lost."
- The schema tree uses other connections from the pool.

### Cancel

- PostgreSQL: the app sends a cancel request, and the session stays open.
- MySQL: the app sends `KILL QUERY <id>` from a second connection. The driver would close the session if the app cancelled the context.
- SQLite: the app and the driver interrupt the query.
- If a server does not stop the statement in 5 seconds, the app closes the session.
- If a cancelled statement can have changed data, the message tells the user to check it.

### Result size

- A query result keeps the first `max_rows` rows. The default is 1,000. The status shows "first 1000 rows".
- After that limit, the app cancels the query only if it starts with `SELECT` and no transaction is open.
- On PostgreSQL and MySQL, the app also asks the server if the `SELECT` calls a function that can write. If yes, or in doubt, it reads and discards the remaining rows.
- In all other cases, the app reads the remaining rows and discards them. A cancel could undo a write such as `UPDATE ... RETURNING`.
- The table view loads pages of 200 rows with `LIMIT` and `OFFSET`, in primary key order.

## 7. Schema and results

- The Schema panel shows one database: the database of the current connection. Its title is the connection name and the driver.
- It does not show other connections, or other databases on the same server. PostgreSQL and MySQL connections must name a database.
- Before the first connect, the panel shows "Press enter to connect".
- `ctrl+t` opens the connection list. There the user picks, adds, edits or deletes a connection.
- The schema tree shows schemas, tables, views, columns, indexes and foreign keys. Only PostgreSQL has a schema level. `f5` loads the tree again, if the connection is open.
- `enter` on a table opens its data. `i` opens its structure: columns, types, null rule, default, keys and indexes.
- NULL shows as a dim `NULL`. Binary data shows as `<binary 1.2 KB>`.
- Newlines in a cell show as `↵`. Control characters never reach the terminal, because they can change the screen.
- The grid is a closed box with lines between the columns and between the rows. Only the current cell has a background. Nothing is drawn after its right line. A panel of less than 6 lines has no top and bottom line. The user can drag a line, or press `-` and `+`, to change the width. The width stays for the next result with the same columns.
- `enter` on a cell opens the full value. `y` copies the cell.
- `x` exports the result to CSV or JSON. If the last result of a run is a `SELECT` that is not complete, the app runs it again without the row limit. For other results, it exports the rows that it has.
- The SQLite driver changes the text of date columns. The table view reads these columns with `CAST(... AS TEXT)` to show the stored text. Results of user SQL show the driver format.

## 8. Edit rows

Rows are editable only if all of these are true:

- The connection is not read-only.
- The result comes from one table: the table view, or the last result of a run that is a `SELECT` with plain columns or `*`, and without join, group, distinct or union.
- The table has a primary key, and the result contains all primary key columns.

Otherwise the status bar gives the reason.

| Key | Action |
|---|---|
| `e` | Edit the cell |
| `n` | Set the cell to NULL |
| `a` / `d` | Add a row / mark a row for deletion |
| `u` | Undo the last pending change |
| `p` | Preview the SQL |
| `w` | Show the preview, then write after a confirm |

One write is one transaction:

1. Read each changed or deleted row again by its primary key.
2. If a row is missing, or an original value is different, roll back and show the row.
3. Run each `UPDATE`, `INSERT` and `DELETE` with parameters. Each `UPDATE` and `DELETE` must change exactly one row.
4. Commit. If any step fails, roll back. The pending changes stay on the screen.

The app refuses a write while the user has an open transaction. The user can set a binary cell to NULL, but cannot type a value.

## 9. Safety

- Passwords go in the operating system credential store. If the store is not available, the app asks for the password in each session.
- The credential key contains driver, host, port, user and database, and not the connection name. Thus a workspace from another person cannot send your password to a different server.
- The connection form refuses a host that contains `://` or `@`, because such a text can have a password. A connect with such a host gives an error without the text of the host.
- Errors and history never contain connection strings or passwords. History does contain the SQL text that the user runs.
- Read-only connections: PostgreSQL uses `default_transaction_read_only`, MySQL uses `SET SESSION TRANSACTION READ ONLY`, and SQLite opens the file with `mode=ro`.
- Read-only mode prevents accidents. A PostgreSQL or MySQL user can switch it off with SQL. For full protection, use a database user without write rights.
- A missing SQLite file is an error. The app does not create an empty database.

## 10. Keys

| Key | Action |
|---|---|
| `alt+1` to `alt+4` | Go to Schema, Files, Editor or Results |
| `f6`, or `tab` outside the editor | Go to the next panel |
| `f7` / `f8` | Make the panel smaller or larger |
| `ctrl+b` | Hide or show the side bar |
| `ctrl+s` / `ctrl+n` | Save / new SQL tab |
| `alt+n` | New SQL tab, connection or folder |
| `alt+c` / `alt+r` | Commit / roll back the open transaction |
| `f9` | Disconnect |
| `ctrl+pgup` / `ctrl+pgdown` | Previous / next tab |
| `alt+w` | Close the tab |
| `ctrl+z` / `ctrl+y` | Undo / redo |
| shift + arrows, `ctrl+g` | Select / select all |
| `ctrl+t` | Connection list: pick, add, edit or delete |
| `ctrl+o` | Switch workspace, or open a folder |
| `ctrl+space` | Autocomplete |
| `alt+h` | History |
| `alt+x` | Cancel the active query, write, export or table load |
| `f1`, or `?` outside the editor | Help. `f1` does not work in a dialog. |
| `ctrl+q` | Quit |
| `ctrl+r`, `ctrl+enter`, `ctrl+l`, `f5` | Run (section 6), in the editor |
| `f5` | Load again, in Files and Schema |
| `ctrl+left` / `ctrl+right` | Move one word, in the editor. With shift, select |
| `ctrl+backspace` / `ctrl+delete` | Delete the word before / the next word, in the editor |
| `ctrl+c` / `ctrl+v` | Copy the selection / paste, in the editor |
| `enter`, `i`, `y`, `x` | Open, structure, copy the cell, export |
| `[` / `]`, `esc` | Previous or next result, cancel, in Results |
| `r` | Run a file, in Files |
| `e`, `n`, `a`, `d`, `u`, `p`, `w` | Row edits (section 8) |

The connection list, the connection form and the text area of the editor have more keys. The help shows them all.

Autocomplete opens while the user types, and with `ctrl+space`. `tab` and `enter` accept. If the typed text is already a full name, and the user selected nothing, `enter` makes a new line. It opens after two letters, in upper or lower case. It offers SQL keywords, types, functions, tables and views, and the columns of tables in the current statement. `schema.` offers the tables of a PostgreSQL schema, and `alias.` offers the columns of a table. It offers nothing in a string or a comment. It puts reserved words in quotes, and it does not open a connection.

## 11. Structure

| Package | Job | Depends on |
|---|---|---|
| `internal/sqltext` | Split and classify SQL. No I/O. | nothing |
| `internal/workspace` | Workspace file, SQL files, state, history | nothing |
| `internal/db` | Connections, sessions, schema, row writes, passwords | `sqltext` |
| `internal/ui` | Bubble Tea screens | all of the above |

Database work runs in Bubble Tea commands, so the screen never blocks.

## 12. Tests

- `sqltext` and `workspace` have plain unit tests.
- One shared test set runs on all three databases. SQLite always runs. PostgreSQL and MySQL run in Docker.
- UI tests send key messages to the model and check the view text.

## 13. Left to the builder

Colors, spacing, icons, exact message text where this document gives none, and private function names.
