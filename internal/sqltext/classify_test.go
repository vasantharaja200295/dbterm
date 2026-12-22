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
		{"SELECT 1; -- @conn shop", ""},
		{"SELECT 1;\n-- @conn shop", ""},
		{"/* a */\n-- @conn shop", ""},
		{"-- @connshop\n", ""},
		{"-- @conn \n", ""},
		{"-- see @conn shop", ""},
		{"", ""},
	} {
		got, ok := ConnName(c.src)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%q: got %q %v", c.src, got, ok)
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
		"INSERT INTO log SELECT ROW_COUNT ()": true, "GET DIAGNOSTICS @n = NUMBER": true, "SELECT @@warning_count": true,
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

func TestCallsUnknown(t *testing.T) {
	for _, c := range []struct {
		d    Dialect
		sql  string
		want bool
	}{
		{Postgres, "SELECT * FROM t", false},
		{Postgres, "SELECT count(*), Max (a), (a + 1) * (2) FROM t WHERE a IN (1, 2) AND NOT EXISTS (SELECT 1)", false},
		{Postgres, "SELECT a::numeric(10,2), cast(b AS varchar(5)), c::character varying(3), d::timestamp(3) FROM t", false},
		{Postgres, "SELECT sum(a) FILTER (WHERE a > 1) OVER (PARTITION BY b) FROM generate_series(1, 5)", false},
		{Postgres, "SELECT x FROM (VALUES (1), (2)) AS v JOIN LATERAL (SELECT 1) l ON (true) JOIN u USING (id)", false},
		{Postgres, "SELECT DISTINCT ON (a) a, ARRAY(SELECT 1), ROW(1) FROM t WHERE a = ANY(b) GROUP BY GROUPING SETS ((a), ())", false},
		{Postgres, "SELECT 'f(1)', \"f(1)\" /* f(1) */ FROM t -- f(1)", false},
		{Postgres, "SELECT f(i) FROM generate_series(1, 5) i", true},
		{Postgres, "SELECT count(f (i)) FROM t", true},
		{Postgres, "SELECT f/* a */(i) FROM t", true},
		{Postgres, "SELECT public.count(i) FROM t", true},
		{Postgres, "SELECT public . lower(i) FROM t", true},
		{Postgres, `SELECT "count"(i) FROM t`, true},
		{Postgres, `SELECT U&"count"(i) FROM t`, true},
		{Postgres, "SELECT filter(i), over(i) FROM t", true},
		{Postgres, "SELECT nextval('s')", true},
		{Postgres, "SELECT setval('s', 1)", true},
		{Postgres, "SELECT ifnull(a, 1) FROM t", true}, // only MySQL has it
		{Postgres, "SELECT é(1)", true},
		{MySQL, "SELECT IFNULL(a, 1), GROUP_CONCAT(b), DATE_ADD(c, INTERVAL (1) DAY) FROM t USE INDEX (i)", false},
		{MySQL, "SELECT CONVERT(a, DECIMAL(10,2)), COUNT(*) FROM t PARTITION (p0) WHERE a DIV (2) = 1", false},
		{MySQL, "SELECT f(a) FROM t", true},
		{MySQL, "SELECT db.f(a) FROM t", true},
		{MySQL, "SELECT `f`(a) FROM t", true},
		{MySQL, "SELECT a /*!80000 , f(a) */ FROM t", true},
		{MySQL, "SELECT GET_LOCK('a', 1)", true},
	} {
		if got := CallsUnknown(c.d, c.sql); got != c.want {
			t.Errorf("%q: got %v", c.sql, got)
		}
	}
}
