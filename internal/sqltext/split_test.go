package sqltext

import (
	"slices"
	"strings"
	"testing"
)

// atomic is a PostgreSQL function with statements in its body.
const atomic = "CREATE OR REPLACE FUNCTION f(n int) RETURNS int LANGUAGE sql\nBEGIN ATOMIC\n DELETE FROM t WHERE x = n;\n SELECT 1;\nEND"

// The cursor in the body means the full function.
func TestAtAtomic(t *testing.T) {
	src := "SELECT 0;\n" + atomic + ";\nSELECT 2;"
	for _, part := range []string{"CREATE", "BEGIN", "DELETE", "SELECT 1", "END"} {
		if s, ok := At(Postgres, src, strings.Index(src, part)); !ok || s.Text != atomic {
			t.Errorf("%s: %q", part, s.Text)
		}
	}
}

func TestSplit(t *testing.T) {
	for _, c := range []struct {
		name string
		d    Dialect
		src  string
		want []string
	}{
		{"two", SQLite, "SELECT 1;\nSELECT 2", []string{"SELECT 1", "SELECT 2"}},
		{"empty parts", SQLite, ";;\n -- only a comment\n;", nil},
		{"quotes", SQLite, `SELECT 'a;''b', "c;d"; SELECT 2`, []string{`SELECT 'a;''b', "c;d"`, "SELECT 2"}},
		{"comments", SQLite, "SELECT 1 -- x;y\n; /* a;b */ SELECT 2", []string{"SELECT 1 -- x;y", "/* a;b */ SELECT 2"}},
		{"pg nested comment", Postgres, "/* a /* b; */ c; */ SELECT 1; SELECT 2", []string{"/* a /* b; */ c; */ SELECT 1", "SELECT 2"}},
		{"pg dollar", Postgres, "DO $x$ BEGIN; $$;$$ END $x$; SELECT $1", []string{"DO $x$ BEGIN; $$;$$ END $x$", "SELECT $1"}},
		{"pg escape string", Postgres, `SELECT E'a\';b'; SELECT 'c\'; SELECT 3`, []string{`SELECT E'a\';b'`, `SELECT 'c\'`, "SELECT 3"}},
		{"mysql escape", MySQL, "SELECT 'a\\';b', `c;d`; SELECT 2 # x;y", []string{"SELECT 'a\\';b', `c;d`", "SELECT 2 # x;y"}},
		{"mysql delimiter", MySQL, "DELIMITER //\nCREATE PROCEDURE p() BEGIN SELECT 1; END//\nDELIMITER ;\nSELECT 2;", []string{"CREATE PROCEDURE p() BEGIN SELECT 1; END", "SELECT 2"}},
		{"sqlite trigger", SQLite, "CREATE TRIGGER t AFTER INSERT ON a BEGIN UPDATE b SET x = CASE WHEN 1 THEN 2 END; DELETE FROM c; END; SELECT 2", []string{"CREATE TRIGGER t AFTER INSERT ON a BEGIN UPDATE b SET x = CASE WHEN 1 THEN 2 END; DELETE FROM c; END", "SELECT 2"}},
		{"sqlite begin", SQLite, "BEGIN; SELECT 1; END;", []string{"BEGIN", "SELECT 1", "END"}},
		{"open quote", SQLite, "SELECT 'a; SELECT 2", []string{"SELECT 'a; SELECT 2"}},

		// SQLite permits "end" and "begin" as column names.
		{"sqlite trigger end column", SQLite, "create temp trigger if not exists t after insert on a begin update b set end = 1, begin = 2; delete from c; end; select 2", []string{"create temp trigger if not exists t after insert on a begin update b set end = 1, begin = 2; delete from c; end", "select 2"}},
		{"mysql dollar delimiter", MySQL, "-- c\ndelimiter $$\r\nCREATE PROCEDURE p() BEGIN SELECT 1; END$$\r\nSELECT 2$$", []string{"CREATE PROCEDURE p() BEGIN SELECT 1; END", "SELECT 2"}},
		{"mysql minus minus", MySQL, "SELECT 1--1; SELECT 2 -- ;\n", []string{"SELECT 1--1", "SELECT 2 -- ;"}},
		{"mysql executable comment", MySQL, "/*!40101 SET NAMES utf8 */;", []string{"/*!40101 SET NAMES utf8 */"}},
		{"sqlite identifiers", SQLite, "SELECT [a;b], `c;d`; SELECT 2", []string{"SELECT [a;b], `c;d`", "SELECT 2"}},
		{"pg dollar in name", Postgres, "SELECT a$$; SELECT $$;$$", []string{"SELECT a$$", "SELECT $$;$$"}},
		{"pg array and hash", Postgres, "SELECT ARRAY[';'] # 1; SELECT 2", []string{"SELECT ARRAY[';'] # 1", "SELECT 2"}},
		{"byte order mark", SQLite, "\ufeffSELECT 1;", []string{"SELECT 1"}},
		{"pg rule parentheses", Postgres, "CREATE RULE r AS ON DELETE TO a DO (DELETE FROM a; DELETE FROM b; DELETE FROM c); SELECT 1", []string{"CREATE RULE r AS ON DELETE TO a DO (DELETE FROM a; DELETE FROM b; DELETE FROM c)", "SELECT 1"}},
		{"pg extra close parenthesis", Postgres, "SELECT 1); SELECT (2; 3); SELECT '('; SELECT 4", []string{"SELECT 1)", "SELECT (2; 3)", "SELECT '('", "SELECT 4"}},
		{"sqlite parenthesis", SQLite, "SELECT (1; SELECT 2", []string{"SELECT (1", "SELECT 2"}},
		{"pg atomic function", Postgres, atomic + "; SELECT 2", []string{atomic, "SELECT 2"}},
		{"pg atomic procedure", Postgres, "create procedure p() begin atomic delete from t; end; select 2", []string{"create procedure p() begin atomic delete from t; end", "select 2"}},
		{"pg atomic nested case", Postgres, "CREATE FUNCTION f(a int) RETURNS int BEGIN ATOMIC SELECT CASE WHEN a > 1 THEN CASE a WHEN 2 THEN 3 END ELSE 4 END; SELECT 5; END; SELECT 6",
			[]string{"CREATE FUNCTION f(a int) RETURNS int BEGIN ATOMIC SELECT CASE WHEN a > 1 THEN CASE a WHEN 2 THEN 3 END ELSE 4 END; SELECT 5; END", "SELECT 6"}},
		{"pg dollar body", Postgres, "CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 1; END $$; SELECT 2", []string{"CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 1; END $$", "SELECT 2"}},
		{"pg quoted begin", Postgres, `CREATE FUNCTION f() RETURNS SETOF "begin" LANGUAGE sql AS 'SELECT 1'; SELECT 2`, []string{`CREATE FUNCTION f() RETURNS SETOF "begin" LANGUAGE sql AS 'SELECT 1'`, "SELECT 2"}},
		{"pg quoted end in body", Postgres, `CREATE FUNCTION f() BEGIN ATOMIC SELECT "end" FROM t; SELECT 2; END; SELECT 3`, []string{`CREATE FUNCTION f() BEGIN ATOMIC SELECT "end" FROM t; SELECT 2; END`, "SELECT 3"}},
		{"pg case outside a body", Postgres, "CREATE FUNCTION f(a int DEFAULT CASE WHEN true THEN 1 END) RETURNS int RETURN CASE WHEN a > 1 THEN 1 END; SELECT 2", []string{"CREATE FUNCTION f(a int DEFAULT CASE WHEN true THEN 1 END) RETURNS int RETURN CASE WHEN a > 1 THEN 1 END", "SELECT 2"}},
		{"pg transaction", Postgres, "BEGIN; CREATE TABLE a (x int); INSERT INTO a VALUES (CASE WHEN true THEN 1 END); END; SELECT 2", []string{"BEGIN", "CREATE TABLE a (x int)", "INSERT INTO a VALUES (CASE WHEN true THEN 1 END)", "END", "SELECT 2"}},
		{"open comment", SQLite, "SELECT 1; /* ; SELECT 2", []string{"SELECT 1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, s := range Split(c.d, c.src) {
				got = append(got, s.Text)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestOffsets(t *testing.T) {
	src := " SELECT 1 ;SELECT 2 \n"
	want := []Statement{{"SELECT 1", 1, 11, 1}, {"SELECT 2", 11, 19, 1}}
	if got := Split(SQLite, src); !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestLineSkipsComments(t *testing.T) {
	s := Split(SQLite, "-- @conn a\n\nSELECT 1;\n\nSELECT 2;")
	if s[0].Line != 3 || s[1].Line != 5 {
		t.Fatalf("%+v", s)
	}
}

func TestAt(t *testing.T) {
	src := "SELECT 1;  \n\nSELECT\n 2;"
	for off, want := range map[int]string{-1: "", 0: "SELECT 1", 9: "SELECT 1", 11: "SELECT 1", 12: "", 13: "SELECT\n 2", 21: "SELECT\n 2", 99: ""} {
		s, ok := At(SQLite, src, off)
		if s.Text != want || ok != (want != "") {
			t.Errorf("offset %d: %q %v", off, s.Text, ok)
		}
	}
}

// "|" in src is the cursor.
func TestAtComments(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"comment after delimiter", "SELECT 1; -- about |one\nDELETE FROM t;", "SELECT 1"},
		{"space before comment", "SELECT 1; | -- one\nDELETE FROM t;", "SELECT 1"},
		{"space after block comment", "SELECT 1; /* n */ |\nDELETE FROM t;", "SELECT 1"},
		{"space between two statements", "SELECT 1; | SELECT 2;", "SELECT 1"},
		{"blank line after comment", "SELECT 1;\n-- old cleanup\n\n|\n\nDELETE FROM t;", ""},
		{"blank line after block comment", "SELECT 1; /* n */\n|\nDELETE FROM t;", ""},
		{"comment with blank line below", "SELECT 1;\n-- old| cleanup\n\nDELETE FROM t;", ""},
		{"blank line above comment", "SELECT 1;\n|\n-- fix\nSELECT 2;", ""},
		{"blank line in block comment", "/* a\n|\nb */\nDELETE FROM t;", ""},
		{"comment above", "-- fi|x\nSELECT 2;", "SELECT 2"},
		{"comment above, later statement", "SELECT 1;\n\n-- fi|x\n-- more\nSELECT 2;", "SELECT 2"},
		{"second comment line", "SELECT 1; -- a\n-- |b\nSELECT 2;", "SELECT 2"},
		{"block comment from delimiter line", "SELECT 1; /* a\n |b */\nDELETE FROM t;", ""},
		{"delimiter line below comment", "|;\nSELECT 2;", ""},
		{"at end of block comment from delimiter line", "SELECT 1; /* a\nb */|\nDELETE FROM t;", ""},
		{"after block comment from delimiter line", "SELECT 1; /* a\nb */ |\nDELETE FROM t;", ""},
		{"comment after that block comment", "SELECT 1; /* a\nb */| -- c\nDELETE FROM t;", ""},
		{"line below that block comment", "SELECT 1; /* a\nb */\n-- c|\nDELETE FROM t;", "DELETE FROM t"},
		{"token on the line of that block comment", "SELECT 1; /* a\nb */ |DELETE FROM t;", "DELETE FROM t"},
		{"indent", "SELECT 1;\n|  SELECT 2;", "SELECT 2"},
		{"comment only, no statement after", "SELECT 1;\n-- e|nd", ""},
		{"comment only part", "-- |x\n;\nDELETE FROM t;", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			before, after, _ := strings.Cut(c.src, "|")
			s, ok := At(SQLite, before+after, len(before))
			// Text starts with the comments above the statement.
			if ok != (c.want != "") || !strings.HasSuffix(s.Text, c.want) {
				t.Fatalf("got %q %v, want %q", s.Text, ok, c.want)
			}
		})
	}
}

func TestPlainRead(t *testing.T) {
	for _, c := range []struct {
		d    Dialect
		stmt string
		want bool
	}{
		{SQLite, "SELECT 1", true},
		{SQLite, "select replace(a, 'x', 'y') from t", true},
		{SQLite, "WITH a AS (SELECT replace(x, 1, 2) FROM t) SELECT * FROM a", true},
		{SQLite, "WITH a AS (SELECT 1) DELETE FROM t", false},
		{SQLite, "WITH a AS (SELECT 1) REPLACE INTO t SELECT * FROM a", false},
		{SQLite, "PRAGMA user_version = 2", false},
		{SQLite, "INSERT INTO t VALUES (1)", false},
		{Postgres, "SELECT * INTO copy FROM t", false},
		{Postgres, "SELECT * FROM t FOR UPDATE", true},
		{Postgres, "SELECT '\\'", false},
		{Postgres, "EXPLAIN ANALYZE DELETE FROM t", false},
		{Postgres, "EXPLAIN ANALYZE EXECUTE p", false},
		{Postgres, "EXPLAIN ANALYZE CREATE TABLE t AS SELECT 1", false},
		{Postgres, "EXPLAIN ANALYZE SELECT 1", true},
		{MySQL, "SHOW CREATE TABLE t", true},
		{MySQL, "SELECT @a := 1", false},
		{MySQL, "SELECT SLEEP(1)", true},
	} {
		if got := PlainRead(c.d, c.stmt); got != c.want {
			t.Errorf("%q: %v", c.stmt, got)
		}
	}
}
