// Package db owns database sessions, statement runs and schema reads.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgconn"

	"dbterm/internal/sqltext"
)

// Config describes one connection. It has no password.
type Config struct {
	Driver, Host   string
	Port           int
	User, Database string
	Path, TLS      string
	ReadOnly       bool
	// These are only for MongoDB. URI has no login. SSH is user@host:port.
	URI, SSH, SSHKey, Proxy string
}

var (
	// ErrBusy tells that the session runs a different statement.
	ErrBusy = errors.New("the connection is busy")
	// ErrSessionLost tells that the server closed the session.
	ErrSessionLost = errors.New("the database session is lost")
	// ErrMayHaveChanged tells that the database can have saved the change of a
	// cancelled statement. The error is also the error of the cancel.
	ErrMayHaveChanged = errors.New("Cancelled. The statement may have changed data. Check it first.")
)

// ErrCancelRolledBack tells that a cancel rolled back the open transaction.
var ErrCancelRolledBack = errors.New("Cancelled. The open transaction is rolled back.")

// cancelError is one of the two errors above with its cancel.
type cancelError struct{ kind, cause error }

func (e cancelError) Error() string        { return e.kind.Error() }
func (e cancelError) Is(target error) bool { return target == e.kind }
func (e cancelError) Unwrap() error        { return e.cause }

// DB is an open database. It has one session for the SQL of the user, and a
// pool for schema reads and table pages.
type DB struct {
	dl     dialect
	config Config
	pool   *sql.DB
	conn   *sql.Conn // nil after a lost session, until the next run
	// unsure tells that tx can be wrong until the next statement ends. Only a
	// run uses it.
	unsure bool
	// start is the place of the session at its start. asks tells that a
	// statement can have changed the place. Only a run uses these two.
	start string
	asks  bool
	moved atomic.Pointer[string] // see Moved
	busy  atomic.Bool
	tx    atomic.Bool
	fail  atomic.Bool     // the open transaction accepts only a rollback
	life  context.Context // ends at Close
	end   context.CancelFunc
	// mu protects conn. A run holds it, so that Close does not free the
	// session while a cancel can still use it.
	mu sync.Mutex
}

// Open connects to the database.
func Open(ctx context.Context, c Config, password string) (*DB, error) {
	var dl dialect
	switch c.Driver {
	case "sqlite":
		dl = sqliteDialect{}
	case "postgres":
		dl = postgresDialect{}
	case "mysql":
		dl = &mysqlDialect{}
	default:
		return nil, fmt.Errorf("unknown driver %q", c.Driver)
	}
	pool, err := dl.open(ctx, c, password)
	if err != nil {
		return nil, err
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		pool.Close()
		return nil, err
	}
	d := &DB{dl: dl, config: c, pool: pool, conn: conn}
	d.life, d.end = context.WithCancel(context.Background())
	d.newSession()
	return d, nil
}

// newSession reads the place at the start of the session d.conn.
func (d *DB) newSession() {
	ctx, cancel := context.WithTimeout(d.life, connectLimit)
	defer cancel()
	// After an error, the place shows after the first change.
	d.start, _ = d.dl.place(ctx, d.conn)
}

// ask reads the place of the session after a change. If the session gives no
// answer, for example in a failed transaction, the next statement asks again.
func (d *DB) ask() {
	ctx, cancel := context.WithTimeout(d.life, connectLimit)
	defer cancel()
	now, err := d.dl.place(ctx, d.conn)
	if err != nil {
		return
	}
	d.asks = false
	if now == d.start {
		d.moved.Store(nil)
		return
	}
	if now == "" {
		now = "(none)"
	}
	d.moved.Store(&now)
}

// Moved returns the database or the search path of the session, if a statement
// changed it, or "". It does not wait for a run.
func (d *DB) Moved() string {
	if p := d.moved.Load(); p != nil {
		return *p
	}
	return ""
}

// Close stops all runs and closes the connections. An open transaction rolls
// back.
func (d *DB) Close() error {
	d.end()
	// The lock waits until the active run stops.
	d.mu.Lock()
	defer d.mu.Unlock()
	var err error
	if d.conn != nil {
		if err = d.conn.Close(); errors.Is(err, sql.ErrConnDone) {
			err = nil
		}
	}
	return errors.Join(err, d.pool.Close())
}

// Dialect returns the SQL dialect of the database.
func (d *DB) Dialect() sqltext.Dialect { return d.dl.sql() }

// TxFailed tells if the open transaction accepts only a rollback, because a
// statement in it failed. Only PostgreSQL does this.
func (d *DB) TxFailed() bool { return d.fail.Load() }

