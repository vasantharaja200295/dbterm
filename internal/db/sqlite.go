package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"modernc.org/libc"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"dbterm/internal/sqltext"
)

type sqliteDialect struct{}

// sqliteBusy is the time in milliseconds that a statement waits for a lock.
const sqliteBusy = 5000

func (sqliteDialect) sql() sqltext.Dialect                 { return sqltext.SQLite }
func (sqliteDialect) placeholder(int) string               { return "?" }
func (sqliteDialect) binary(string) bool                   { return true } // SQLite types each value
func (sqliteDialect) lost(context.Context, *sql.Conn) bool { return false }

// place is always the same, because SQLite has no such setting.
func (sqliteDialect) place(context.Context, *sql.Conn) (string, error) { return "", nil }

func (sqliteDialect) txFailed(*sql.Conn) bool { return false }

// canWrite is false, because SQLite has no stored functions.
func (sqliteDialect) canWrite(context.Context, *sql.DB, string) bool { return false }

// SAVEPOINT and RELEASE can start and end a transaction. The keyword does not
// tell.
func (sqliteDialect) txUnsure(keyword string, _ bool) bool {
	return keyword == "SAVEPOINT" || keyword == "RELEASE"
}

func (sqliteDialect) quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func (sqliteDialect) open(ctx context.Context, c Config, _ string) (*sql.DB, error) {
	info, err := os.Stat(c.Path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("open database %s: the path is a folder", c.Path)
	}
	path := filepath.ToSlash(c.Path)
	if filepath.VolumeName(c.Path) != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path // C:/a.db
	}
	prefix := "file:"
	if strings.HasPrefix(path, "/") {
		prefix = "file://"
	}
	mode := "rw" // never "rwc": the app creates no file
	if c.ReadOnly {
		mode = "ro"
	}
	q := url.Values{"mode": {mode}, "_pragma": {fmt.Sprintf("busy_timeout(%d)", sqliteBusy), "foreign_keys(1)"}}
	pool, err := sql.Open("sqlite", prefix+(&url.URL{Path: path}).EscapedPath()+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", c.Path, err)
	}
	// This reads the file header, so a file that is not a database fails here.
	if _, err := pool.ExecContext(ctx, "PRAGMA schema_version"); err != nil {
		pool.Close()
		return nil, fmt.Errorf("open database %s: %w", c.Path, err)
	}
	return pool, nil
}

// sqliteHandle reads the SQLite handle of the connection. It returns 0 if the
// connection is closed, or if a new driver version does not have the field.
func sqliteHandle(conn *sql.Conn) (handle uintptr) {
	conn.Raw(func(dc any) error {
		if db := reflect.ValueOf(dc).Elem().FieldByName("db"); db.IsValid() {
			handle = uintptr(db.Uint())
		}
		return nil
	})
	return handle
}

// cancel interrupts SQLite itself. The driver interrupts only the first step
// of a query, so a long search for a later row does not stop without this.
// The driver has no method for this, so the code reads the handle of its
// connection. TestSQLiteHandle fails if a new driver version changes that field.
func (sqliteDialect) cancel(ctx context.Context, conn *sql.Conn) (context.Context, context.CancelFunc, func() bool) {
	query, stop := context.WithCancel(ctx)
	handle := sqliteHandle(conn)
	if handle == 0 { // only the interrupt of the driver is available
		return query, stop, func() bool { stop(); return false }
	}
	interrupted := make(chan struct{})
	unregister := context.AfterFunc(query, func() {
		defer close(interrupted)
		tls := libc.NewTLS()
		defer tls.Close()
		sqlite3.Xsqlite3_interrupt(tls, handle)
	})
	return query, stop, func() bool {
		// A late interrupt must not reach the next statement.
		if !unregister() {
			<-interrupted
		}
		stop()
		return false
	}
}

// txOpen probes the session: BEGIN fails in a transaction.
func (sqliteDialect) txOpen(conn *sql.Conn) bool {
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		return strings.Contains(err.Error(), "within a transaction")
	}
	conn.ExecContext(ctx, "ROLLBACK")
	return false
}

func (sqliteDialect) withAffected(ctx context.Context, conn *sql.Conn) (n int64, err error) {
	err = conn.QueryRowContext(ctx, "SELECT changes()").Scan(&n)
	return n, err
}

