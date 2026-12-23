package sqltext

import (
	"strings"
	"testing"
)

func TestFirstKeyword(t *testing.T) {
	for _, c := range []struct {
		d         Dialect
		src, want string
	}{
		{SQLite, "/* a */ -- b\nselect 1", "SELECT"},
		{SQLite, "\ufeff with a as (select 1) select 1", "WITH"},
		{MySQL, "# c\nselect 1", "SELECT"},
		{SQLite, "(select 1)", "("},
		{SQLite, "-- only", ""},
		{SQLite, "", ""},
	} {
		if got := FirstKeyword(c.d, c.src); got != c.want {
			t.Errorf("%q: got %q, want %q", c.src, got, c.want)
		}
	}
}

func TestReturnsRows(t *testing.T) {
	check := func(d Dialect, src string, want bool) {
		if got := ReturnsRows(d, src); got != want {
			t.Errorf("%d %q: got %v", d, src, got)
		}
	}
	for _, w := range strings.Fields("SELECT WITH VALUES TABLE SHOW EXPLAIN PRAGMA DESCRIBE DESC CALL FETCH EXECUTE (") {
		check(SQLite, w+" x", true)
		check(Postgres, strings.ToLower(w)+" x", true)
	}
	for _, w := range strings.Fields("CHECK ANALYZE OPTIMIZE REPAIR CHECKSUM") {
		check(MySQL, w+" TABLE a", true)
		check(Postgres, w+" a", false)
	}
	check(Postgres, "INSERT INTO a VALUES (1) RETURNING id", true)
	check(SQLite, "delete from a returning *", true)
	check(Postgres, "INSERT INTO a VALUES ('returning')", false)
	check(SQLite, `UPDATE a SET "returning" = 1 -- returning`, false)
	check(Postgres, "CREATE RULE r AS ON DELETE TO a DO (DELETE FROM b RETURNING *)", false)
	check(SQLite, "CREATE TABLE a(b int)", false)
	check(SQLite, "", false)
}

func TestTx(t *testing.T) {
	for want, list := range map[TxEffect][]string{
		TxBegin: {"BEGIN", "begin immediate", "START TRANSACTION", "-- a\nBEGIN"},
		TxEnd: {"COMMIT", "END", "ROLLBACK", "ABORT", "PREPARE TRANSACTION 'x'", "commit and no chain",
			"ROLLBACK AND NO CHAIN"},
		TxNone: {"ROLLBACK TO SAVEPOINT a", "ROLLBACK TO a", "ROLLBACK TRANSACTION TO a", "SELECT 1",
			"COMMIT AND CHAIN", "rollback work and chain", "END AND CHAIN", "START REPLICA",
			"PREPARE p AS SELECT 1", "SAVEPOINT a", ""},
	} {
		for _, src := range list {
			if got := Tx(Postgres, src); got != want {
				t.Errorf("%q: got %d, want %d", src, got, want)
			}
		}
	}
	if Tx(MySQL, "# c\nCOMMIT") != TxEnd {
		t.Error("MySQL # comment")
	}
}

