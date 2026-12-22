package db

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMySQLConfig(t *testing.T) {
	c, err := mysqlConfig(Config{User: "u:x@y", Database: "d/b?c"}, "p@:/w")
	if err != nil {
		t.Fatal(err)
	}
	if c.Net != "tcp" || c.Addr != "localhost:3306" || c.User != "u:x@y" || c.Passwd != "p@:/w" || c.DBName != "d/b?c" ||
		c.TLSConfig != "preferred" || c.ParseTime || !c.ClientFoundRows || c.AllowAllFiles || c.MultiStatements || c.AllowCleartextPasswords {
		t.Errorf("got %+v", c)
	}
	for tls, want := range map[string]string{"disable": "false", "require": "skip-verify"} {
		c, err := mysqlConfig(Config{Host: "::1", Port: 3307, User: "u", Database: "d", TLS: tls}, "")
		if err != nil || c.TLSConfig != want || c.Addr != "[::1]:3307" {
			t.Errorf("%s: %+v %v", tls, c, err)
		}
	}
}

func rootDB(t *testing.T) *DB {
	c := dockerConfig(t, "mysql")
	c.User = "root"
	return open(t, c, testPassword)
}

func TestMySQLValues(t *testing.T) {
	t.Parallel()
	d := open(t, dockerConfig(t, "mysql"), testPassword)
	mustRun(t, d, "SET sql_mode = ''")
	recreate(t, d, "typed", "dt DATETIME, d DATE, ts TIMESTAMP(3) NULL, tm TIME, bits BIT(10), one BIT, "+
		"big BIGINT UNSIGNED, n DECIMAL(65,5), j JSON, e ENUM('a','b c'), s SET('x','y'), vb VARBINARY(5), b BINARY(2), "+
		"lb LONGBLOB, txt TEXT, f FLOAT, y YEAR, i INT")
	mustRun(t, d, "INSERT INTO typed VALUES ('0000-00-00 00:00:00', '0000-00-00', '2026-01-05 07:08:09.120', '-100:00:01', b'1000000001', b'1', "+
		"18446744073709551615, 123456789012345678901234567890123456789012345678901234567890.12345, '{\"a\": [1, null]}', "+
		"'b c', 'x,y', 'abc', 'a', 'text', 'é😀', 0.1, 2026, NULL)")
	want := []string{"0000-00-00 00:00:00", "0000-00-00", "2026-01-05 07:08:09.120", "-100:00:01", "513", "1",
		"18446744073709551615", "123456789012345678901234567890123456789012345678901234567890.12345", `{"a": [1, null]}`,
		"b c", "x,y", "<binary 3 B>", "<binary 2 B>", "<binary 4 B>", "é😀", "0.1", "2026", "NULL"}
	if got := rowText(mustRun(t, d, "SELECT * FROM typed")); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	table, err := d.Table(context.Background(), "", "typed")
	if err != nil {
		t.Fatal(err)
	}
	if got := rowText(d.Browse(context.Background(), table, 0, 10)); !reflect.DeepEqual(got, want) {
		t.Errorf("browse %q\nwant   %q", got, want)
	}
	// A match counts, also if the value does not change.
	if r := mustRun(t, d, "UPDATE typed SET y = 2026"); r.Affected != 1 {
		t.Errorf("affected %d", r.Affected)
	}
	// The check of the session must not change the result of these.
	mustRun(t, d, "DROP TABLE IF EXISTS no_such_t")
	if r := mustRun(t, d, "SHOW WARNINGS"); len(r.Rows) != 1 {
		t.Errorf("warnings %+v", r.Rows)
	}
	mustRun(t, d, "INSERT INTO typed (i) VALUES (1), (2)")
	if got := rowText(mustRun(t, d, "SELECT ROW_COUNT()")); !slices.Equal(got, []string{"2"}) {
		t.Errorf("row count %q", got)
	}
}

