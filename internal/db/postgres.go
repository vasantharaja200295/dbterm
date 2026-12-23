package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"

	"dbterm/internal/sqltext"
)

type postgresDialect struct{}

func (postgresDialect) sql() sqltext.Dialect                          { return sqltext.Postgres }
func (postgresDialect) placeholder(n int) string                      { return "$" + strconv.Itoa(n) }
func (postgresDialect) quoteIdent(s string) string                    { return sqliteDialect{}.quoteIdent(s) }
func (postgresDialect) binary(string) bool                            { return true } // pgRows gives text for all other types
func (postgresDialect) selectColumn(_ Column, r string) string        { return r }
func (postgresDialect) rowOrder(Table) string                         { return "" } // an order by ctid sorts the full table
func (postgresDialect) lost(ctx context.Context, conn *sql.Conn) bool { return serverLost(ctx, conn) }
func (postgresDialect) txUnsure(string, bool) bool                    { return true } // txOpen is exact and free

// postgresConfig uses only c and the password. pgx.ParseConfig also reads the
// PG* variables, a service file, a password file and certificate files.
func postgresConfig(c Config, password string) (*pgx.ConnConfig, error) {
	c.Driver = "postgres"
	c, err := ServerConfig(c)
	if err != nil {
		return nil, err
	}
	// A setting in the text replaces a variable, but not PGSERVICE. No other
	// part of the app uses these variables.
	for _, env := range os.Environ() {
		if name, _, _ := strings.Cut(env, "="); strings.HasPrefix(strings.ToUpper(name), "PG") {
			os.Unsetenv(name)
		}
	}
	quote := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	config, err := pgx.ParseConfig(fmt.Sprintf(
		"host='%s' port=%d user='%s' dbname='%s' sslmode=%s passfile='' sslcert='' sslkey='' sslrootcert=''",
		quote.Replace(c.Host), c.Port, quote.Replace(c.User), quote.Replace(c.Database), c.TLS))
	if err != nil {
		// The text of err contains the connection string.
		return nil, errors.New("The connection settings are not valid")
	}
	config.Password = password
	// A cached plan fails after a change of the table.
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	config.RuntimeParams["client_encoding"] = "UTF8"
	if c.ReadOnly {
		config.RuntimeParams["default_transaction_read_only"] = "on"
	}
	return config, nil
}

func (postgresDialect) open(_ context.Context, c Config, password string) (*sql.DB, error) {
	config, err := postgresConfig(c, password)
	if err != nil {
		return nil, err
	}
	// The ping finds a dead connection before a schema read uses it.
	ping := stdlib.OptionShouldPing(func(context.Context, stdlib.ShouldPingParams) bool { return true })
	return openServer(connector{stdlib.GetConnector(*config, ping), func(_ context.Context, dc driver.Conn) (driver.Conn, error) {
		return &pgConn{Conn: dc.(*stdlib.Conn)}, nil
	}}), nil
}

// pgConn changes the queries of the driver: the values are the text of the
// server, and a cancelled context does not cost the session.
type pgConn struct {
	*stdlib.Conn
	affected int64 // the row count of the last statement
}

func (c *pgConn) IsValid() bool { return !c.Conn.Conn().IsClosed() }

func (c *pgConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	// Only bytea is binary. All other types come as text.
	all := []any{pgx.QueryResultFormatsByOID{pgtype.ByteaOID: pgx.BinaryFormatCode}}
	for _, a := range args {
		all = append(all, a.Value)
	}
	rows, err := c.Conn.Conn().Query(ctx, query, all...)
	if err != nil {
		return nil, err
	}
	r := &pgRows{conn: c, rows: rows}
	// The columns are known after the first row.
	r.first = rows.Next()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.fields = append(r.fields, rows.FieldDescriptions()...)
	return r, nil
}

func (c *pgConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	rows, err := c.QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// The server does not give an error for a COMMIT of a failed transaction.
	if rows.(*pgRows).rows.CommandTag().String() == "ROLLBACK" {
		if kw := sqltext.FirstKeyword(sqltext.Postgres, query); kw != "ROLLBACK" && kw != "ABORT" {
			return nil, errors.New("The transaction failed before. The server rolled it back.")
		}
	}
	return driver.RowsAffected(c.affected), nil
}

type pgRows struct {
	conn   *pgConn
	rows   pgx.Rows
	fields []pgconn.FieldDescription
	first  bool // the first row is ready
}

func (r *pgRows) Columns() []string {
	names := make([]string, len(r.fields))
	for i, f := range r.fields {
		names[i] = f.Name
	}
	return names
}

func (r *pgRows) Close() error {
	r.rows.Close()
	r.conn.affected = r.rows.CommandTag().RowsAffected()
	return r.rows.Err()
}

func (r *pgRows) Next(dest []driver.Value) error {
	if !r.first && !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	r.first = false
	for i, raw := range r.rows.RawValues() {
		switch {
		case raw == nil:
			dest[i] = nil
		case r.fields[i].DataTypeOID == pgtype.ByteaOID:
			var b []byte
			if err := r.rows.TypeMap().Scan(pgtype.ByteaOID, r.fields[i].Format, raw, &b); err != nil {
				return err
			}
			dest[i] = b
		case r.fields[i].DataTypeOID == pgtype.BoolOID:
			dest[i] = string(raw) == "t"
		default:
			dest[i] = string(raw)
		}
	}
	return nil
}