// RefusedByTx tells if the server refused the statement because an earlier one
// failed.
func RefusedByTx(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "25P02"
}

// TxOpen tells if the session has an open transaction.
func (d *DB) TxOpen() bool { return d.tx.Load() }

// join returns a context that also ends at Close.
func (d *DB) join(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(d.life, cancel)
	return ctx, func() { stop(); cancel() }
}

// Table is a table or a view.
type Table struct {
	Schema, Name string
	View         bool
	Kind         string // of a MongoDB collection: collection, view or timeseries
	Rows         int64  // of a MongoDB collection; -1 is unknown
	Columns      []Column
	Indexes      []Index
	ForeignKeys  []ForeignKey
	// settings are the settings of the session that change the text of a
	// value. They are nil for a table from Table: its values come from the pool.
	settings []string
	// conflict tells that the SQL of a SQLite table can have a conflict rule.
	conflict bool
}

// Column is one column of a table.
type Column struct {
	Name, Type, Default string
	Nullable            bool
	PK                  int // 1-based position in the primary key, or 0
}

// Index is one index of a table.
type Index struct {
	Name    string
	Columns []string
	Unique  bool
}

// ForeignKey is one foreign key of a table.
type ForeignKey struct {
	Name       string
	Columns    []string
	RefTable   string
	RefColumns []string
}

// PrimaryKey returns the names of the key columns in key order.
func (t Table) PrimaryKey() []string {
	var names []string
	for _, c := range t.keyColumns() {
		names = append(names, c.Name)
	}
	return names
}

func (t Table) keyColumns() []Column {
	var key []Column
	for _, c := range t.Columns {
		if c.PK > 0 {
			key = append(key, c)
		}
	}
	slices.SortFunc(key, func(a, b Column) int { return a.PK - b.PK })
	return key
}

// Tables returns the tables and views, with names only.
func (d *DB) Tables(ctx context.Context) ([]Table, error) {
	ctx, done := d.join(ctx)
	defer done()
	return d.dl.tables(ctx, d.pool)
}

// Table returns all data of one table or view.
func (d *DB) Table(ctx context.Context, schema, name string) (Table, error) {
	ctx, done := d.join(ctx)
	defer done()
	return d.dl.table(ctx, d.pool, schema, name)
}

// Browse reads one page of a table in primary key order. t comes from Table.
// It does not use the session of the user.
//
// ponytail: OFFSET pages are slow on very large tables. Use keyset pages if this matters.
func (d *DB) Browse(ctx context.Context, t Table, offset, limit int) Result {
	pageSQL := " LIMIT " + d.dl.placeholder(1) + " OFFSET " + d.dl.placeholder(2)
	return d.browse(ctx, t, nil, pageSQL, limit, offset)
}

// browse reads the rows of a table. end is the SQL after the order. out gets
// the rows if it is not nil.
func (d *DB) browse(ctx context.Context, t Table, out *exporter, end string, args ...any) Result {
	ctx, done := d.join(ctx)
	defer done()
	conn, err := d.pool.Conn(ctx)
	if err != nil {
		return Result{Err: err}
	}
	defer conn.Close()

	table := d.tableName(t)
	// Qualified names: an alias of selectColumn must not change the order,
	// and SQLite must not read an unknown name as a string.
	ref := func(column string) string { return table + "." + d.dl.quoteIdent(column) }
	var cols, order []string
	for _, c := range t.Columns {
		cols = append(cols, d.dl.selectColumn(c, ref(c.Name)))
	}
	for _, name := range t.PrimaryKey() {
		order = append(order, ref(name))
	}
	hidden := ""
	if len(order) == 0 && !t.View {
		if hidden = d.dl.rowOrder(t); hidden != "" {
			order = []string{ref(hidden)}
		}
	}
	page := func(order []string) Result {
		q := "SELECT " + strings.Join(cols, ", ") + " FROM " + table
		if len(order) > 0 {
			q += " ORDER BY " + strings.Join(order, ", ")
		}
		q += end
		// A failed export can stop its SELECT, because no transaction is open.
		r, lost := d.exec(ctx, conn, sqltext.Statement{Text: q}, 0, func() bool { return true }, out, args...)
		if lost {
			discard(conn)
		}
		return r
	}
	r := page(order)
	if r.Err != nil && hidden != "" && strings.Contains(r.Err.Error(), "no such column") &&
		strings.Contains(r.Err.Error(), "."+hidden) {
		// Some virtual tables have no rowid.
		r = page(nil)
	}
	return r
}