func TestMySQLSchema(t *testing.T) {
	t.Parallel()
	root := rootDB(t)
	for _, sql := range []string{
		"DROP DATABASE IF EXISTS schema_1", "DROP DATABASE IF EXISTS schema_2", "CREATE DATABASE schema_1", "CREATE DATABASE schema_2",
		"CREATE TABLE schema_2.only_2 (x INT PRIMARY KEY)", "CREATE TABLE schema_2.t (other INT)",
		"CREATE TABLE schema_1.t (id INT, name VARCHAR(20) DEFAULT 'a', p INT, PRIMARY KEY (id), KEY expr ((lower(name)), id), " +
			"CONSTRAINT far FOREIGN KEY (p) REFERENCES schema_2.only_2 (x))",
	} {
		mustRun(t, root, sql)
	}
	c := dockerConfig(t, "mysql")
	c.User, c.Database = "root", "schema_1"
	d := open(t, c, testPassword)
	mustRun(t, d, "USE schema_2") // the panel stays on the configured database
	if got := tablesOf(t, d); !reflect.DeepEqual(got, []Table{{Name: "t"}}) {
		t.Fatalf("tables %+v", got)
	}
	got, err := d.Table(context.Background(), "", "t")
	if err != nil {
		t.Fatal(err)
	}
	want := Table{Name: "t",
		Columns: []Column{{Name: "id", Type: "int", PK: 1}, {Name: "name", Type: "varchar(20)", Default: "a", Nullable: true},
			{Name: "p", Type: "int", Nullable: true}},
		Indexes: []Index{{Name: "expr", Columns: []string{"<expression>", "id"}}, {Name: "far", Columns: []string{"p"}},
			{Name: "PRIMARY", Columns: []string{"id"}, Unique: true}},
		ForeignKeys: []ForeignKey{{Name: "far", Columns: []string{"p"}, RefTable: "schema_2.only_2", RefColumns: []string{"x"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if _, err := d.Table(context.Background(), "", "only_2"); err == nil {
		t.Error("a table of a different database")
	}
}

// The state must be the same as the state of the server after each statement.
func TestMySQLTransaction(t *testing.T) {
	t.Parallel()
	d, inTx, ctx := rootDB(t), testSQL["mysql"].inTx, context.Background()
	for _, sql := range []string{"DROP DATABASE IF EXISTS tx_db", "CREATE DATABASE tx_db", "USE tx_db",
		"CREATE TABLE t (x INT PRIMARY KEY) ENGINE=InnoDB", "INSERT INTO t VALUES (1), (2)",
		"CREATE PROCEDURE commits() COMMIT", "CREATE PROCEDURE starts() START TRANSACTION", "CREATE PROCEDURE reads_t() SELECT * FROM t",
		"CREATE PROCEDURE fails() BEGIN START TRANSACTION; SELECT * FROM gone; END",
	} {
		mustRun(t, d, sql)
	}
	for _, c := range []struct {
		sql  string
		open bool // after BEGIN and the statement
	}{
		{"SELECT * FROM t", true},
		{"INSERT INTO t VALUES (9)", true},
		{"CREATE TEMPORARY TABLE tmp (x INT)", true},
		{"DROP TEMPORARY TABLE tmp", true},
		{"SET @a = 1", true},
		{"SET autocommit = 1", true}, // it is 1 before
		{"SAVEPOINT a", true},
		{"UNLOCK TABLES", true},
		{"USE tx_db", true},
		{"PREPARE p FROM 'COMMIT'", true},
		{"EXECUTE p", false},
		{"DEALLOCATE PREPARE p", true},
		{"CALL reads_t()", true},
		{"CALL commits()", false},
		{"CALL starts()", true},
		{"COMMIT AND CHAIN", true},
		{"ROLLBACK AND CHAIN", true},
		{"ROLLBACK WORK", false},
		{"START TRANSACTION READ ONLY", true},
		{"CREATE TABLE a (x INT)", false},
		{"ALTER TABLE a ADD y INT", false},
		{"CREATE INDEX i ON a (x)", false},
		{"DROP INDEX i ON a", false},
		{"RENAME TABLE a TO b", false},
		{"TRUNCATE TABLE b", false},
		{"DROP TABLE b", false},
		{"CREATE VIEW v AS SELECT 1", false},
		{"DROP VIEW v", false},
		{"CREATE FUNCTION f() RETURNS INT DETERMINISTIC RETURN 1", false},
		{"DROP FUNCTION f", false},
		{"CREATE DATABASE tx_db2", false},
		{"DROP DATABASE tx_db2", false},
		{"CREATE USER tx_user", false},
		{"GRANT SELECT ON tx_db.* TO tx_user", false},
		{"REVOKE SELECT ON tx_db.* FROM tx_user", false},
		{"SET PASSWORD FOR tx_user = 'x'", false},
		{"DROP USER tx_user", false},
		{"ANALYZE TABLE t", false},
		{"CHECK TABLE t", false},
		{"OPTIMIZE TABLE t", false},
		{"FLUSH TABLES", false},
		{"LOCK TABLES t READ", false},
		{"/*!40000 ALTER TABLE t COMMENT 'a' */", false},
		// The commit comes before the error.
		{"CREATE TABLE t (x INT)", false},
		{"DROP TABLE gone", false},
		{"CREATE TABLE", true},
		{"INSERT INTO t VALUES (1)", true},
		{"SELECT * FROM gone", true},
	} {
		mustRun(t, d, "UNLOCK TABLES")
		mustRun(t, d, "BEGIN")
		r := d.Run(ctx, stmt(c.sql), 0)
		if real := inTx(d); d.TxOpen() != c.open || real != c.open {
			t.Errorf("%s: TxOpen %v, server %v, want %v (%v)", c.sql, d.TxOpen(), real, c.open, r.Err)
		}
		mustRun(t, d, "ROLLBACK")
		if d.TxOpen() {
			t.Fatalf("%s: open after ROLLBACK", c.sql)
		}
	}
	// Without BEGIN.
	for _, c := range []struct {
		sql  string
		open bool
	}{
		{"SAVEPOINT a", false}, {"CREATE TABLE a (x INT)", false}, {"DROP TABLE a", false}, {"CALL starts()", true},
		{"CALL commits()", false}, {"CALL fails()", true}, {"COMMIT", false}, {"COMMIT AND CHAIN", true}, {"COMMIT AND NO CHAIN", false},
		{"XA START 'a'", true}, {"XA END 'a'", true}, {"XA ROLLBACK 'a'", false},
		// Without autocommit, each statement is in a transaction.
		{"SET autocommit = 0", true}, {"SELECT * FROM t", true}, {"COMMIT", true}, {"CREATE TABLE a (x INT)", true}, {"DROP TABLE a", true},
		{"SET @@session.autocommit = 1", false}, {"/*!40101 SET autocommit = 0 */", true}, {"SET @b = 1, autocommit = ON", false},
	} {
		if r := d.Run(ctx, stmt(c.sql), 0); d.TxOpen() != c.open {
			t.Errorf("%s: TxOpen %v (%v)", c.sql, d.TxOpen(), r.Err)
		}
	}
}

func TestMySQLDeadlock(t *testing.T) {
	t.Parallel()
	c := dockerConfig(t, "mysql")
	a, b, ctx := open(t, c, testPassword), open(t, c, testPassword), context.Background()
	recreate(t, a, "dead", "x INTEGER PRIMARY KEY, y INTEGER")
	mustRun(t, a, "INSERT INTO dead VALUES (1, 0), (2, 0)")
	mustRun(t, a, "BEGIN")
	mustRun(t, b, "BEGIN")
	mustRun(t, a, "UPDATE dead SET y = 1 WHERE x = 1")
	mustRun(t, b, "UPDATE dead SET y = 1 WHERE x = 2")
	first := make(chan Result)
	go func() { first <- a.Run(ctx, stmt("UPDATE dead SET y = 1 WHERE x = 2"), 0) }()
	time.Sleep(200 * time.Millisecond)
	second := b.Run(ctx, stmt("UPDATE dead SET y = 1 WHERE x = 1"), 0)
	other := <-first
	if (other.Err == nil) == (second.Err == nil) {
		t.Fatalf("no deadlock: %v, %v", other.Err, second.Err)
	}
	for d, r := range map[*DB]Result{a: other, b: second} {
		if dead := r.Err != nil; dead && !strings.Contains(r.Err.Error(), "1213") || d.TxOpen() == dead {
			t.Errorf("TxOpen %v, %v", d.TxOpen(), r.Err)
		}
		mustRun(t, d, "ROLLBACK")
	}
}

func TestMySQLPassword(t *testing.T) {
	t.Parallel()
	const odd = `q'u\o"te $x %41`
	root := rootDB(t)
	mustRun(t, root, "DROP USER IF EXISTS odd")
	mustRun(t, root, `CREATE USER odd IDENTIFIED BY 'q''u\\o"te $x %41'`)
	mustRun(t, root, "GRANT SELECT ON dbterm.* TO odd")
	c := dockerConfig(t, "mysql")
	c.User = "odd"
	for _, tls := range []string{"disable", "prefer", "require"} {
		c.TLS = tls
		mustRun(t, open(t, c, odd), "SELECT 1")
	}
}
