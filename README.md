# dbterm

dbterm is a database tool for the terminal. It works with PostgreSQL, MySQL, SQLite and MongoDB.
You can run SQL from `.sql` files, look at the schema and the table data, edit rows and export results.
With a MongoDB connection, the screens change: you work with documents, pipelines and a JavaScript shell. See [MongoDB](#mongodb).
For all databases, **Diagram** in the top bar shows an [ER diagram](#er-diagram).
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
| `dbterm query.sql` | Open the folder of the file, then the file in the editor. This also works with a `.js` file |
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

The app starts with the home screen. It shows your saved connections, and connects to nothing before you pick one. `esc` goes on without a connection.
`alt+0`, or a click on the name `dbterm` at the top left, shows the home screen again. If you start the app with a file, there is no home screen.

The app has one current connection. Only you change it: on the home screen, or with `ctrl+t`. A file or a tab never changes it.
The tab of a MongoDB collection stays open after a change, and still shows its own connection.
If the connection has no stored password, the app waits for your click or `enter` in the Schema panel. It does not connect by itself to a SQLite file on a different computer.

If a connect fails, a short message shows at the top right. Press `i` in the Schema panel or on the home screen for the full error.

`f9`, or `x` in the connection list, disconnects. The app saves your files and shows the start screen. It then connects again only when you ask for it.

## Workspaces and connections

A workspace is a folder with your `.sql` files. The open files and the history belong to the workspace.
The connections and the tabs without a file are global: they are the same in all workspaces.

The connections are in `<config>/dbterm/connections.toml`. The file has no passwords.
Older versions had them in `<workspace>/.dbterm/workspace.toml`. At the first start, the app copies them from the current and the recent workspaces.
It does not change the old files, and does not read them again. If two connections have the same name, the second one gets the name of its folder, for example `shop (reports)`.

The file list does not show `node_modules`, `AppData`, `go/pkg`, and folders that start with a dot or `$`.
Press `ctrl+o` to open a different folder.

```toml
default = "shop"
max_rows = 1000

[[connection]]
name = "shop"
driver = "postgres"      # postgres, mysql, sqlite or mongodb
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

[[connection]]
name = "docs"
driver = "mongodb"
uri = "mongodb://localhost:27017/shop?authSource=admin"  # without a login
user = "app"
ssh = "me@gateway"       # optional; also ssh_key and proxy
```

The app does not accept an unknown key in this file.

## Connection of a file

A file runs on the current connection. You can open each file with each connection. An `.sql` file does not run on MongoDB, and a `.js` file runs only there.

A comment before the first statement tells for which connection a file is:

```sql
-- @conn shop
SELECT * FROM orders;
```

If you run this file on a different connection, the app asks first. The comment never changes the connection.
In a `.js` file, write `// @conn shop`.

The app reads all comments before the first statement. Only the form `-- @conn name` is valid. The app runs nothing from the file, and shows the reason, if:

- a line of a comment there starts with `@conn` in a different form, for example `/* @conn shop */`, `-- @conn: shop`, `-- @Conn shop`, `--- @conn shop` or `-- @connection shop`. Marks and spaces before `@conn` do not count
- two of these comments have different names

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

## MongoDB

### Connection

In the connection form, set the driver to `mongodb`. Paste the address in **Address**, for example `mongodb+srv://user:password@cluster0.example.net/shop`.
The form moves the user and the password to their fields at once. The password goes to the credential store, and never to a file.

- **Login:** the default is SCRAM. X.509, LDAP and AWS keys also work.
- **TLS:** `default` does what the address says. `require` checks the certificate, and `insecure` does not.
- **SSH server:** dbterm uses the SSH agent or your key files. The server must be in `known_hosts`, so connect one time with `ssh` first.
- **Proxy:** SOCKS5 or HTTP, without a login.

The Schema panel shows the databases with their collections. It does not show `admin`, `config` and `local`, except if the address names one of them.

You work with MongoDB as with SQL: the code is in the editor, and the result is below it.
A click on a collection, or `enter`, shows its documents below the editor. There you can filter (`/`), add (`a`), edit (`e`) and delete (`d`) documents.

These keys work in all panels, except while you type in the editor or in a filter:

| Key | Action |
|---|---|
| `a` | Add a document to the collection |
| `n` / `N` | Form for a new collection / a new database |
| `D` | Drop the collection or the database. You must type its name |
| `R` / `i` | Rename / show the sizes |
| `m` / `P` | Diagram / performance of the server |
| `b` | All databases with their sizes |

### Databases tab

`b` shows all collections with their sizes. `enter` opens a collection, and `s` opens the shell. `N` makes a database, and `n` a collection.
The form also makes time series, capped and clustered collections, and views. MongoDB has no empty database, so the form asks for the first collection too.

### Collection tab

`t`, or the button **More…**, opens the collection in its own tab with all its parts.

`f3`, or `1` to `5`, changes the part. `/` goes to the filter, and `f4` shows Project, Sort, Collation, Hint, Skip, Limit and Max time.
You can write a filter as in the shell, for example `{ created: { $gt: new Date(Date.now() - 864e5) } }`.

| Part | What you can do |
|---|---|
| Documents | See them as a list, as JSON or as a table (`v`). Edit a value (`enter`) or a document (`e`). Add (`a`), clone (`c`) and delete (`d`). Change (`U`) or delete (`X`) all documents of the filter. See the query plan (`p`), and get the query as code for 8 languages (`g`). Export (`x`) and import (`I`) |
| Aggregations | Add stages (`a`), move them, and switch them off. The lower box shows the documents after the selected stage. `ctrl+r` runs the full pipeline. `w` makes a view |
| Schema | See the types and the values of each field in a sample of 1000 documents. `f` adds a value to the filter |
| Indexes | See the size and the use of each index. Create (`a`), hide (`h`) and drop (`d`) |
| Validation | Write rules (`e`), or generate them from a sample (`g`). `t` finds documents that fail |

`s` saves a query or a pipeline with a name. In a collection tab, `ctrl+s` does the same. Below the editor, `ctrl+s` always saves your file. `alt+h` shows the saved and the recent ones.
`a` adds a document, and `e` edits one. The form shows each field with its name, type and value:

| Key | Action |
|---|---|
| `tab` | Next cell. After the last value, it adds a field |
| `space` on a type | List of the types |
| `ctrl+n` / `ctrl+o` | Add a field after this one / in the object or array |
| `ctrl+d` | Delete the field |
| `ctrl+t` | Show the document as a text, and back |
| `ctrl+s` | Save |

In the text, a number such as `5` is an int. Write `Double(5)`, `Long("5")` or `Decimal128("5")` for a different type. An array adds more than one document.
A document with more than 400 fields opens as a text.

### Shell

A tab with a MongoDB connection is a shell for JavaScript with the functions of `mongosh`. All run keys are the same as for SQL.
The variables stay until you disconnect. `use shop` and `show dbs` also work.

```js
// @conn docs
const week = new Date(Date.now() - 7 * 864e5)
db.orders.find({ created: { $gt: week } }).sort({ total: -1 }).limit(10)
```

There is no `CREATE TABLE`: a database and a collection start to exist with the first document.

```js
use shop
db.users.insertOne({ name: "Meera", age: 28 })
db.users.updateOne({ name: "Meera" }, { $set: { age: 29 } })
db.users.createIndex({ name: 1 })
```

The Files panel shows `.mongodb` files, and `.js` files that are empty or have a command for MongoDB. Below a folder with `package.json`, it shows only names such as `seed.mongodb.js`, because the other files are a part of a program.

### Performance

The tab shows the operations, the network and the busy collections, with one read each second. `K` stops an operation. The user needs the rights for `serverStatus`, `top` and `currentOp`.

## ER diagram

Press `alt+m`, or click **Diagram** in the top bar. The arrows select a table, and `enter` opens it. `f` shows all fields, and `x` saves the diagram as an SVG file for the browser.
The lines come from the foreign keys. MongoDB has none, so dbterm finds fields whose values are the `_id` of a different collection. It reads a sample of 100 documents, so a relation can be missing.
With `a` and `d` you add or remove a line. This changes only the diagram, and not the database.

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
- `read_only = true` stops row edits, and the database session does not accept writes. For MongoDB, dbterm permits only a list of commands that read.
- MongoDB: dbterm writes a document only if it did not change after you opened it. It asks before each delete, each change of many documents, and each pipeline with `$out` or `$merge`.
- MongoDB: a preview of a pipeline never runs a stage that writes.

## Files that the app writes

| File | Content |
|---|---|
| `<config>/dbterm/connections.toml` | Connections, only after you save one or the app copies them from an older version |
| `<config>/dbterm/state.json` | For each recent workspace: open files and cursors. For all: panel sizes, and the text of tabs without a file |
| `<config>/dbterm/history/<hash>.jsonl` | The SQL and the shell commands that you ran |
| `<config>/dbterm/mongodb.json` | Saved and recent MongoDB queries, and your changes to diagrams |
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
16. MongoDB: Kerberos and field encryption do not work, because they need a C compiler. Encrypted values show as `encrypted`, and you cannot change them. There is no Atlas Search and no login with a browser.
17. MongoDB shell: there are no sessions, no transactions, no change streams, no `await` at the top level and no `load()`. A whole number is an int, also if the server has a double. The engine puts names such as `"1"` first in a document, and the other editors of the app do not.
18. MongoDB: the app keeps 64 MB of documents at most from one run, one pipeline or one sample.
19. MongoDB: pages use `skip`, so a page can repeat a document if the data changes. Sort by a unique field to prevent this.
20. MongoDB: a CSV file has no types. Use canonical JSON to keep them. An import does not go back after an error.
21. The key of an SSH connection cannot have a passphrase. Add such a key to the SSH agent.

## Tests

```sh
go test ./...
```

This runs the unit tests and the SQLite tests.
The PostgreSQL, MySQL and MongoDB tests use the databases of `compose.yaml` (ports 55432, 53306 and 57017). You need Docker.

```sh
docker compose up -d --wait
DBTERM_TEST_DOCKER=1 go test -p 1 ./...
docker compose down
```

`-p 1` is necessary, because the packages use the same servers.
In PowerShell, set the variable with `$env:DBTERM_TEST_DOCKER = "1"`.