func TestConnName(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"-- @conn shop\nSELECT 1", "shop"},
		{"\ufeff\r\n  -- report\r\n\r\n--@conn  my shop db  \r\nSELECT 1", "my shop db"},
		{"-- @conn shop", "shop"},
		{"-- @conn\u00a0shop\nSELECT 1", "shop"}, // a space from a web page
		{"-- @conn shop\n/* a */ -- @conn shop\nSELECT 1", "shop"},
		{"-- a\r-- @conn shop\rSELECT 1", "shop"},
		// Comments, empty parts and DELIMITER are not statements.
		{"/* a */\n-- @conn shop", "shop"},
		{"/* a\n b */ -- @conn shop\nSELECT 1", "shop"},
		{"/* a /* b */ c */\n-- @conn shop\nSELECT 1", "shop"},
		{"# a\n-- @conn shop\nSELECT 1", "shop"},
		{";\n-- @conn shop\nSELECT 1", "shop"},
		{"delimiter //\n-- @conn shop\nSELECT 1//", "shop"},
		// Not a comment before the first statement.
		{"SELECT 1; -- @conn shop", ""},
		{"SELECT 1;\n-- @conn shop", ""},
		{"SELECT 1;\n/* @conn shop */", ""},
		{"SELECT '\n-- @conn shop\n'", ""},
		// Other words before it.
		{"-- see @conn shop", ""},
		{"-- me@conn shop\n/* a@conn.example */\n# 1@conn.example", ""},
		{"-- @con shop\n-- @ conn shop\n-- conn shop", ""},
		// The user switched it off.
		{"-- -- @conn shop\nSELECT 1", ""},
		{"-- --@conn shop\nSELECT 1", ""},
		{"-- -- -- @conn shop\nSELECT 1", ""},
		{"-- -- @conn other\n-- @conn shop\nSELECT 1", "shop"},
		{"", ""},
	} {
		if got, err := ConnName(c.src); got != c.want || err != nil {
			t.Errorf("%q: got %q %v", c.src, got, err)
		}
	}
	for _, src := range []string{
		"-- @conn: other", "-- @conn=other", "-- @Conn other", "-- @CONN other", "-- @conn", "-- @conn \n",
		"/* @conn other */", "/** @conn other */", "/*\n * @conn other\n */", "/*\n * Report\n * @conn other\n */",
		"/*@conn other", "# @conn other", "#@conn: other", "-- * @conn other", "-- \u200b@conn other", "-- @conn\u200bother",
		"-- @conn shop\n-- @conn other", "-- @conn shop\n-- @conn Shop", "-- @conn shop\n/* @conn shop */",
		"--- @conn other", "---- @conn other ----", "--! @conn other", "-- - @conn other", "-- <@conn other>", "-- [@conn other]",
		"/*-- @conn other */", "/*\n-- @conn other\n*/", "-- @connection other", "-- @connshop", "-- @Conn_shop", "/* @connect */", "## @conn other",
		"# -- @conn other", "-- \"@conn\" other", "-- @@conn other", "-- -- @conn: other", "---- -- @conn other", "-- → @conn other",
		"-- a\n\n/* b */ -- @conn: other", ";-- @conn=other", "--@conn=other",
	} {
		got, err := ConnName(src + "\nDELETE FROM t")
		if got != "" || err == nil || !strings.Contains(err.Error(), "-- @conn name") {
			t.Errorf("%q: got %q %v", src, got, err)
		}
	}
}

func TestEditableTable(t *testing.T) {
	for _, c := range []struct {
		d             Dialect
		src           string
		schema, table string
	}{
		{SQLite, "SELECT * FROM orders WHERE a IN (SELECT 1 FROM b) ORDER BY id LIMIT 5", "", "orders"},
		{Postgres, `select id, "Name" from "Shop"."Orders"`, "Shop", "Orders"},
		{Postgres, `SELECT Id FROM Shop.ORDERS OFFSET 2;`, "shop", "orders"},
		{Postgres, `SELECT * FROM "a""b"`, "", `a"b`},
		{Postgres, `SELECT * FROM Äb`, "", "Äb"},
		{SQLite, "SELECT [a b] FROM Main.[My Table]", "Main", "My Table"},
		{SQLite, `SELECT * FROM "T"`, "", "T"},
		{MySQL, "SELECT `id` FROM `a``b` # c", "", "a`b"},
		{MySQL, "SELECT * FROM Orders WHERE n = 'group union' LIMIT 1", "", "Orders"},
		{SQLite, "SELECT * FROM t WHERE a IN (SELECT b FROM u GROUP BY b)", "", "t"},
	} {
		s, n, ok := EditableTable(c.d, c.src)
		if s != c.schema || n != c.table || !ok {
			t.Errorf("%q: got %q %q %v", c.src, s, n, ok)
		}
	}
	for d, list := range map[Dialect][]string{
		SQLite: {
			"SELECT * FROM a JOIN b ON a.id = b.id", "SELECT * FROM a, b", "SELECT * FROM a GROUP BY x",
			"SELECT * FROM a HAVING 1", "SELECT DISTINCT a FROM t", "SELECT DISTINCT * FROM t",
			"SELECT * FROM a UNION SELECT * FROM b", "SELECT count(*) FROM a", "SELECT id AS x FROM a",
			"SELECT id x FROM a", "SELECT a+1 FROM t", "SELECT * FROM orders o", "SELECT * FROM orders AS o",
			"SELECT * FROM a WHERE 1 GROUP BY x", "SELECT * FROM a WHERE 1 HAVING 1",
			"SELECT * FROM a WHERE 1 UNION SELECT * FROM b", "SELECT * FROM a ORDER BY 1 INTERSECT SELECT 1",
			"SELECT * FROM a WHERE 1 EXCEPT SELECT 1", "SELECT * FROM a WHERE 1 WINDOW w AS ()",
			"SELECT * FROM a LIMIT 1 INTO b", "SELECT * FROM a.b.c", "SELECT a.id FROM a",
			"SELECT * FROM (SELECT 1)", "SELECT * FROM f(1)", "SELECT 1 FROM a", "SELECT 'x' FROM a",
			"SELECT null FROM a", "SELECT current_timestamp FROM a", "SELECT FROM a", "SELECT id, FROM a",
			"SELECT * FROM", "SELECT * FROM a.", "SELECT * FROM 'a'", `SELECT * FROM "a`, `SELECT * FROM ""`,
			"SELECT * FROM a; DELETE FROM b", "SELECT * FROM a WHERE 1; SELECT 2",
			"WITH a AS (SELECT 1) SELECT * FROM a", "DELETE FROM a", "",
		},
		Postgres: {"SELECT id, E'x' FROM t", "SELECT * FROM E'x'", "SELECT * FROM ONLY a", "SELECT * FROM [a]", "SELECT * FROM `a`", `SELECT * FROM U&"a"`},
		MySQL: {
			"SELECT UTC_DATE FROM t", "SELECT utc_time FROM t", "SELECT UTC_TIMESTAMP FROM t", `SELECT * FROM "a"`, `SELECT "id" FROM a`, "SELECT * FROM a$b",
			"SELECT * FROM a /*! JOIN b */", "SELECT * FROM a WHERE 1 /*!UNION SELECT * FROM b*/",
			"SELECT * FROM a WHERE 1 /*M! UNION SELECT * FROM b */",
		},
	} {
		for _, src := range list {
			if s, n, ok := EditableTable(d, src); ok || s != "" || n != "" {
				t.Errorf("%d %q: got %q %q %v", d, src, s, n, ok)
			}
		}
	}
}

