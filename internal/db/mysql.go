package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"

	"dbterm/internal/sqltext"
)

type mysqlDialect struct {
	server driver.Connector // makes the connections for KILL QUERY; set by open
}

func (*mysqlDialect) sql() sqltext.Dialect                          { return sqltext.MySQL }
func (*mysqlDialect) placeholder(int) string                        { return "?" }
func (*mysqlDialect) quoteIdent(s string) string                    { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }
func (*mysqlDialect) selectColumn(_ Column, r string) string        { return r }
func (*mysqlDialect) rowOrder(Table) string                         { return "" }
func (*mysqlDialect) lost(ctx context.Context, conn *sql.Conn) bool { return serverLost(ctx, conn) }

func (*mysqlDialect) binary(columnType string) bool {
	return strings.Contains(columnType, "BLOB") || strings.Contains(columnType, "BINARY") ||
		columnType == "GEOMETRY" || columnType == "VECTOR"
}

func mysqlConfig(c Config, password string) (*mysql.Config, error) {
	c.Driver = "mysql"
	c, err := ServerConfig(c)
	if err != nil {
		return nil, err
	}
	m := mysql.NewConfig()
	m.User, m.Passwd, m.DBName = c.User, password, c.Database
	m.Net, m.Addr = "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	m.TLSConfig = map[string]string{"disable": "false", "prefer": "preferred", "require": "skip-verify"}[c.TLS]
	m.ClientFoundRows = true
	// The server sends all results as text. The driver parses the numbers, so
	// the zeros of ZEROFILL and of FLOAT(7,2) or DOUBLE(7,2) are lost.
	m.InterpolateParams = true
	m.MaxAllowedPacket = 0        // ask the server, because a larger statement costs the session
	m.Logger = &mysql.NopLogger{} // the default writes on the screen
	return m, m.Apply(mysql.Charset("utf8mb4", ""))
}

func (m *mysqlDialect) open(_ context.Context, c Config, password string) (*sql.DB, error) {
	config, err := mysqlConfig(c, password)
	if err != nil {
		return nil, err
	}
	if m.server, err = mysql.NewConnector(config); err != nil {
		return nil, err
	}
	return openServer(connector{m.server, func(ctx context.Context, dc driver.Conn) (driver.Conn, error) {
		my := &mysqlConn{mysqlDriverConn: dc.(mysqlDriverConn)}
		// The server can have a different default. The state of the
		// transaction would then be wrong.
		if _, err := my.ExecContext(ctx, "SET autocommit = 1", nil); err != nil {
			return nil, err
		}
		if c.ReadOnly {
			if _, err := my.ExecContext(ctx, "SET SESSION TRANSACTION READ ONLY", nil); err != nil {
				return nil, err
			}
		}
		rows, err := my.QueryContext(ctx, "SELECT CONNECTION_ID()", nil)
		if err != nil {
			return nil, err
		}
		id := make([]driver.Value, 1)
		if err := errors.Join(rows.Next(id), rows.Close()); err != nil {
			return nil, err
		}
		my.id = fmt.Sprint(id[0])
		return my, nil
	}}), nil
}

// mysqlDriverConn has the methods of the driver connection.
type mysqlDriverConn interface {
	driver.Conn
	driver.Pinger
	driver.ExecerContext
	driver.QueryerContext
	driver.ConnPrepareContext
	driver.ConnBeginTx
	driver.NamedValueChecker
	driver.SessionResetter
	driver.Validator
}

type mysqlConn struct {
	mysqlDriverConn
	id string
}

// ResetSession finds a dead connection before a schema read uses it. The check
// of the driver does nothing on Windows.
func (c *mysqlConn) ResetSession(ctx context.Context) error {
	if err := c.mysqlDriverConn.ResetSession(ctx); err != nil {
		return err
	}
	if c.Ping(ctx) != nil {
		return driver.ErrBadConn
	}
	return nil
}

