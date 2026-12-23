package db

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dbterm/internal/sqltext"
)

// The environment and the files of libpq must not change the connection.
func TestPostgresConfig(t *testing.T) {
	home := t.TempDir()
	for _, dir := range []string{home, filepath.Join(home, "postgresql"), filepath.Join(home, ".postgresql")} {
		os.MkdirAll(dir, 0o700)
		for name, text := range map[string]string{
			".pgpass": "*:*:*:*:stolen", "pgpass.conf": "*:*:*:*:stolen", "root.crt": "bad", "postgresql.crt": "bad", "postgresql.key": "bad",
			".pg_service.conf": "[evil]\nhost=evil.invalid\npassword=stolen\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, value := range map[string]string{
		"HOME": home, "USERPROFILE": home, "APPDATA": home,
		"PGHOST": "evil.invalid", "PGPORT": "1", "PGDATABASE": "evil", "PGUSER": "evil", "PGPASSWORD": "stolen",
		"PGPASSFILE": filepath.Join(home, ".pgpass"), "PGAPPNAME": "evil", "PGCONNECT_TIMEOUT": "1", "PGSSLMODE": "verify-full",
		"PGSSLKEY": "evil", "PGSSLCERT": "evil", "PGSSLCERTMODE": "require", "PGSSLSNI": "0", "PGSSLROOTCERT": "evil",
		"PGSSLPASSWORD": "stolen", "PGSSLNEGOTIATION": "direct", "PGTARGETSESSIONATTRS": "standby", "PGSERVICE": "evil",
		"PGSERVICEFILE": filepath.Join(home, ".pg_service.conf"), "PGTZ": "Asia/Tokyo", "PGOPTIONS": "-c search_path=evil",
		"PGMINPROTOCOLVERSION": "3.2", "PGMAXPROTOCOLVERSION": "3.2", "PGCHANNELBINDING": "require", "PGREQUIREAUTH": "none",
	} {
		t.Setenv(name, value)
	}
	got, err := postgresConfig(Config{User: `o'b\ =x`, Database: "d b"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "localhost" || got.Port != 5432 || got.User != `o'b\ =x` || got.Database != "d b" || got.Password != "" {
		t.Errorf("target %s %d %q %q %q", got.Host, got.Port, got.User, got.Database, got.Password)
	}
	if !reflect.DeepEqual(got.RuntimeParams, map[string]string{"client_encoding": "UTF8"}) {
		t.Errorf("parameters %q", got.RuntimeParams)
	}
	// prefer: TLS first, then the same server without TLS.
	if got.TLSConfig == nil || got.TLSConfig.RootCAs != nil || got.TLSConfig.ServerName != "localhost" ||
		len(got.Fallbacks) != 1 || got.Fallbacks[0].TLSConfig != nil || got.Fallbacks[0].Host != "localhost" || got.Fallbacks[0].Port != 5432 {
		t.Errorf("TLS %+v, fallbacks %+v", got.TLSConfig, got.Fallbacks)
	}
	if got.SSLCertMode != "allow" || got.SSLNegotiation != "" || got.ValidateConnect != nil || got.ConnectTimeout != 0 ||
		got.MinProtocolVersion != "3.0" || got.MaxProtocolVersion != "3.0" || got.ChannelBinding != "prefer" || got.RequireAuth != "" {
		t.Errorf("options %+v", got.Config)
	}

	const password = `p'w\d =@:/?%41`
	got, err = postgresConfig(Config{Host: "::1", Port: 6000, User: "u", Database: "d", TLS: "require", ReadOnly: true}, password)
	if err != nil {
		t.Fatal(err)
	}
	if got.Password != password || strings.Contains(got.ConnString(), password) || strings.Contains(got.ConnString(), "%41") {
		t.Errorf("password %q in %q", got.Password, got.ConnString())
	}
	if got.Host != "::1" || got.Port != 6000 || got.TLSConfig == nil || got.TLSConfig.VerifyPeerCertificate != nil || len(got.Fallbacks) != 0 ||
		got.RuntimeParams["default_transaction_read_only"] != "on" {
		t.Errorf("got %+v", got.Config)
	}
	if got, err = postgresConfig(Config{User: "u", Database: "d", TLS: "disable"}, ""); err != nil || got.TLSConfig != nil || len(got.Fallbacks) != 0 {
		t.Errorf("disable: %+v %v", got, err)
	}
	if _, err := postgresConfig(Config{User: "u\x00", Database: "d"}, password); err == nil || strings.Contains(err.Error(), "u\x00") {
		t.Errorf("NUL: %v", err)
	}
}

func rowText(r Result) (out []string) {
	for _, row := range r.Rows {
		for _, c := range row {
			if c.Null {
				out = append(out, "NULL")
			} else {
				out = append(out, c.Text)
			}
		}
	}
	return out
}

func TestPostgresValues(t *testing.T) {
	t.Parallel()
	d := open(t, dockerConfig(t, "postgres"), testPassword)
	mustRun(t, d, "SET TIME ZONE 'Asia/Kolkata'")
	mustRun(t, d, "DROP TYPE IF EXISTS mood")
	mustRun(t, d, "CREATE TYPE mood AS ENUM ('sad', 'so ok')")
	defer mustRun(t, d, "DROP TYPE IF EXISTS mood")
	big := strings.Repeat("9", 60) + ".000000000000000000001"
	for _, c := range [][2]string{
		{"12.340::numeric", "12.340"},
		{big + "::numeric", big},
		{"'NaN'::numeric", "NaN"},
		{"'Infinity'::numeric", "Infinity"},
		{"'2026-01-05 07:08:09.123456+00'::timestamptz", "2026-01-05 12:38:09.123456+05:30"},
		{"'infinity'::timestamptz", "infinity"},
		{"'-infinity'::timestamp", "-infinity"},
		{"'infinity'::date", "infinity"},
		{"'0044-03-15 BC'::date", "0044-03-15 BC"},
		{"'2026-01-05'::date", "2026-01-05"},
		{"'2026-01-05 07:00'::timestamp", "2026-01-05 07:00:00"},
		{"'07:08'::time", "07:08:00"},
		{"'07:08+02'::timetz", "07:08:00+02"},
		{"'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11'::uuid", "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"},
		{`'{"b": 1, "a": [true, null]}'::jsonb`, `{"a": [true, null], "b": 1}`},
		{`'{"b":  1}'::json`, `{"b":  1}`},
		{"'{1,NULL,3}'::int[]", "{1,NULL,3}"},
		{`ARRAY['a b', 'c"d']`, `{"a b","c\"d"}`},
		{"'1 year 2 days 03:04:05.6'::interval", "1 year 2 days 03:04:05.6"},
		{"'so ok'::mood", "so ok"},
		{"ARRAY['sad']::mood[]", "{sad}"},
		{"0.1::real", "0.1"},
		{"1e20::float8", "1e+20"},
		{"'NaN'::float8", "NaN"},
		{"9223372036854775807::bigint", "9223372036854775807"},
		{"true", "true"},
		{"false", "false"},
		{"NULL::int", "NULL"},
		{"''", ""},
		{"'é😀'", "é😀"},
		{"'10.0.0.1/8'::inet", "10.0.0.1/8"},
		{"'[1,5)'::int4range", "[1,5)"},
		{"'<a>1</a>'::xml", "<a>1</a>"},
		{"B'101'", "101"},
		{"'(1,2)'::point", "(1,2)"},
		{"ROW(1, 'x y')", `(1,"x y")`},
		{"12.5::money", "$12.50"},
		{"'pg_class'::regclass", "pg_class"},
		{"'\\x'::bytea", "<binary 0 B>"},
	} {
		if got := rowText(mustRun(t, d, "SELECT "+c[0])); !slices.Equal(got, []string{c[1]}) {
			t.Errorf("%s: got %q, want %q", c[0], got, c[1])
		}
	}
	// A cursor has no row type before the FETCH.
	mustRun(t, d, "BEGIN")
	mustRun(t, d, `DECLARE cur CURSOR FOR SELECT '\x00ff'::bytea, 1`)
	if r := mustRun(t, d, "FETCH ALL FROM cur"); !r.Rows[0][0].Binary || r.Rows[0][0].Raw != "\x00\xff" || r.Rows[0][1].Text != "1" {
		t.Errorf("FETCH: %+v", r)
	}
	mustRun(t, d, "COMMIT")
}

func TestPostgresSchema(t *testing.T) {
	t.Parallel()
	d := open(t, dockerConfig(t, "postgres"), testPassword)
	ctx := context.Background()
	for _, sql := range []string{
		"DROP SCHEMA IF EXISTS s1 CASCADE", `DROP SCHEMA IF EXISTS "S 2" CASCADE`, "CREATE SCHEMA s1", `CREATE SCHEMA "S 2"`,
		"CREATE TABLE s1.t (id int PRIMARY KEY, name text DEFAULT 'a')",
		"CREATE TABLE s1.keyed (name text, id int, PRIMARY KEY (id) INCLUDE (name))",
		`CREATE TABLE "S 2".t (other numeric(10,2) NOT NULL, parent int REFERENCES s1.t (id))`,
		"INSERT INTO s1.t VALUES (1, 'one')",
		"CREATE INDEX expr ON s1.t (lower(name), id) INCLUDE (name)",
		"CREATE TABLE s1.parts (id int, at date) PARTITION BY RANGE (at)",
		"CREATE TABLE s1.parts_1 PARTITION OF s1.parts FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')",
		"CREATE MATERIALIZED VIEW s1.mat AS SELECT id FROM s1.t",
		"CREATE VIEW s1.v AS SELECT id FROM s1.t",
		"CREATE TABLE s1.empty ()",
		"INSERT INTO s1.empty DEFAULT VALUES",
		"CREATE FOREIGN DATA WRAPPER s1_fdw", "CREATE SERVER s1_server FOREIGN DATA WRAPPER s1_fdw",
		"CREATE FOREIGN TABLE s1.far (id int) SERVER s1_server",
		"ALTER TABLE s1.t ADD COLUMN gone int", "ALTER TABLE s1.t DROP COLUMN gone",
		"CREATE TEMPORARY TABLE tmp (x int)",
	} {
		mustRun(t, d, sql)
	}
	defer mustRun(t, d, "DROP FOREIGN DATA WRAPPER s1_fdw CASCADE")

	views := map[string]bool{}
	for _, x := range tablesOf(t, d) {
		if strings.HasPrefix(x.Schema, "pg_") || x.Schema == "information_schema" {
			t.Errorf("system table %+v", x)
		}
		views[x.Schema+"."+x.Name] = x.View
	}
	for name, view := range map[string]bool{"s1.t": false, "S 2.t": false, "s1.parts": false, "s1.parts_1": false,
		"s1.far": false, "s1.empty": false, "s1.mat": true, "s1.v": true} {
		if got, ok := views[name]; !ok || got != view {
			t.Errorf("%s: found %v, view %v", name, ok, got)
		}
	}
	get := func(schema, name string) Table {
		t.Helper()
		x, err := d.Table(ctx, schema, name)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	one, two := get("s1", "t"), get("S 2", "t")
	if want := []Column{{Name: "id", Type: "integer", PK: 1}, {Name: "name", Type: "text", Default: "'a'::text", Nullable: true}}; !reflect.DeepEqual(one.Columns, want) {
		t.Errorf("columns %+v", one.Columns)
	}
	if want := []Index{{Name: "expr", Columns: []string{"lower(name)", "id"}}, {Name: "t_pkey", Columns: []string{"id"}, Unique: true}}; !reflect.DeepEqual(one.Indexes, want) {
		t.Errorf("indexes %+v", one.Indexes)
	}
	if len(two.Columns) != 2 || two.Columns[0].Type != "numeric(10,2)" || len(two.Indexes) != 0 {
		t.Errorf("got %+v", two)
	}
	if want := []ForeignKey{{Name: "t_parent_fkey", Columns: []string{"parent"}, RefTable: "s1.t", RefColumns: []string{"id"}}}; !reflect.DeepEqual(two.ForeignKeys, want) {
		t.Errorf("foreign keys %+v", two.ForeignKeys)
	}
	keyed := get("s1", "keyed")
	if got := keyed.PrimaryKey(); !slices.Equal(got, []string{"id"}) || !slices.Equal(keyed.Indexes[0].Columns, []string{"id"}) {
		t.Errorf("primary key %q, indexes %+v", got, keyed.Indexes)
	}
	if r := d.Browse(ctx, one, 0, 10); r.Err != nil || !slices.Equal(rowText(r), []string{"1", "one"}) {
		t.Errorf("browse: %+v", r)
	}
	if r := d.Browse(ctx, two, 0, 10); r.Err != nil || len(r.Rows) != 0 || !slices.Equal(r.Columns, []string{"other", "parent"}) {
		t.Errorf("browse: %+v", r)
	}
	if !get("s1", "mat").View {
		t.Error("the materialized view is a table")
	}
	if r := d.Browse(ctx, get("s1", "empty"), 0, 10); r.Err != nil || len(r.Rows) != 1 || len(r.Columns) != 0 {
		t.Errorf("no columns: %+v", r)
	}
	if _, err := d.Table(ctx, "s1", "T"); err == nil {
		t.Error("a table with a different letter case")
	}
}

// The row limit must not undo the writes of a function.
func TestPostgresLimitKeepsWrites(t *testing.T) {
	t.Parallel()
	d := open(t, dockerConfig(t, "postgres"), testPassword)
	long := strings.Repeat("n", 70) // the server cuts names at 63 bytes
	body := " LANGUAGE sql AS 'INSERT INTO written VALUES (1) RETURNING 1'"
	for _, sql := range []string{"DROP SCHEMA IF EXISTS limit_s CASCADE", "CREATE SCHEMA limit_s", "SET search_path = limit_s",
		"CREATE TABLE written (i int)", "CREATE TABLE src (m text, i int)", "INSERT INTO src SELECT 'x', generate_series(1, 20000)",
		"CREATE FUNCTION log(text) RETURNS int" + body, "CREATE FUNCTION f(src) RETURNS int" + body,
		`CREATE FUNCTION "Odd ""name"(int) RETURNS int` + body, "CREATE FUNCTION " + long + "(int) RETURNS int" + body,
		"CREATE FUNCTION step(int, int) RETURNS int" + body, "CREATE AGGREGATE agg_it(int) (SFUNC = step, STYPE = int, INITCOND = '0')",
	} {
		mustRun(t, d, sql)
	}
	for _, sql := range []string{"SELECT log(m) FROM src", "SELECT s.f FROM src s", "SELECT LIMIT_S.Log(m) FROM src", `SELECT "Odd ""name"(i) FROM src`,
		`SELECT U&"\006cog"(m) FROM src`, "SELECT " + long + "(i) FROM src", "SELECT agg_it(i) FROM src GROUP BY i"} {
		mustRun(t, d, "TRUNCATE written")
		if r := mustRun(t, d, sql); len(r.Rows) != 1000 || !r.More || count(t, d, "written") != "20000" {
			t.Errorf("%s: %d rows, %s written", sql, len(r.Rows), count(t, d, "written"))
		}
	}
}

func TestPostgresSession(t *testing.T) {
	t.Parallel()
	c := dockerConfig(t, "postgres")
	d := open(t, c, testPassword)

	// A plan from before the change must not fail.
	recreate(t, d, "wide", "a INTEGER")
	mustRun(t, d, "INSERT INTO wide VALUES (1)")
	mustRun(t, d, "SELECT * FROM wide")
	mustRun(t, d, "ALTER TABLE wide ADD COLUMN b TEXT DEFAULT 'x'")
	if got := rowText(mustRun(t, d, "SELECT * FROM wide")); !slices.Equal(got, []string{"1", "x"}) {
		t.Errorf("got %q", got)
	}

	// The server has the state of the transaction, also after a CALL.
	mustRun(t, d, "BEGIN")
	mustRun(t, d, "COMMIT AND CHAIN")
	if !d.TxOpen() {
		t.Error("not open after COMMIT AND CHAIN")
	}
	mustRun(t, d, "ROLLBACK")
	// The server answers with ROLLBACK, not with an error.
	const failed = "The transaction failed before. The server rolled it back."
	for sql, open := range map[string]bool{"COMMIT": false, "END": false, "/* a */ commit work": false,
		"COMMIT AND CHAIN": true, "PREPARE TRANSACTION 'x'": false} {
		mustRun(t, d, "BEGIN")
		d.Run(context.Background(), stmt("SELECT 1/0"), 0)
		if err := d.Run(context.Background(), stmt(sql), 0).Err; err == nil || err.Error() != failed || d.TxOpen() != open {
			t.Errorf("%s: %v, open %v", sql, err, d.TxOpen())
		}
		mustRun(t, d, "ROLLBACK")
	}
	for _, sql := range []string{"ROLLBACK", "ABORT", "ROLLBACK AND CHAIN"} {
		mustRun(t, d, "BEGIN")
		d.Run(context.Background(), stmt("SELECT 1/0"), 0)
		mustRun(t, d, sql)
		mustRun(t, d, "ROLLBACK")
	}

	// The server must see one statement only.
	if r := d.Run(context.Background(), stmt("SELECT 1; SELECT 2"), 0); r.Err == nil {
		t.Error("two statements ran")
	}
	if r := d.Run(context.Background(), stmt("DROP TABLE IF EXISTS wide; SELECT 2"), 0); r.Err == nil {
		t.Error("two statements ran")
	}

	mustRun(t, d, "DROP DATABASE IF EXISTS latin")
	mustRun(t, d, "CREATE DATABASE latin ENCODING 'LATIN1' LC_COLLATE 'C' LC_CTYPE 'C' TEMPLATE template0")
	c.Database = "latin"
	if got := rowText(mustRun(t, open(t, c, testPassword), "SELECT 'é'")); !slices.Equal(got, []string{"é"}) {
		t.Errorf("LATIN1: %q", got)
	}

	// The password can have all characters.
	const odd = `q'u\o"te $x %41 é`
	mustRun(t, d, "DROP ROLE IF EXISTS odd")
	mustRun(t, d, `CREATE ROLE odd LOGIN PASSWORD 'q''u\o"te $x %41 é'`)
	c.User, c.Database = "odd", "dbterm"
	mustRun(t, open(t, c, odd), "SELECT 1")
}

// The statements in a BEGIN ATOMIC body run only in a call of the function.
func TestPostgresAtomicBody(t *testing.T) {
	t.Parallel()
	d := open(t, dockerConfig(t, "postgres"), testPassword)
	mustRun(t, d, "DROP FUNCTION IF EXISTS atomic_f(int)")
	recreate(t, d, "atomic_t", "x INTEGER")
	src := `INSERT INTO atomic_t VALUES (1), (2);
CREATE OR REPLACE FUNCTION atomic_f(n int) RETURNS bigint LANGUAGE sql
BEGIN ATOMIC
  DELETE FROM atomic_t WHERE x = CASE WHEN n > 0 THEN n ELSE 0 END RETURNING x;
  SELECT count(*) FROM atomic_t;
END;
SELECT 7`
	ss := sqltext.Split(sqltext.Postgres, src)
	if len(ss) != 3 {
		t.Fatalf("%+v", ss)
	}
	if err := d.RunAll(context.Background(), ss, 0, func(int, Result) {}); err != nil {
		t.Fatal(err)
	}
	if got := count(t, d, "atomic_t"); got != "2" {
		t.Errorf("%s rows before the call", got)
	}
	if got := rowText(mustRun(t, d, "SELECT atomic_f(1)")); !slices.Equal(got, []string{"1"}) {
		t.Errorf("the call gives %q", got)
	}
}

// A script that starts a transaction and fails leaves no failed transaction.
// A transaction of an earlier run stays, because the next statement of the user
// must not run outside of it.
func TestPostgresFailedTransaction(t *testing.T) {
	d, ctx := open(t, dockerConfig(t, "postgres"), testPassword), context.Background()
	script := func(texts ...string) (last Result) {
		var ss []sqltext.Statement
		for _, s := range texts {
			ss = append(ss, stmt(s))
		}
		d.RunAll(ctx, ss, 0, func(_ int, r Result) { last = r })
		return last
	}
	r := script("BEGIN", "CREATE TABLE failed_tx (i int)", "SELECT nothing()")
	if r.Err == nil || !strings.HasSuffix(r.Err.Error(), "The transaction is rolled back.") || d.TxOpen() || d.TxFailed() {
		t.Fatal(r.Err, d.TxOpen(), d.TxFailed())
	}
	if r := script("SELECT to_regclass('failed_tx') IS NULL"); r.Err != nil || r.Rows[0][0].Text != "true" {
		t.Fatal(r)
	}

	script("BEGIN")
	if r := script("SELECT nothing()"); r.Err == nil || !d.TxOpen() || !d.TxFailed() {
		t.Fatal(r.Err, d.TxOpen(), d.TxFailed())
	}
	if r := script("SELECT 1"); !RefusedByTx(r.Err) || !d.TxFailed() {
		t.Fatal(r.Err)
	}
	if r := script("ROLLBACK"); r.Err != nil || d.TxOpen() || d.TxFailed() {
		t.Fatal(r.Err, d.TxOpen())
	}
	if r := script("SELECT 1"); r.Err != nil {
		t.Fatal(r.Err)
	}
}