func TestTrimComments(t *testing.T) {
	for in, want := range map[string]string{
		"-- a\n/* b */ SELECT 1 -- c": "SELECT 1 -- c", "SELECT 1": "SELECT 1", "-- a": "", "": "",
	} {
		if got := TrimComments(SQLite, in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestNeedsClientData(t *testing.T) {
	for _, c := range []struct {
		d    Dialect
		sql  string
		want bool
	}{
		{Postgres, "COPY t FROM STDIN", true},
		{Postgres, `/* a */ copy "a".t (b, c) from /* b */ stdin WITH (FORMAT csv)`, true},
		{Postgres, "COPY t FROM STDOUT", true}, // PostgreSQL accepts this
		{Postgres, "COPY t TO STDIN", false},
		{Postgres, "COPY t FROM '/a/stdin'", false},
		{Postgres, "COPY t TO STDOUT", false},
		{Postgres, "COPY (SELECT * FROM stdin) TO '/a'", false},
		{Postgres, "SELECT * FROM stdin", false},
		{MySQL, "LOAD DATA LOCAL INFILE 'a' INTO TABLE t", true},
		{MySQL, "load xml concurrent local infile 'a' INTO TABLE t", true},
		{MySQL, "LOAD DATA INFILE 'LOCAL' INTO TABLE t", false},
		{MySQL, "SELECT local FROM load_t", false},
		{SQLite, "COPY t FROM STDIN", false},
	} {
		if got := NeedsClientData(c.d, c.sql); got != c.want {
			t.Errorf("%q: got %v", c.sql, got)
		}
	}
}

func TestCopiesToClient(t *testing.T) {
	for sql, want := range map[string]bool{
		"COPY t TO STDOUT": true, "copy (SELECT 1) to stdout (FORMAT csv)": true, "COPY t TO STDIN": true,
		"COPY t FROM STDIN": false, "COPY t TO '/a/stdout'": false, "SELECT 1 TO STDOUT": false,
	} {
		if got := CopiesToClient(Postgres, sql); got != want {
			t.Errorf("%q: got %v", sql, got)
		}
	}
}

func TestReadsDiagnostics(t *testing.T) {
	for sql, want := range map[string]bool{
		"SELECT row_count()": true, "SHOW WARNINGS LIMIT 5": true, "show errors": true, "SHOW COUNT(*) WARNINGS": true,
		"INSERT INTO log SELECT ROW_COUNT ()": true, "GET DIAGNOSTICS @n = NUMBER": true, "SELECT @@warning_count": true, "SELECT FOUND_ROWS()": true,
		"SHOW TABLES": false, "SELECT * FROM errors": false, "SELECT 'ROW_COUNT'": false, "": false,
	} {
		if got := ReadsDiagnostics(MySQL, sql); got != want {
			t.Errorf("%q: got %v", sql, got)
		}
	}
	if ReadsDiagnostics(Postgres, "SELECT row_count()") {
		t.Error("PostgreSQL")
	}
}

func TestNames(t *testing.T) {
	for _, c := range []struct {
		d    Dialect
		sql  string
		want string // "-" if the text does not tell all names
	}{
		{Postgres, `SELECT Log(m), s.F, "A""b"(1), é FROM "Public".T s -- no`, `select log m s f A"b é from Public t`},
		{Postgres, "SELECT 'f(1)', E'g', $$h$$, a$b(1), a, A", "select a$b a"},
		{Postgres, `SELECT U&"\0066"(1)`, "-"},
		{Postgres, `SELECT u & b := 1`, "select u b"},
		{MySQL, "SELECT Sum (i), `a``B`, \"c\", 1f(2) # no", "SELECT Sum i a`B c 1f 2"},
		{MySQL, "SELECT @a := 1", "-"},
		{MySQL, "SELECT 1 /*!80000 , f(a) */", "-"},
		{MySQL, "SELECT 1 /*M! , f(a) */", "-"},
		{MySQL, "SELECT a$b(1)", "-"}, // the scanner splits this name
		{MySQL, "SELECT ':=', ':' = '='", "SELECT"},
		// The session can read a backslash in a string in a different way.
		{Postgres, `SELECT 'a\', f(1), 'b'`, "-"},
		{Postgres, `SELECT E'a\'', f(1)`, "-"},
		{Postgres, `SELECT $$a\$$, "b\"(1)`, `select b\`},
		{MySQL, `SELECT 'a\', f(1), 'b'`, "-"},
		{MySQL, `SELECT "a\", f(1), "b"`, "-"},
		{MySQL, "SELECT `a\\`, 'b'", `SELECT a\`},
		// With an argument, this function changes the session.
		{MySQL, "SELECT last_insert_id (x) FROM t", "-"},
		{MySQL, "SELECT `LAST_INSERT_ID`(5)", "-"},
		{MySQL, "SELECT LAST_INSERT_ID( /* a */ ), last_insert_id FROM t", "SELECT LAST_INSERT_ID last_insert_id FROM t"},
		{Postgres, "SELECT last_insert_id(x)", "select last_insert_id x"},
	} {
		names, ok := Names(c.d, c.sql)
		got := strings.Join(names, " ")
		if !ok {
			got = "-"
		}
		if got != c.want {
			t.Errorf("%q: got %q, want %q", c.sql, got, c.want)
		}
	}
}

func TestCommits(t *testing.T) {
	for sql, want := range map[string]bool{
		"COMMIT": true, "/* a */ commit and chain": true, "END": true, "PREPARE TRANSACTION 'x'": true, "XA COMMIT 'x'": true,
		"ROLLBACK": false, "PREPARE p AS SELECT 1": false, "XA ROLLBACK 'x'": false, "INSERT INTO commit VALUES (1)": false, "": false,
	} {
		if got := Commits(MySQL, sql); got != want {
			t.Errorf("%q: got %v", sql, got)
		}
	}
}

func TestMovesSession(t *testing.T) {
	both := []string{"SET x = 1", "-- a\nset x = 1", "CALL p()", "EXECUTE p", "COMMIT", "ROLLBACK TO a"}
	for d, list := range map[Dialect][]string{
		Postgres: append(both, "RESET ALL", "DISCARD ALL", "DO $$ BEGIN END $$", "END", "ABORT", "PREPARE TRANSACTION 'x'",
			"SELECT pg_catalog.set_config('search_path', '', false)", `INSERT INTO t SELECT "set_config"('a', 'b', true)`),
		MySQL: append(both, "USE x", "/*!40000 USE x */", "DROP DATABASE x", "drop schema if exists x"),
	} {
		for _, sql := range list {
			if !MovesSession(d, sql) {
				t.Errorf("%d %q: false", d, sql)
			}
		}
	}
	for d, list := range map[Dialect][]string{
		Postgres: {"SELECT 1", "SELECT 'set_config'", "UPDATE t SET x = 1", "BEGIN", "PREPARE p AS SELECT 1", "DROP SCHEMA x", ""},
		MySQL:    {"SELECT 1", "INSERT INTO t VALUES (1)", "DROP TABLE x", "PREPARE p FROM 'SELECT 1'", "DO SLEEP(1)", ""},
		SQLite:   {"COMMIT", "ROLLBACK"},
	} {
		for _, sql := range list {
			if MovesSession(d, sql) {
				t.Errorf("%d %q: true", d, sql)
			}
		}
	}
}
