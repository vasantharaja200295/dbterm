package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"modernc.org/libc"
	_ "modernc.org/sqlite" // the "sqlite" driver
	sqlite3 "modernc.org/sqlite/lib"

	"dbterm/internal/sqltext"
)

type sqliteDialect struct{}

func (sqliteDialect) sql() sqltext.Dialect   { return sqltext.SQLite }
func (sqliteDialect) placeholder(int) string { return "?" }
func (sqliteDialect) binary(string) bool     { return true } // SQLite types each value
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
	q := url.Values{"mode": {mode}, "_pragma": {"busy_timeout(5000)", "foreign_keys(1)"}}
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
func (sqliteDialect) cancel(ctx context.Context, conn *sql.Conn) (context.Context, context.CancelFunc, func()) {
	query, stop := context.WithCancel(ctx)
	handle := sqliteHandle(conn)
	if handle == 0 { // only the interrupt of the driver is available
		return query, stop, stop
	}
	interrupted := make(chan struct{})
	unregister := context.AfterFunc(query, func() {
		defer close(interrupted)
		tls := libc.NewTLS()
		defer tls.Close()
		sqlite3.Xsqlite3_interrupt(tls, handle)
	})
	return query, stop, func() {
		// A late interrupt must not reach the next statement.
		if !unregister() {
			<-interrupted
		}
		stop()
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

// scanRows calls scan for each row of the query.
func scanRows(ctx context.Context, pool *sql.DB, query string, scan func(*sql.Rows) error, args ...any) error {
	rows, err := pool.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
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
func (sqliteDialect) table(ctx context.Context, pool *sql.DB, _, name string) (Table, error) {
	t := Table{Name: name}
	err := scanRows(ctx, pool, `SELECT name, type, "notnull", COALESCE(dflt_value, ''), pk
		FROM pragma_table_xinfo(?, 'main') WHERE hidden <> 1 ORDER BY cid`,
		func(rows *sql.Rows) error {
			var c Column
			var notNull bool
			err := rows.Scan(&c.Name, &c.Type, &notNull, &c.Default, &c.PK)
			c.Nullable = !notNull
			t.Columns = append(t.Columns, c)
			return err
		}, name)
	if err != nil {
		return t, err
	}
	if len(t.Columns) == 0 {
		return t, fmt.Errorf("table %q does not exist", name)
	}
	err = pool.QueryRowContext(ctx, `SELECT type = 'view' FROM pragma_table_list
		WHERE schema = 'main' AND name = ? COLLATE NOCASE`, name).Scan(&t.View)
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, pool, `SELECT l.name, l."unique", COALESCE(i.name, '<expression>')
		FROM pragma_index_list(?, 'main') l, pragma_index_info(l.name, 'main') i
		ORDER BY l.name, i.seqno`,
		func(rows *sql.Rows) error {
			var index, column string
			var unique bool
			if err := rows.Scan(&index, &unique, &column); err != nil {
				return err
			}
			if n := len(t.Indexes); n == 0 || t.Indexes[n-1].Name != index {
				t.Indexes = append(t.Indexes, Index{Name: index, Unique: unique})
			}
			last := &t.Indexes[len(t.Indexes)-1]
			last.Columns = append(last.Columns, column)
			return nil
		}, name)
	if err != nil {
		return t, err
	}
	// SQLite keys have no names. A key without target columns points to the
	// primary key of the other table.
	previous := -1
	err = scanRows(ctx, pool, `SELECT f.id, f."table", f."from", COALESCE(f."to",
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