// cancel sends KILL QUERY on a new connection, because the pool can be busy.
func (m *mysqlDialect) cancel(ctx context.Context, conn *sql.Conn) (context.Context, context.CancelFunc, func() bool) {
	var id string
	conn.Raw(func(dc any) error {
		id = dc.(*mysqlConn).id
		return nil
	})
	return serverCancel(ctx, func(ctx context.Context) error {
		dc, err := m.server.Connect(ctx)
		if err != nil {
			return err
		}
		defer dc.Close()
		_, err = dc.(driver.ExecerContext).ExecContext(ctx, "KILL QUERY "+id, nil)
		return err
	})
}

// txUnsure is false for the statements that cannot change the state. The server
// has the true state, also after a commit inside a stored procedure.
//
// ponytail: txOpen clears the diagnostics. After each statement that needs it,
// a separate run of SHOW WARNINGS, SHOW ERRORS or ROW_COUNT() gives a wrong
// result. In one script it is correct, because txOpen waits. Read the status
// flag of the server if the driver shows it one day.
func (*mysqlDialect) txUnsure(keyword string, open bool) bool {
	switch keyword {
	case "SELECT", "INSERT", "UPDATE", "DELETE", "REPLACE", "WITH", "(", "TABLE", "VALUES",
		"SHOW", "EXPLAIN", "DESCRIBE", "DESC":
		return false
	case "SET", "CALL", "EXECUTE", "XA", "COMMIT", "ROLLBACK":
		return true
	}
	// Many other statements commit an open transaction, also if they fail.
	// A "/*!" comment can contain each statement.
	return open || strings.HasPrefix(keyword, "/*")
}

// txOpen tests if a savepoint stays. Without a transaction, and with
// autocommit, the server forgets it immediately. The test changes nothing in
// the transaction. A BEGIN here would commit it.
func (*mysqlDialect) txOpen(conn *sql.Conn) bool {
	ctx, cancel := context.WithTimeout(context.Background(), connectLimit)
	defer cancel()
	if _, err := conn.ExecContext(ctx, "SAVEPOINT dbterm_probe"); err != nil {
		return true // for example, after XA END
	}
	_, err := conn.ExecContext(ctx, "RELEASE SAVEPOINT dbterm_probe")
	return !errors.Is(err, &mysql.MySQLError{Number: 1305}) // it does not exist
}

func (*mysqlDialect) txFailed(*sql.Conn) bool { return false }

// place reads the bytes of the name, because the session can have a different
// character set.
func (*mysqlDialect) place(ctx context.Context, conn *sql.Conn) (string, error) {
	var database sql.NullString // NULL if there is none
	err := conn.QueryRowContext(ctx, "SELECT CAST(DATABASE() AS BINARY)").Scan(&database)
	return database.String, err
}

// canWrite looks for the names in all databases. The server does not check what
// a function says about its writes, so each stored function counts.
func (*mysqlDialect) canWrite(ctx context.Context, pool *sql.DB, stmt string) bool {
	names, ok := sqltext.Names(sqltext.MySQL, stmt)
	if !ok {
		return true
	}
	args := make([]any, len(names))
	for i, n := range names {
		args[i] = n
	}
	return askWrites(ctx, pool, `SELECT EXISTS (SELECT 1 FROM information_schema.routines
		WHERE routine_type = 'FUNCTION' AND routine_name IN (?`+strings.Repeat(", ?", len(names)-1)+"))", args...)
}

func (*mysqlDialect) withAffected(ctx context.Context, conn *sql.Conn) (n int64, err error) {
	err = conn.QueryRowContext(ctx, "SELECT ROW_COUNT()").Scan(&n)
	return n, err
}