func (sqliteDialect) selectColumn(c Column, ref string) string {
	// The driver changes the text of date values. CAST shows the stored text.
	// A blob stays binary.
	switch strings.ToUpper(c.Type) {
	case "DATE", "DATETIME", "TIMESTAMP":
		name := sqliteDialect{}.quoteIdent(c.Name)
		return "CASE typeof(" + ref + ") WHEN 'blob' THEN " + ref + " ELSE CAST(" + ref + " AS TEXT) END AS " + name
	}
	return ref
}

func (sqliteDialect) rowOrder(t Table) string {
	// A column with the same name hides the rowid.
	for _, name := range []string{"rowid", "_rowid_", "oid"} {
		if !slices.ContainsFunc(t.Columns, func(c Column) bool { return strings.EqualFold(c.Name, name) }) {
			return name
		}
	}
	return ""
}

func (sqliteDialect) tables(ctx context.Context, pool *sql.DB) ([]Table, error) {
	var out []Table
	err := scanRows(ctx, pool, `SELECT name, type = 'view' FROM pragma_table_list
		WHERE schema = 'main' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`,
		func(rows *sql.Rows) error {
			var t Table
			err := rows.Scan(&t.Name, &t.View)
			out = append(out, t)
			return err
		})
	return out, err
}

// table reads from the "main" schema. SQLite has no schema level, so schema
// is not used.
func (sqliteDialect) table(ctx context.Context, q querier, _, name string) (Table, error) {
	t := Table{Name: name}
	err := scanRows(ctx, q, `SELECT name, type, COALESCE(dflt_value, ''), NOT "notnull", pk
		FROM pragma_table_xinfo(?, 'main') WHERE hidden <> 1 ORDER BY cid`, scanColumn(&t), name)
	if err != nil {
		return t, err
	}
	if len(t.Columns) == 0 {
		return t, fmt.Errorf("table %q does not exist", name)
	}
	err = q.QueryRowContext(ctx, `SELECT type = 'view',
			EXISTS (SELECT 1 FROM main.sqlite_master m WHERE m.type = 'table' AND m.name = l.name AND m.sql LIKE '%conflict%')
		FROM pragma_table_list l WHERE schema = 'main' AND name = ? COLLATE NOCASE`, name).Scan(&t.View, &t.conflict)
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, q, `SELECT l.name, l."unique", COALESCE(i.name, '<expression>')
		FROM pragma_index_list(?, 'main') l, pragma_index_info(l.name, 'main') i
		ORDER BY l.name, i.seqno`, scanIndex(&t), name)
	if err != nil {
		return t, err
	}
	// SQLite keys have no names. A key without target columns points to the
	// primary key of the other table.
	previous := -1
	err = scanRows(ctx, q, `SELECT f.id, f."table", f."from", COALESCE(f."to",
			(SELECT p.name FROM pragma_table_xinfo(f."table", 'main') p WHERE p.pk = f.seq + 1), '')
		FROM pragma_foreign_key_list(?, 'main') f ORDER BY f.id, f.seq`,
		func(rows *sql.Rows) error {
			var id int
			var table, from, to string
			if err := rows.Scan(&id, &table, &from, &to); err != nil {
				return err
			}
			if id != previous {
				previous = id
				t.ForeignKeys = append(t.ForeignKeys, ForeignKey{RefTable: table})
			}
			last := &t.ForeignKeys[len(t.ForeignKeys)-1]
			last.Columns = append(last.Columns, from)
			last.RefColumns = append(last.RefColumns, to)
			return nil
		}, name)
	return t, err
}

func (sqliteDialect) sessionTable(ctx context.Context, c *appConn, schema, name string) (Table, error) {
	// A name without a schema means the temporary table first, then "main".
	r, err := c.run(ctx, `SELECT schema, name FROM pragma_table_list
		WHERE name = ? COLLATE NOCASE AND (? = '' OR schema = ? COLLATE NOCASE)
		ORDER BY schema = 'temp' DESC, schema = 'main' DESC LIMIT 1`, name, schema, schema)
	switch {
	case err != nil:
		return Table{}, err
	case len(r.Rows) == 0:
		return Table{}, fmt.Errorf("The table %q does not exist", name)
	case r.Rows[0][0].Text == "temp":
		return Table{}, fmt.Errorf("%q is a temporary table", name)
	case r.Rows[0][0].Text != "main":
		return Table{}, fmt.Errorf("The table %q is in the attached database %q", name, r.Rows[0][0].Text)
	}
	t := Table{Name: r.Rows[0][1].Text}
	if r, err = c.run(ctx, "PRAGMA query_only"); err != nil {
		return Table{}, err
	}
	if r.Rows[0][0].Text != "0" {
		return Table{}, errors.New("The session is read-only, because query_only is on")
	}
	return t, nil
}

