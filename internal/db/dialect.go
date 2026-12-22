package db

import (
	"context"
	"database/sql"

	"dbterm/internal/sqltext"
)

// dialect has the parts that are different for each database.
type dialect interface {
	sql() sqltext.Dialect
	// open returns the connection pool and tests that the database answers.
	open(ctx context.Context, c Config, password string) (*sql.DB, error)
	quoteIdent(name string) string
	placeholder(n int) string // n starts at 1
	tables(ctx context.Context, pool *sql.DB) ([]Table, error)
	table(ctx context.Context, pool *sql.DB, schema, name string) (Table, error)
	// cancel prepares one statement on conn. The statement runs with query.
	// stop, or the end of ctx, stops it. Call done after the statement ends.
	// done tells if the session cannot run a new statement.
	cancel(ctx context.Context, conn *sql.Conn) (query context.Context, stop context.CancelFunc, done func() (lost bool))
	// txOpen reads the true transaction state of the session.
	txOpen(conn *sql.Conn) bool
	// txUnsure tells if only txOpen knows the state after a statement with
	// this first keyword. open is the state before it.
	txUnsure(keyword string, open bool) bool
	// lost tells if the server closed the session, or does not answer. The end
	// of ctx stops the test.
	lost(ctx context.Context, conn *sql.Conn) bool
	// canWrite tells if a SELECT can write, because it calls a function that
	// writes. In doubt it returns true. The end of ctx stops the question.
	canWrite(ctx context.Context, pool *sql.DB, stmt string) bool
	// withAffected returns the row count of a WITH statement that writes.
	withAffected(ctx context.Context, conn *sql.Conn) (int64, error)
	// binary tells if a []byte value of this column type is binary data.
	binary(columnType string) bool
	// selectColumn returns the SELECT text for a column. ref is the quoted,
	// qualified column name.
	selectColumn(c Column, ref string) string
	// rowOrder returns the hidden column that orders a table without a
	// primary key, or "".
	rowOrder(t Table) string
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

// scanColumn adds a row of name, type, default, nullable and key position.
func scanColumn(t *Table) func(*sql.Rows) error {
	return func(rows *sql.Rows) error {
		var c Column
		err := rows.Scan(&c.Name, &c.Type, &c.Default, &c.Nullable, &c.PK)
		t.Columns = append(t.Columns, c)
		return err
	}
}

// scanIndex adds a row of index name, unique and column. The rows of one index
// come together.
func scanIndex(t *Table) func(*sql.Rows) error {
	return func(rows *sql.Rows) error {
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
	}
}

// scanForeignKey adds a row of key name, column, other table and other column.
// The rows of one key come together.
func scanForeignKey(t *Table) func(*sql.Rows) error {
	return func(rows *sql.Rows) error {
		var key, from, table, to string
		if err := rows.Scan(&key, &from, &table, &to); err != nil {
			return err
		}
		if n := len(t.ForeignKeys); n == 0 || t.ForeignKeys[n-1].Name != key {
			t.ForeignKeys = append(t.ForeignKeys, ForeignKey{Name: key, RefTable: table})
		}
		last := &t.ForeignKeys[len(t.ForeignKeys)-1]
		last.Columns = append(last.Columns, from)
		last.RefColumns = append(last.RefColumns, to)
		return nil
	}
}
