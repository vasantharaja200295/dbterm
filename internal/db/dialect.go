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
	cancel(ctx context.Context, conn *sql.Conn) (query context.Context, stop context.CancelFunc, done func())
	// txOpen reads the true transaction state of the session.
	txOpen(conn *sql.Conn) bool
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