// begin takes the write lock. A cancel does not stop the wait of SQLite for a
// lock, so each wait is short.
func (sqliteDialect) begin(ctx context.Context, c *appConn, _ Table) error {
	if _, err := c.run(ctx, "PRAGMA busy_timeout = 100"); err != nil {
		return err
	}
	for start := time.Now(); ; {
		_, err := c.run(ctx, "BEGIN IMMEDIATE")
		if err == nil {
			break
		}
		var locked *sqlite.Error
		if !errors.As(err, &locked) || locked.Code()&0xff != sqlite3.SQLITE_BUSY || time.Since(start) > sqliteBusy*time.Millisecond {
			return err
		}
	}
	// The COMMIT can wait for a reader.
	_, err := c.run(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", sqliteBusy))
	return err
}

// value keeps the storage class of a number. The affinity of a column converts
// a text, but a column without a type has no affinity.
func (sqliteDialect) value(_ Column, v Cell, class string) (any, error) {
	if class != "integer" && class != "real" {
		return v.Text, nil
	}
	switch n := sqliteNumber(v.Text).(type) {
	case int64:
		if f := float64(n); class == "real" && strconv.FormatFloat(f, 'f', -1, 64) == v.Text {
			return f, nil
		}
		return n, nil
	case float64:
		return n, nil
	}
	return v.Text, nil
}

// sqliteNumber returns the int64 or the float64 that the text shows, or nil.
// A text such as 007 is not a number, because its zeros would be lost.
func sqliteNumber(text string) any {
	if n, err := strconv.ParseInt(text, 10, 64); err == nil && strconv.FormatInt(n, 10) == text {
		return n
	}
	if strings.ContainsAny(text, ".eE") && strings.Trim(text, "0123456789+-.eE") == "" {
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			return f
		}
	}
	return nil
}

// likelyClass guesses the storage class of a value for the preview. Only a
// column without affinity needs it.
func likelyClass(c Column, v Cell) string {
	has := func(s string) bool { return strings.Contains(strings.ToUpper(c.Type), s) }
	free := c.Type == "" || strings.EqualFold(c.Type, "ANY") ||
		has("BLOB") && !has("INT") && !has("CHAR") && !has("CLOB") && !has("TEXT")
	if free && !v.Null {
		switch sqliteNumber(v.Text).(type) {
		case int64:
			return "integer"
		case float64:
			return "real"
		}
	}
	return ""
}

// sqliteKeyFilter returns a condition for all rows that can show this key. A
// column without affinity can have the number and the text.
//
// ponytail: a date column in the key reads the full table, because the driver
// changes the text. The day stays in the text. Compare with the format of the
// driver in SQL if this is too slow.
func sqliteKeyFilter(c Column, ref, text string, param func(any) string) string {
	switch strings.ToUpper(c.Type) {
	case "DATE", "DATETIME", "TIMESTAMP":
		return "instr(CAST(" + ref + " AS TEXT), substr(" + param(text) + ", 1, 10)) > 0"
	}
	list := param(text)
	if n := sqliteNumber(text); n != nil {
		list += ", " + param(n)
	}
	return ref + " IN (" + list + ")"
}

func (sqliteDialect) useSettings(context.Context, *appConn, Table) error { return nil }
func (sqliteDialect) written(context.Context, *appConn, Change) error    { return nil }

// notSaved ends the transaction. This works only if the COMMIT did not.
func (sqliteDialect) notSaved(conn *sql.Conn, _ error) bool {
	_, err := conn.ExecContext(context.Background(), "ROLLBACK")
	return err == nil
}

func (sqliteDialect) quoteText(s string) string {
	return strings.Join(splitControls(s, "", func(r rune) string { return fmt.Sprintf("char(%d)", r) },
		strings.NewReplacer("'", "''")), " || ")
}