// rawPg returns the connection of the driver, or nil if the session is closed.
func rawPg(conn *sql.Conn) (c *pgConn) {
	conn.Raw(func(dc any) error {
		c = dc.(*pgConn)
		return nil
	})
	return c
}

// cancel does not use the CancelRequestContextWatcherHandler of pgx. It stops
// a late request after a fixed wait, and then the request can reach the next
// statement.
func (postgresDialect) cancel(ctx context.Context, conn *sql.Conn) (context.Context, context.CancelFunc, func() bool) {
	c := rawPg(conn)
	return serverCancel(ctx, func(ctx context.Context) error {
		if c == nil {
			return sql.ErrConnDone
		}
		// The server closes this request after it signals the session.
		return c.Conn.Conn().PgConn().CancelRequest(ctx)
	})
}

func (postgresDialect) txOpen(conn *sql.Conn) bool {
	c := rawPg(conn)
	return c != nil && c.Conn.Conn().PgConn().TxStatus() != 'I'
}

func (postgresDialect) withAffected(_ context.Context, conn *sql.Conn) (int64, error) {
	if c := rawPg(conn); c != nil {
		return c.affected, nil
	}
	return 0, sql.ErrConnDone
}

// canWrite looks for the names in all schemas, because the search path of the
// session is not known here. A volatile function can write. The server does
// not know this for an aggregate, so an aggregate of a user also counts.
func (postgresDialect) canWrite(ctx context.Context, pool *sql.DB, stmt string) bool {
	names, ok := sqltext.Names(sqltext.Postgres, stmt)
	return !ok || askWrites(ctx, pool, `SELECT EXISTS (
		SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE p.proname = ANY($1::text[]::name[]) AND CASE WHEN n.nspname = 'pg_catalog'
			THEN p.provolatile = 'v' AND p.proname NOT IN ('random', 'random_normal', 'gen_random_uuid', 'clock_timestamp',
				'timeofday', 'pg_sleep', 'currval', 'lastval', 'pg_table_size', 'pg_indexes_size', 'pg_relation_size',
				'pg_total_relation_size', 'pg_database_size')
			ELSE p.provolatile = 'v' OR p.prokind = 'a' END)`, names)
}

// pgTables selects from the user tables and views. The name of a user schema
// cannot start with "pg_".
const pgTables = ` FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
	WHERE c.relkind IN ('r', 'p', 'f', 'v', 'm') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`

func (postgresDialect) tables(ctx context.Context, pool *sql.DB) ([]Table, error) {
	var out []Table
	err := scanRows(ctx, pool, "SELECT n.nspname, c.relname, c.relkind IN ('v', 'm')"+pgTables+" ORDER BY 1, 2",
		func(rows *sql.Rows) error {
			var t Table
			err := rows.Scan(&t.Schema, &t.Name, &t.View)
			out = append(out, t)
			return err
		})
	return out, err
}

func (postgresDialect) table(ctx context.Context, pool *sql.DB, schema, name string) (Table, error) {
	t := Table{Schema: schema, Name: name}
	var oid string
	err := pool.QueryRowContext(ctx, "SELECT c.oid, c.relkind IN ('v', 'm')"+pgTables+" AND n.nspname = $1 AND c.relname = $2",
		schema, name).Scan(&oid, &t.View)
	if errors.Is(err, sql.ErrNoRows) {
		return t, fmt.Errorf("table %q does not exist", name)
	}
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, pool, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), COALESCE(pg_get_expr(d.adbin, d.adrelid), ''),
			NOT a.attnotnull, COALESCE((SELECT k.n FROM unnest(i.indkey::int2[]) WITH ORDINALITY k (attnum, n)
				WHERE k.attnum = a.attnum AND k.n <= i.indnkeyatts), 0)
		FROM pg_attribute a
		LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		LEFT JOIN pg_index i ON i.indrelid = a.attrelid AND i.indisprimary
		WHERE a.attrelid = $1 AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`, scanColumn(&t), oid)
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, pool, `SELECT c.relname, i.indisunique, COALESCE(a.attname, pg_get_indexdef(i.indexrelid, k.n::int, true))
		FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		CROSS JOIN unnest(i.indkey::int2[]) WITH ORDINALITY k (attnum, n)
		LEFT JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE i.indrelid = $1 AND k.n <= i.indnkeyatts ORDER BY c.relname, k.n`, scanIndex(&t), oid)
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, pool, `SELECT f.conname, a.attname,
			CASE WHEN n.nspname = $2 THEN c.relname ELSE n.nspname || '.' || c.relname END, b.attname
		FROM pg_constraint f
		JOIN pg_class c ON c.oid = f.confrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		CROSS JOIN unnest(f.conkey, f.confkey) WITH ORDINALITY k (own, other, n)
		JOIN pg_attribute a ON a.attrelid = f.conrelid AND a.attnum = k.own
		JOIN pg_attribute b ON b.attrelid = f.confrelid AND b.attnum = k.other
		WHERE f.conrelid = $1 AND f.contype = 'f' ORDER BY f.conname, f.oid, k.n`, scanForeignKey(&t), oid, schema)
	return t, err
}