// tables and table read the configured database. The connections of the pool
// never change it.
func (*mysqlDialect) tables(ctx context.Context, pool *sql.DB) ([]Table, error) {
	var out []Table
	err := scanRows(ctx, pool, `SELECT table_name, table_type <> 'BASE TABLE' FROM information_schema.tables
		WHERE table_schema = DATABASE() ORDER BY table_name`,
		func(rows *sql.Rows) error {
			var t Table
			err := rows.Scan(&t.Name, &t.View)
			out = append(out, t)
			return err
		})
	return out, err
}

func (*mysqlDialect) table(ctx context.Context, q querier, _, name string) (Table, error) {
	t := Table{Name: name}
	err := q.QueryRowContext(ctx, `SELECT table_type <> 'BASE TABLE' FROM information_schema.tables
		WHERE table_schema = DATABASE() AND table_name = ?`, name).Scan(&t.View)
	if errors.Is(err, sql.ErrNoRows) {
		return t, fmt.Errorf("table %q does not exist", name)
	}
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, q, `SELECT c.column_name, c.column_type, COALESCE(c.column_default, ''), c.is_nullable = 'YES', COALESCE(k.seq_in_index, 0)
		FROM information_schema.columns c
		LEFT JOIN information_schema.statistics k ON k.table_schema = c.table_schema AND k.table_name = c.table_name
			AND k.column_name = c.column_name AND k.index_name = 'PRIMARY'
		WHERE c.table_schema = DATABASE() AND c.table_name = ? ORDER BY c.ordinal_position`, scanColumn(&t), name)
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, q, `SELECT index_name, non_unique = 0, COALESCE(column_name, '<expression>')
		FROM information_schema.statistics
		WHERE table_schema = DATABASE() AND table_name = ? ORDER BY index_name, seq_in_index`, scanIndex(&t), name)
	if err != nil {
		return t, err
	}
	err = scanRows(ctx, q, `SELECT constraint_name, column_name,
			IF(referenced_table_schema = DATABASE(), referenced_table_name, CONCAT(referenced_table_schema, '.', referenced_table_name)),
			referenced_column_name
		FROM information_schema.key_column_usage
		WHERE table_schema = DATABASE() AND table_name = ? AND referenced_table_name IS NOT NULL
		ORDER BY constraint_name, ordinal_position`, scanForeignKey(&t), name)
	return t, err
}

// sessionTable reads the CREATE statement, because the information schema does
// not show temporary tables.
func (*mysqlDialect) sessionTable(ctx context.Context, c *appConn, schema, name string) (Table, error) {
	t := Table{Name: name}
	r, err := c.run(ctx, `SELECT COALESCE(DATABASE(), ''), @@lower_case_table_names, COALESCE(@@character_set_results, 'NULL'), @@time_zone,
		IF(FIND_IN_SET('`+mysqlPad+`', @@sql_mode), '`+mysqlPad+`', '')`)
	if err != nil {
		return t, err
	}
	row, own := rowTexts(r.Rows[0]), c.d.config.Database
	if schema == "" {
		schema = row[0]
	}
	if schema != own && (row[1] == "0" || !strings.EqualFold(schema, own)) {
		return t, fmt.Errorf("The table %q is in the database %q. This connection edits only %q", name, schema, own)
	}
	// In a different character set, the text of a value is wrong.
	if row[2] != "utf8mb4" {
		return t, fmt.Errorf("The character_set_results of the session is %s, not utf8mb4", row[2])
	}
	t.settings = row[3:]
	if r, err = c.run(ctx, "SHOW CREATE TABLE "+c.d.tableName(t)); err != nil {
		return t, err
	}
	if strings.HasPrefix(r.Rows[0][1].Text, "CREATE TEMPORARY") {
		return t, fmt.Errorf("%q is a temporary table", name)
	}
	// The name of this variable depends on the server version.
	r, err = c.run(ctx, "SHOW SESSION VARIABLES WHERE variable_name IN ('transaction_read_only', 'tx_read_only') AND value = 'ON'")
	if err != nil {
		return t, err
	}
	if len(r.Rows) > 0 {
		return t, errors.New("The session is read-only")
	}
	const roles = "SELECT COALESCE(CURRENT_ROLE(), 'NONE')"
	if r, err = c.run(ctx, roles); errors.Is(err, &mysql.MySQLError{Number: 1305}) { // a server without roles
		return t, nil
	} else if err != nil {
		return t, err
	}
	var pool string
	if err := c.d.pool.QueryRowContext(ctx, roles).Scan(&pool); err != nil {
		return t, err
	}
	if now := r.Rows[0][0].Text; now != pool {
		return t, fmt.Errorf("The session has the role %s, but a write uses the role %s", now, pool)
	}
	return t, nil
}

