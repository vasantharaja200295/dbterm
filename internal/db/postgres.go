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
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"

	"dbterm/internal/sqltext"
)

type postgresDialect struct{}

var errRolledBack = errors.New("The transaction failed before. The server rolled it back.")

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
	return openServer(connector{stdlib.GetConnector(*config, ping), func(ctx context.Context, dc driver.Conn) (driver.Conn, error) {
		pg := &pgConn{Conn: dc.(*stdlib.Conn)}
		// The other styles show a time zone as a name that can mean two zones.
		// A start parameter would lose the order of day and month that the
		// database or the role has. SET keeps the order.
		_, err := pg.ExecContext(ctx, "SET DateStyle = ISO", nil)
		return pg, err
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
			return nil, errRolledBack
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

func (postgresDialect) txFailed(conn *sql.Conn) bool {
	c := rawPg(conn)
	return c != nil && c.Conn.Conn().PgConn().TxStatus() == 'E'
}

func (postgresDialect) withAffected(_ context.Context, conn *sql.Conn) (int64, error) {
	if c := rawPg(conn); c != nil {
		return c.affected, nil
	}
	return 0, sql.ErrConnDone
}

// place uses SHOW, because a SELECT would make a later SET TRANSACTION fail.
func (postgresDialect) place(ctx context.Context, conn *sql.Conn) (path string, err error) {
	err = conn.QueryRowContext(ctx, "SHOW search_path").Scan(&path)
	return path, err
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

func (postgresDialect) table(ctx context.Context, q querier, schema, name string) (Table, error) {
	t := Table{Schema: schema, Name: name}
	var oid string
	err := q.QueryRowContext(ctx, "SELECT c.oid, c.relkind IN ('v', 'm')"+pgTables+" AND n.nspname = $1 AND c.relname = $2",
		schema, name).Scan(&oid, &t.View)
	if errors.Is(err, sql.ErrNoRows) {
		return t, fmt.Errorf("table %q does not exist", name)
	}
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, q, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), COALESCE(pg_get_expr(d.adbin, d.adrelid), ''),
			NOT a.attnotnull, COALESCE((SELECT k.n FROM unnest(i.indkey::int2[]) WITH ORDINALITY k (attnum, n)
				WHERE k.attnum = a.attnum AND k.n <= i.indnkeyatts), 0)
		FROM pg_attribute a
		LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		LEFT JOIN pg_index i ON i.indrelid = a.attrelid AND i.indisprimary
		WHERE a.attrelid = $1 AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`, scanColumn(&t), oid)
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, q, `SELECT c.relname, i.indisunique, COALESCE(a.attname, pg_get_indexdef(i.indexrelid, k.n::int, true))
		FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		CROSS JOIN unnest(i.indkey::int2[]) WITH ORDINALITY k (attnum, n)
		LEFT JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE i.indrelid = $1 AND k.n <= i.indnkeyatts ORDER BY c.relname, k.n`, scanIndex(&t), oid)
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, q, `SELECT f.conname, a.attname,
			CASE WHEN n.nspname = $2 THEN c.relname ELSE n.nspname || '.' || c.relname END, b.attname
		FROM pg_constraint f
		JOIN pg_class c ON c.oid = f.confrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		CROSS JOIN unnest(f.conkey, f.confkey) WITH ORDINALITY k (own, other, n)
		JOIN pg_attribute a ON a.attrelid = f.conrelid AND a.attnum = k.own
		JOIN pg_attribute b ON b.attrelid = f.confrelid AND b.attnum = k.other
		WHERE f.conrelid = $1 AND f.contype = 'f' ORDER BY f.conname, f.oid, k.n`, scanForeignKey(&t), oid, schema)
	return t, err
}

// pgSettings change the text of a value, or how the server reads it.
var pgSettings = []string{"TimeZone", "DateStyle", "IntervalStyle", "extra_float_digits", "lc_monetary", "bytea_output"}

// These are positions in pgSettings.
const pgDateStyle, pgDigits = 1, 3

// sessionTable uses a savepoint, because an error or a cancel would end the
// transaction of the user.
func (p postgresDialect) sessionTable(ctx context.Context, c *appConn, schema, name string) (t Table, err error) {
	if p.txOpen(c.conn) {
		do := func(query string) error {
			limited, cancel := context.WithTimeout(context.Background(), connectLimit)
			defer cancel()
			_, err := c.conn.ExecContext(limited, query)
			return err
		}
		if err := do("SAVEPOINT dbterm_table"); err != nil { // also if the transaction failed before
			return t, err
		}
		defer func() {
			if c.lost {
				return
			}
			if err != nil {
				do("ROLLBACK TO SAVEPOINT dbterm_table")
			}
			err = errors.Join(err, do("RELEASE SAVEPOINT dbterm_table"))
		}()
	}
	r, err := c.run(ctx, `SELECT n.nspname, c.relname, CASE
			WHEN c.relpersistence = 't' THEN 'a temporary table'
			WHEN n.nspname ~ '^pg_' OR n.nspname = 'information_schema' THEN 'a system table' ELSE '' END
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = $2::text::name AND CASE $1::text WHEN '' THEN pg_catalog.pg_table_is_visible(c.oid)
			WHEN 'pg_temp' THEN n.oid = pg_catalog.pg_my_temp_schema() ELSE n.nspname = $1::text::name END`, schema, name)
	if err != nil {
		return t, err
	}
	if len(r.Rows) == 0 {
		return t, fmt.Errorf("The table %q does not exist", name)
	}
	if problem := r.Rows[0][2].Text; problem != "" {
		return t, fmt.Errorf("%q is %s", name, problem)
	}
	t.Schema, t.Name = r.Rows[0][0].Text, r.Rows[0][1].Text
	query := `SELECT pg_catalog.current_setting('client_encoding'), current_user,
		'on' IN (pg_catalog.current_setting('transaction_read_only'), pg_catalog.current_setting('default_transaction_read_only'))`
	for _, s := range pgSettings {
		query += ", pg_catalog.current_setting('" + s + "')"
	}
	if r, err = c.run(ctx, query); err != nil {
		return t, err
	}
	row := rowTexts(r.Rows[0])
	var user string
	if err := c.d.pool.QueryRowContext(ctx, "SELECT current_user").Scan(&user); err != nil {
		return t, err
	}
	t.settings = row[3:]
	switch {
	case row[0] != "UTF8": // the text of a value is wrong
		return t, fmt.Errorf("The client_encoding of the session is %s, not UTF8", row[0])
	case row[1] != user:
		return t, fmt.Errorf("The session has the role %q, but a write uses the role %q", row[1], user)
	case row[2] == "true":
		return t, errors.New("The session is read-only")
	}
	if n, err := strconv.Atoi(t.settings[pgDigits]); err != nil || n < 1 {
		return t, errors.New("The session does not show all digits. Set extra_float_digits to 1")
	}
	if !strings.HasPrefix(t.settings[pgDateStyle], "ISO") {
		// The names of time zones are not certain.
		col, err := pgColumn(ctx, c, t, nil, "^timestamptz$")
		if err != nil {
			return t, err
		}
		if col != "" {
			return t, fmt.Errorf("The time zone of the column %q is not certain. Set DateStyle to ISO", col)
		}
	}
	return t, nil
}

func rowTexts(row []Cell) (out []string) {
	for _, v := range row {
		out = append(out, v.Text)
	}
	return out
}

// pgColumn returns the first of the columns that has a server type with this
// name pattern, also inside an array, a domain, a range or a composite type.
// No columns means all columns.
func pgColumn(ctx context.Context, c *appConn, t Table, columns []string, pattern string) (string, error) {
	// Before version 14, pg_range has no rngmultitypid. The JSON gives NULL.
	r, err := c.run(ctx, `WITH RECURSIVE part (col, oid) AS (
			SELECT a.attname::text, a.atttypid
			FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
			WHERE n.nspname = $1::text::name AND c.relname = $2::text::name AND ($3::text[] IS NULL OR a.attname::text = ANY($3::text[]))
		UNION
			SELECT part.col, x.oid FROM part JOIN pg_catalog.pg_type p ON p.oid = part.oid
			CROSS JOIN LATERAL (
				SELECT p.typelem UNION ALL SELECT p.typbasetype
				UNION ALL SELECT a.atttypid FROM pg_catalog.pg_attribute a
					WHERE a.attrelid = p.typrelid AND a.attnum > 0 AND NOT a.attisdropped
				UNION ALL SELECT r.rngsubtype FROM pg_catalog.pg_range r
					WHERE p.oid IN (r.rngtypid, (pg_catalog.to_jsonb(r) ->> 'rngmultitypid')::oid)) x (oid)
			WHERE x.oid <> 0)
		SELECT part.col FROM part JOIN pg_catalog.pg_type p ON p.oid = part.oid
		JOIN pg_catalog.pg_namespace n ON n.oid = p.typnamespace
		WHERE n.nspname = 'pg_catalog' AND p.typname ~ $4::text LIMIT 1`, t.Schema, t.Name, columns, pattern)
	if err != nil || len(r.Rows) == 0 {
		return "", err
	}
	return r.Rows[0][0].Text, nil
}

func (postgresDialect) begin(ctx context.Context, c *appConn, _ Table) error {
	// With READ COMMITTED, a lock shows the newest values of the row.
	_, err := c.run(ctx, "BEGIN ISOLATION LEVEL READ COMMITTED")
	return err
}

func (postgresDialect) useSettings(ctx context.Context, c *appConn, t Table) error {
	if t.settings != nil {
		if _, err := c.run(ctx, "SELECT set_config(s.name, s.value, true) FROM unnest($1::text[], $2::text[]) s (name, value)",
			pgSettings, t.settings); err != nil {
			return err
		}
	}
	r, err := c.run(ctx, "SELECT current_setting('extra_float_digits')::int < 1")
	if err != nil {
		return err
	}
	col, err := pgColumn(ctx, c, t, t.PrimaryKey(), "^reg")
	if err != nil {
		return err
	}
	if col != "" {
		return fmt.Errorf("The key column %q has a reg type, so its text depends on the search_path", col)
	}
	if r.Rows[0][0].Text != "true" {
		return nil
	}
	if col, err = pgColumn(ctx, c, t, t.PrimaryKey(), "^float[48]$"); err != nil {
		return err
	}
	if col != "" {
		return fmt.Errorf("The key column %q does not show all digits. Set extra_float_digits to 1", col)
	}
	return nil
}

func (postgresDialect) value(c Column, v Cell, _ string) (any, error) {
	if c.Type == "bytea" {
		return nil, fmt.Errorf("The column %q has binary data", c.Name)
	}
	return v.Text, nil
}

func (postgresDialect) written(context.Context, *appConn, Change) error { return nil }

// notSaved is true for an ERROR. A FATAL error can come after the COMMIT.
func (postgresDialect) notSaved(_ *sql.Conn, err error) bool {
	var pg *pgconn.PgError
	return errors.Is(err, errRolledBack) || errors.As(err, &pg) && pg.SeverityUnlocalized == "ERROR"
}

func (postgresDialect) quoteText(s string) string {
	if !strings.Contains(s, `\`) && !strings.ContainsFunc(s, unicode.IsControl) {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\'', r == '\\':
			b.WriteRune(r)
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsControl(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return "E'" + b.String() + "'"
}
