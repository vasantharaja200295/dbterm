# MongoDB and ER diagrams: design and build plan

Approved by the user on 2026-12-24.

## Goal

dbterm does what MongoDB Compass does, in the terminal. The screens change if the current connection is MongoDB.
PostgreSQL, MySQL and SQLite stay as they are, and get the ER diagram.

Not included: maps, the AI assistant, Atlas Search, the Atlas browser login (OIDC), Kerberos and field encryption (both need C code).

## Approaches

| Approach | Result |
|---|---|
| Put MongoDB behind the SQL functions | Rejected: documents are not rows, and Compass has screens that SQL does not have |
| A command reader for the shell | Rejected by the user: no variables and loops |
| Own client, own screens and a JavaScript engine (goja, no C code) | Chosen |

## Parts

| Part | Place |
|---|---|
| Client, commands, shell, schema, import, export, code export | `internal/mdb` |
| Layout and drawing of the ER diagram | `internal/diagram` |
| Document list, collection tab, performance tab, diagram tab | `internal/ui` (`docs.go`, `coll.go`, `perf.go`, `er.go`) |
| Saved queries, pipelines and relations | `<config>/dbterm/mongodb.json`, `internal/workspace` |

- All server calls of `mdb` go through two functions: one for a command and one for a cursor. They check `read_only` with a list of commands that only read.
- A collection opens as a tab. The top box has the parts (Documents, Aggregations, Schema, Indexes, Validation) and the query. The lower box has the result.
- The shell uses the normal editor and the Results panel. One JavaScript engine lives as long as the connection, so variables stay.
- A text such as a filter or a document goes to a parser that keeps the order of the fields and the number types. If the text needs JavaScript, the engine reads it.

## Safety

- The password never goes into a file. If the user pastes an address with a password, the form moves it to the password field at once.
- A change of a document has the full old document in its condition. If it changed, nothing is written.
- Each delete, bulk change, `$out`, `$merge` and drop asks first. A drop of a database or a collection needs its name.
- Encrypted values show as `encrypted`. A change to them is refused.
- SSH accepts only hosts from `known_hosts`.

## Decisions of the builder

- `.js` files show in Files, except below a folder with `package.json`. `.mongodb.js` files always show.
- `// @conn name` selects the connection of a `.js` file.
- `const` and `let` at the top level work as `var`, so that a file can run two times.
- Compass has pictures for relations. dbterm draws them with characters, and saves an SVG file.

## Build order

1. Client: settings, address, SSH, proxy, databases, collections, read-only check. Form and tree.
2. Values: parser and writer for shell text and Extended JSON.
3. Shell: engine, `db` functions, statements, results, colors, autocomplete, `.js` files.
4. Collection tab: documents, pages, three views, edits, bulk changes, query plan, history.
5. Aggregations: stages, preview, text, save, view, code export.
6. Schema, indexes, validation.
7. Performance. Import and export.
8. ER diagram for all databases.
9. Review by a fresh reviewer, all tests on Windows and Linux, README, install.

Each step has tests against a real MongoDB in `compose.yaml` (127.0.0.1:57017), and ends with a commit.
