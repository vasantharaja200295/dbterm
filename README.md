# dbterm

dbterm is a database tool for the terminal. It works with PostgreSQL, MySQL and SQLite.
You can run SQL from `.sql` files, look at the schema and the table data, edit rows and export results.
The window must be 80 x 20 or larger.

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
| `dbterm query.sql` | Open the folder of the file, then the file |
| `dbterm app.db` | Open the current folder with a temporary connection to this SQLite file |

With a SQLite file, the app does not restore or save the open tabs.

Press `f1` for all keys. Outside the editor, `?` also shows the help.

## First connection

1. Press `ctrl+t`.
2. Press `a`.
3. Enter the values. `left` and `right` change a choice.
4. Press `ctrl+t` to test the connection.
5. Press `enter` to save.

The app saves the password in the credential store of the system, not in a file.
If the store is not available, the app asks for the password in each session.
For PostgreSQL, the app does not read the `PG*` variables or `.pgpass`.

The app does not connect when it starts. It connects when you run SQL, or when you press `enter` in the Schema panel.

## Workspace file

A workspace is a folder. Its connections are in `.dbterm/workspace.toml`.
The file has no passwords, so you can put it in Git.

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
path = "data/app.db"     # from the workspace folder
```

The app does not accept an unknown key in this file.

## Connection of a file

A comment before the first statement of a file selects its connection:

```sql
-- @conn shop
SELECT * FROM orders;
```

Without this comment, the file uses your choice from `ctrl+t`, or else `default`.
If `@conn` names an unknown connection, the app runs nothing.

## Run SQL

| Key | What runs |
|---|---|
| `ctrl+r` or `ctrl+enter` | The selection, or else the statement at the cursor |
| `ctrl+l` | The current line |
| `f5` | All text of the tab, also text that is not saved |
| `r` in Files | The file on disk |
| `alt+x`, or `esc` in Results | Cancel |

Some terminals do not send `ctrl+enter`.

A run stops at the first error. Earlier statements stay committed, if the file has no transaction of its own.
`[` and `]` show the other results. The app keeps the last 50 results of a run.
A result shows the first `max_rows` rows.
`ctrl+space` completes keywords, table names and column names.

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

## Safety rules

- The app asks before it runs one line of a longer statement.
- The app asks before it runs a file from the Files panel.
- The app asks before an action loses unsaved text, row changes or an open transaction.
- A save asks before it replaces a file that changed on disk.
- A stored password goes only to the same driver, host, port, user and database.
- A missing SQLite file is an error. The app does not make an empty database.
- `read_only = true` stops row edits, and the database session does not accept writes.

## Files that the app writes

| File | Content |
|---|---|
| `<workspace>/.dbterm/workspace.toml` | Connections, only after you save one |
| `<config>/dbterm/state.json` | Recent workspaces, open tabs, cursors, chosen connections |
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

1. A save from the connection form removes the comments of `workspace.toml`. If the file changed on disk, start dbterm again.
2. The table view does not show changes of an open transaction in your session. It does not see limits that you set in the session (read-only, `SET ROLE`).
3. Typing is slow in long files: up to about 0.1 s for each key at 2,000 lines, and 0.55 s at 10,000 lines. There are no syntax colors.
4. The history file has the SQL that you run, also passwords in SQL such as `CREATE USER`.
5. MySQL: after `CALL`, `SET`, `EXECUTE`, `COMMIT` or `ROLLBACK`, a separate run of `SHOW WARNINGS`, `SHOW ERRORS` or `ROW_COUNT()` gives a wrong result. The same occurs after DDL inside a transaction. In one script the results are correct.
6. MySQL: `ZEROFILL`, and `FLOAT` and `DOUBLE` with fixed decimals, show without the extra zeros. The export has the same text.
7. CSV: NULL and an empty string look the same. Use JSON if this matters. A spreadsheet program can read a text that starts with `=`, `+`, `-` or `@` as a formula.
8. Row edits need a primary key in the table and in the result. The app refuses views, results of more than one table and binary values (you can only set them to NULL). It refuses MySQL tables without transactions. It refuses a MySQL key with a `TIMESTAMP`, except if `time_zone` is UTC or a fixed offset. For a `SELECT` result, PostgreSQL before version 12 needs `SET extra_float_digits = 1`.
9. In PostgreSQL and MySQL, a table without a primary key has no fixed order. Thus a page can repeat or miss a row.
10. The row limit: the app reads a `SELECT` that calls a function that writes to its end. It does not detect a view that calls such a function.
11. Read-only mode prevents accidents and is not a protection. Use a database user without write rights.
12. TLS `prefer` and `require` do not check the certificate of the server.
13. SQLite dates in a `SELECT` result show in the format of the app. The table view shows the stored text. An export has the stored text for a table, and for a `SELECT` that the app runs again.
14. SQLite: foreign keys are on. Thus a script that makes a new table, copies the rows and drops the old table can delete rows of other tables through `ON DELETE CASCADE`. Run `PRAGMA foreign_keys = OFF` before such a script.

## Tests

```sh
go test ./...
```

This runs the unit tests and the SQLite tests.
The PostgreSQL and MySQL tests use the databases of `compose.yaml` (ports 55432 and 53306). You need Docker.

```sh
docker compose up -d --wait
DBTERM_TEST_DOCKER=1 go test ./...
docker compose down
```

In PowerShell, set the variable with `$env:DBTERM_TEST_DOCKER = "1"`.
