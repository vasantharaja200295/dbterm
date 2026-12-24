# dbterm

dbterm is a database tool for the terminal. It works with PostgreSQL, MySQL and SQLite.
You can run SQL from `.sql` files, look at the schema and the table data, edit rows and export results.
The window must be 80 x 20 or larger.

![An SQL file with its result, the schema, and the file list](docs/images/query.png)

| | |
|---|---|
| ![Row edits](docs/images/edit.png)<br>**Row edits:** a changed cell and a row to delete, before you write them | ![Autocomplete list](docs/images/complete.png)<br>**Autocomplete:** the columns of the table |

The screenshots show sample data in the [bebo](https://github.com/vasantharaja200295/bebo) terminal.

## Build

You need Go 1.26 or later. You do not need a C compiler.

```sh
go build
```

This makes the program file `dbterm` (`dbterm.exe` on Windows).

## Start

| Command | Result |
|---|---|
| `dbterm` | Open the current folder as a workspace |
| `dbterm <folder>` | Open this folder as a workspace |
| `dbterm query.sql` | Open the folder of the file, then the file in the editor |
| `dbterm app.db` | Open the current folder with a temporary connection to this SQLite file |

With a SQLite file, the app does not restore or save the open tabs.

Press `f1` for all keys. Outside the editor, `?` also shows the help.

## Screen

- The side bar has the tables of the current connection at the top, and the `.sql` files below.
- Each open file has a tab. `✕` closes it, and `●` shows unsaved text.
- The line above the status line shows the keys of the active panel.

You can use the mouse or the keys:

| Mouse | Keys | Action |
|---|---|---|
| Click a panel | `alt+1` to `alt+4`, `f6`, or `tab` outside the editor | Go to the panel |
| Click a table or a file | `enter` | Show the rows, or open the file |
| Click `▸` | `right` | Show the columns of a table |
| Drag the line between two panels | `f7` / `f8` | Change the size of the panel |
| Click a tab | `ctrl+pgup` / `ctrl+pgdown` | Change the tab |
| Double click a cell | `enter` in Results | Show the full value |
| Drag the line of a column | `-` / `+` in Results | Change the width of the column |
| Double click the line of a column | | Fit the column to its values |
| Drag in the text | `shift` and the arrows | Select text |
| | `ctrl+b` | Hide or show the side bar |

**New** in the top bar (`alt+n`) makes an SQL tab or a connection, or opens a folder.
A new SQL tab needs no file. You can run its SQL at once. The first `ctrl+s` asks for the file name. The app keeps the text of such a tab for the next start.

`ctrl+c`, `ctrl+x` and `ctrl+v` copy, cut and paste. Without a selection, they take the line. `ctrl+a` selects all.

The app saves the sizes of the panels. To select text with the terminal itself, hold `shift` in most terminals.

The colors are One Dark. The app also sets the background of the terminal while it runs.
The icons need a Nerd Font in the terminal. Without one, set the variable `DBTERM_ICONS` to `off`.

## First connection

1. Press `ctrl+t`.
2. Press `a`.
3. Enter the values. `left` and `right` change a choice.
4. Press `ctrl+t` to test the connection.
5. Press `enter` to save.

The app saves the password in the credential store of the system, not in a file.
If the store is not available, the app asks for the password in each session.
For PostgreSQL, the app does not read the `PG*` variables or `.pgpass`.

The app connects to the current connection when it starts, and when you change the tab or the connection.
If it has no stored password, it waits for your click or `enter` in the Schema panel. It does not connect by itself to a SQLite file on a different computer.

`f9`, or `x` in the connection list, disconnects. The app then connects again only when you ask for it.

## Workspaces and connections

A workspace is a folder with your `.sql` files. The open files and the history belong to the workspace.
The connections and the tabs without a file are global: they are the same in all workspaces.

The connections are in `<config>/dbterm/connections.toml`. The file has no passwords.
Older versions had them in `<workspace>/.dbterm/workspace.toml`. At the first start, the app copies them from the current and the recent workspaces.
It does not change the old files, and does not read them again. If two connections have the same name, the second one gets the name of its folder, for example `shop (reports)`. A `-- @conn shop` comment then uses the first one.

The file list does not show `node_modules`, `AppData`, `go/pkg`, and folders that start with a dot or `$`.
Press `ctrl+o` to open a different folder.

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

The app does not accept an unknown key in this file.

## Connection of a file

A comment before the first statement of a file selects its connection:

```sql
-- @conn shop
SELECT * FROM orders;
```

Without this comment, the file uses your choice from `ctrl+t`, or else `default`.
If you start dbterm with a SQLite file, that file takes the place of `default`.

The app reads all comments before the first statement. Only this form is valid: `-- @conn name`.
The app runs nothing from the file, and shows the reason, if:

- a line of a comment there starts with `@conn` in a different form, for example `/* @conn shop */`, `-- @conn: shop`, `-- @Conn shop`, `--- @conn shop` or `-- @connection shop`. Marks and spaces before `@conn` do not count
- two of these comments have different names
- the comment, or your saved choice, names an unknown connection

To switch the comment off, write `-- -- @conn shop`. A comment after the first statement has no effect.

`USE` in MySQL and `SET search_path` in PostgreSQL stay active for all later runs on that connection.
If a run changed the database or the search path, the status bar shows the new value, for example `shop (mysql) → final_two`.

## Run SQL

| Key | What runs |
|---|---|
| `ctrl+r` or `ctrl+enter` | The selection, or else the statement at the cursor |
| `ctrl+l` | The full statements that have a part on the current line |
| `f5` | All text of the tab, also text that is not saved |
| `r` in Files | The file on disk |
| `alt+x`, or `esc` in Results | Cancel the run, the write, the export or the load of a table |

`ctrl+r`, `ctrl+l` and `f5` run SQL only in the editor. In Files and Schema, `f5` loads the panel again.
If the current connection has no work, `alt+x` cancels the work of a different connection. The message names it.
Some terminals do not send `ctrl+enter`.

A run stops at the first error. Earlier statements stay committed, if no transaction is open.
If the file has a `BEGIN`, or an earlier run left a transaction open, they wait in that transaction for your `COMMIT` or `ROLLBACK`.
`[` and `]` show the other results. The app keeps the last 50 results of a run.
A result shows the first `max_rows` rows.
The list of keywords, types, functions, tables and columns opens after two letters, in upper or lower case. `tab` or `enter` accepts, and `esc` closes it. If the typed name is already full, `enter` makes a new line. `ctrl+space` opens it at each place.

While a transaction is open, the top bar has **Commit** (`alt+c`) and **Roll back** (`alt+r`). New tables show in the Schema panel after the commit.
In PostgreSQL, an error in a transaction blocks all later statements until a rollback. If the failed run started the transaction, the app rolls it back. If an earlier run started it, you decide.

## Row edits

Open a table with `enter` in the Schema panel, or run a `SELECT` from one table.

| Key | Action |
|---|---|
| `e` | Edit the cell |
| `n` | Set the cell to NULL |
| `a` / `d` | Add a row / mark a row for deletion |
| `u` | Undo the last change |
| `p` | Show the SQL |
| `w` | Show the SQL, then write after a confirm |

One write is one transaction. If a row changed after you read it, the app writes nothing.

## Export

Press `x` in the Results panel. Select CSV or JSON, then give a path.
A table exports all its rows.
If a `SELECT` result is not complete, the app can run the last `SELECT` again without the row limit.
JSON has all values as strings, also numbers and booleans. NULL is `null`.

## Safety rules

- `ctrl+l` never runs a part of a statement.
- The app asks before it runs a file from the Files panel.
- The app asks before an action loses unsaved text, row changes or an open transaction.
- A save asks before it replaces a file that changed on disk.
- If you open a file again that changed on disk, the tab shows the new text. A tab with unsaved text keeps its text.
- The connection form does not accept a host with `://` or `@`, because such a text often has a password.
- A stored password goes only to the same driver, host, port, user and database.
- A missing SQLite file is an error. The app does not make an empty database.
- `read_only = true` stops row edits, and the database session does not accept writes.

## Files that the app writes

| File | Content |
|---|---|
| `<config>/dbterm/connections.toml` | Connections, only after you save one or the app copies them from an older version |
| `<config>/dbterm/state.json` | For each recent workspace: open files, cursors and chosen connections. For all: panel sizes, and the text of tabs without a file |
| `<config>/dbterm/history/<hash>.jsonl` | The SQL that you ran |
| Your `.sql` files | Only when you save |
| Export files | At the path that you give |

`<config>` is:

- Windows: `%AppData%`
- macOS: `~/Library/Application Support`
- Linux: `$XDG_CONFIG_HOME`, or `~/.config`

During a write, the app makes a temporary file `.dbterm-*.tmp` in the same folder.
If `state.json` is damaged, the app renames it to `state.json.bad`.
Passwords are in Windows Credential Manager, the macOS Keychain or the Linux Secret Service.

## Limits

1. A save from the connection form removes the comments of `connections.toml`. If the file changed on disk, for example in a second window, start dbterm again.
2. The table view does not show changes of an open transaction in your session. It does not see limits that you set in the session (read-only, `SET ROLE`).
3. Typing is slow in long files: up to about 0.1 s for each key at 2,000 lines, and 0.55 s at 10,000 lines.
4. The history file has the SQL that you run, also passwords in SQL such as `CREATE USER`. The app writes it at the end of a run, with the last 50 statements of the run. The file grows without a limit.
5. MySQL: after `USE`, `SET`, `CALL`, `EXECUTE`, `XA`, `COMMIT`, `ROLLBACK` or `DROP DATABASE`, a separate run of `SHOW WARNINGS`, `SHOW ERRORS`, `ROW_COUNT()` or `FOUND_ROWS()` can give a wrong result. In a transaction, the same occurs after most other statements. `SELECT`, `INSERT`, `UPDATE`, `DELETE`, `REPLACE` and `SHOW` are correct. In one script the results are correct.
6. MySQL: `ZEROFILL`, and `FLOAT` and `DOUBLE` with fixed decimals, show without the extra zeros. The export has the same text.
7. CSV: NULL and an empty string look the same. Use JSON if this matters. A spreadsheet program can read a text that starts with `=`, `+`, `-` or `@` as a formula.
8. Row edits need a primary key in the table and in the result. The app refuses views, results of more than one table and binary values (you can only set them to NULL). It refuses temporary tables and MySQL tables without transactions. It refuses a MySQL key with a `FLOAT`. It refuses a MySQL key with a `TIMESTAMP`, except if `time_zone` is UTC or a fixed offset. For a `SELECT` result, PostgreSQL before version 12 needs `SET extra_float_digits = 1`.
9. In PostgreSQL and MySQL, a table without a primary key has no fixed order. Thus a page can repeat or miss a row.
10. The row limit: the app reads a `SELECT` that calls a function that writes to its end. It does not detect a view that calls such a function.
11. Read-only mode prevents accidents and is not a protection. Use a database user without write rights.
12. TLS `prefer` and `require` do not check the certificate of the server.
13. SQLite dates in a `SELECT` result show in the format of the app. The table view shows the stored text. An export has the stored text for a table, and for a `SELECT` that the app runs again.
14. SQLite: foreign keys are on. Thus a script that makes a new table, copies the rows and drops the old table can delete rows of other tables through `ON DELETE CASCADE`. Run `PRAGMA foreign_keys = OFF` before such a script, outside a transaction.
15. MySQL: a `CALL` shows only its first result.

## Tests

```sh
go test ./...
```

This runs the unit tests and the SQLite tests.
The PostgreSQL and MySQL tests use the databases of `compose.yaml` (ports 55432 and 53306). You need Docker.

```sh
docker compose up -d --wait
DBTERM_TEST_DOCKER=1 go test -p 1 ./...
docker compose down
```

`-p 1` is necessary, because the packages use the same servers.
In PowerShell, set the variable with `$env:DBTERM_TEST_DOCKER = "1"`.