func (*mysqlDialect) begin(ctx context.Context, c *appConn, t Table) error {
	// Without a strict mode, the server cuts a value and gives only a warning.
	// The second mode stores a 0 in an AUTO_INCREMENT column. The method
	// written needs the notes in English.
	if _, err := c.run(ctx, `SET SESSION sql_mode =
		CONCAT_WS(',', NULLIF(@@sql_mode, ''), 'STRICT_ALL_TABLES,NO_AUTO_VALUE_ON_ZERO'),
		sql_notes = 1, lc_messages = 'en_US'`); err != nil {
		return err
	}
	// A normal user has no right to set this, so set it only if it is wrong.
	r, err := c.run(ctx, "SELECT @@max_error_count")
	if err != nil {
		return err
	}
	if r.Rows[0][0].Text == "0" {
		if _, err := c.run(ctx, "SET SESSION max_error_count = 1024"); err != nil {
			return fmt.Errorf("The max_error_count of the server is 0, so the app cannot see if the server cuts a value: %w", err)
		}
	}
	r, err = c.run(ctx, `SELECT t.engine FROM information_schema.tables t LEFT JOIN information_schema.engines e ON e.engine = t.engine
		WHERE t.table_schema = DATABASE() AND t.table_name = ? AND COALESCE(e.transactions, 'NO') <> 'YES'`, t.Name)
	if err != nil {
		return err
	}
	if len(r.Rows) > 0 {
		return fmt.Errorf("The engine %s of the table %q has no transactions", r.Rows[0][0].Text, t.Name)
	}
	_, err = c.run(ctx, "START TRANSACTION")
	return err
}

// mysqlPad is the SQL mode that shows a CHAR with the spaces at its end.
const mysqlPad = "PAD_CHAR_TO_FULL_LENGTH"

var mysqlOffset = regexp.MustCompile(`^[+-]\d+:\d+$`)

func (*mysqlDialect) useSettings(ctx context.Context, c *appConn, t Table) error {
	if t.settings != nil {
		if _, err := c.run(ctx, "SET SESSION time_zone = ?, sql_mode = CONCAT_WS(',', NULLIF(REPLACE(@@sql_mode, '"+mysqlPad+"', ''), ''), NULLIF(?, ''))",
			t.settings[0], t.settings[1]); err != nil {
			return err
		}
	}
	for _, col := range t.keyColumns() {
		switch mysqlType(col) {
		case "float":
			return fmt.Errorf("The key column %q does not show all digits, because its type is FLOAT", col.Name)
		case "timestamp":
			// Two rows show the same text in the hour that summer time repeats.
			r, err := c.run(ctx, "SELECT IF(@@time_zone = 'SYSTEM', @@system_time_zone, @@time_zone)")
			if err != nil {
				return err
			}
			if zone := r.Rows[0][0].Text; !strings.EqualFold(zone, "UTC") && !mysqlOffset.MatchString(zone) {
				return fmt.Errorf("The key column %q is a TIMESTAMP, and the time zone %s can repeat an hour. Set time_zone to '+00:00'", col.Name, zone)
			}
		}
	}
	return nil
}

// mysqlType returns the type without the length and the options.
func mysqlType(c Column) string {
	i := strings.IndexAny(c.Type+" ", " (")
	return strings.ToLower(c.Type[:i])
}

// mysqlBinary matches the types that show binary data.
var mysqlBinary = regexp.MustCompile(`blob|binary|vector|geom|point|linestring|polygon`)

var mysqlLabel = regexp.MustCompile(`'((?:[^']|'')*)'`)

func (*mysqlDialect) value(c Column, v Cell, _ string) (any, error) {
	text, typ := strings.TrimSpace(v.Text), mysqlType(c)
	if mysqlBinary.MatchString(typ) {
		return nil, fmt.Errorf("The column %q has binary data", c.Name)
	}
	n, err := strconv.ParseInt(text, 10, 64)
	u, uerr := strconv.ParseUint(text, 10, 64)
	switch typ {
	case "bit", "tinyint", "smallint", "mediumint", "int", "bigint":
		// The server takes the bytes of a text for BIT, and rounds "1.5" for
		// the other types.
		switch {
		case uerr == nil:
			return u, nil
		case err == nil && typ != "bit":
			return n, nil
		}
		return nil, fmt.Errorf("%s is not a number for the column %q", short(v), c.Name)
	case "enum", "set":
		// The server takes a number that is not a label as a position.
		isLabel := func(m []string) bool { return m[1] == v.Text }
		if (err == nil || uerr == nil) && !slices.ContainsFunc(mysqlLabel.FindAllStringSubmatch(c.Type, -1), isLabel) {
			return nil, fmt.Errorf("%s is not a value of the column %q", short(v), c.Name)
		}
	}
	return v.Text, nil
}

// mysqlCut matches a note about a column.
var mysqlCut = regexp.MustCompile(` for column '.*' at row \d+$`)

// written finds the notes for a cut value. The strict mode gives no error for
// the time of a DATE, or for spaces at the end. A generated column can also
// have a note, but the user did not type its value.
func (*mysqlDialect) written(ctx context.Context, c *appConn, change Change) error {
	r, err := c.run(ctx, "SHOW WARNINGS")
	if err != nil {
		return err
	}
	for _, row := range r.Rows {
		code, note := row[1].Text, row[2].Text
		if code != "1265" && code != "1292" {
			continue
		}
		typed := !mysqlCut.MatchString(note)
		for name := range change.New {
			typed = typed || strings.Contains(note, " for column '"+name+"' at row ")
		}
		if typed {
			return errors.New(note)
		}
	}
	return nil
}

// notSaved knows only the errors that end the transaction: a deadlock, and a
// conflict in a group of servers.
func (*mysqlDialect) notSaved(_ *sql.Conn, err error) bool {
	return errors.Is(err, &mysql.MySQLError{Number: 1213}) || errors.Is(err, &mysql.MySQLError{Number: 3101})
}

func (*mysqlDialect) quoteText(s string) string {
	parts := splitControls(s, "\n\r\t", func(r rune) string {
		// CHAR takes the bytes of the character.
		return "CHAR(" + strings.Trim(strings.ReplaceAll(fmt.Sprint([]byte(string(r))), " ", ", "), "[]") + " USING utf8mb4)"
	},
		strings.NewReplacer(`\`, `\\`, "'", "''", "\n", `\n`, "\r", `\r`, "\t", `\t`))
	if len(parts) == 1 {
		return parts[0]
	}
	return "CONCAT(" + strings.Join(parts, ", ") + ")"
}

// splitControls returns s as quoted texts, and as code for the control
// characters that are not in keep.
func splitControls(s, keep string, code func(rune) string, escape *strings.Replacer) (parts []string) {
	special := func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune(keep, r) }
	for s != "" {
		i := strings.IndexFunc(s, special)
		if i < 0 {
			i = len(s)
		}
		if i > 0 {
			parts, s = append(parts, "'"+escape.Replace(s[:i])+"'"), s[i:]
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		parts, s = append(parts, code(r)), s[n:]
	}
	if parts == nil {
		return []string{"''"}
	}
	return parts
}
