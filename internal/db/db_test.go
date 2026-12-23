package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dbterm/internal/sqltext"
)

// driverSQL has the test SQL that is different for each database.
type driverSQL struct {
	slow      string // a query that runs for many seconds
	slowWrite string // the same for an INSERT into slow_t (x)
	blobType  string
	blob      string             // the literal of the bytes 00 FF
	readOnly  string             // a part of the error of a write on a read-only connection
	numbers   func(n int) string // a SELECT of the integers 1 to n
	returning bool               // the database has RETURNING
	// inTx asks the database if the session has an open transaction.
	inTx func(d *DB) bool
}

const sqliteSeries = "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 1000000000) "

var testSQL = map[string]driverSQL{
	"sqlite": {
		slow:      sqliteSeries + "SELECT count(*) FROM c",
		slowWrite: "INSERT INTO slow_t (x) " + sqliteSeries + "SELECT x FROM c",
		blobType:  "BLOB",
		blob:      "X'00FF'",
		readOnly:  "readonly database",
		numbers: func(n int) string {
			return "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < " +
				strconv.Itoa(n) + ") SELECT x FROM c"
		},
		returning: true,
		inTx:      func(d *DB) bool { return d.dl.txOpen(d.conn) },
	},
	"postgres": {
		slow:      "SELECT pg_sleep(60)",
		slowWrite: "INSERT INTO slow_t (x) SELECT generate_series(1, 1000000000)",
		blobType:  "BYTEA",
		blob:      `'\x00ff'`,
		readOnly:  "read-only transaction",
		numbers:   func(n int) string { return "SELECT generate_series(1, " + strconv.Itoa(n) + ") AS x" },
		returning: true,
		inTx: func(d *DB) bool {
			_, err := d.conn.ExecContext(context.Background(), "SAVEPOINT oracle")
			return err == nil || !strings.Contains(err.Error(), "25P01") // no active transaction
		},
	},
	"mysql": {
		slow:      "SELECT SLEEP(60)", // KILL QUERY ends it without an error
		slowWrite: "INSERT INTO slow_t (x) SELECT 1 FROM " + mysqlManyRows,
		blobType:  "BLOB",
		blob:      "X'00FF'",
		readOnly:  "READ ONLY transaction",
		numbers: func(n int) string {
			return "SELECT x FROM JSON_TABLE(CONCAT('[0', REPEAT(',0', " + strconv.Itoa(n-1) +
				"), ']'), '$[*]' COLUMNS (x FOR ORDINALITY)) j"
		},
		inTx: func(d *DB) bool {
			// The server refuses this statement in a transaction.
			_, err := d.conn.ExecContext(context.Background(), "SET TRANSACTION READ WRITE")
			return err != nil
		},
	},
}

const mysqlManyRows = "information_schema.columns a, information_schema.columns b, information_schema.columns c"

func stmt(sql string) sqltext.Statement { return sqltext.Statement{Text: sql, Line: 1} }

func mustRun(t *testing.T, d *DB, sql string) Result {
	t.Helper()
	r := d.Run(context.Background(), stmt(sql), 1000)
	if r.Err != nil {
		t.Fatalf("%s: %v", sql, r.Err)
	}
	return r
}

func open(t *testing.T, c Config, password string) *DB {
	t.Helper()
	d, err := Open(context.Background(), c, password)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// recreate drops the table and creates it with the columns.
func recreate(t *testing.T, d *DB, name, columns string) {
	t.Helper()
	mustRun(t, d, "DROP TABLE IF EXISTS "+name)
	mustRun(t, d, "CREATE TABLE "+name+" ("+columns+")")
}

func count(t *testing.T, d *DB, table string) string {
	t.Helper()
	return mustRun(t, d, "SELECT count(*) FROM "+table).Rows[0][0].Text
}

// testDriver runs the tests that all databases must pass.
func testDriver(t *testing.T, c Config, password string) {
	q := testSQL[c.Driver]
	d := open(t, c, password)
	ctx := context.Background()

	t.Run("values", func(t *testing.T) {
		recreate(t, d, "vals", "n VARCHAR(10), e VARCHAR(10), b "+q.blobType+", i INTEGER, f DOUBLE PRECISION")
		mustRun(t, d, "INSERT INTO vals VALUES (NULL, '', "+q.blob+", 7, 1000000)")
		r := mustRun(t, d, "SELECT n, e, b, i, f FROM vals")
		want := []Cell{
			{Null: true},
			{},
			{Text: "<binary 2 B>", Binary: true, Raw: "\x00\xff"},
			{Text: "7"},
			{Text: "1000000"},
		}
		if !r.HasRows || r.More || !reflect.DeepEqual(r.Rows, [][]Cell{want}) {
			t.Fatalf("got %+v", r)
		}
		if !reflect.DeepEqual(r.Columns, []string{"n", "e", "b", "i", "f"}) {
			t.Fatalf("columns %q", r.Columns)
		}
		if r := mustRun(t, d, "UPDATE vals SET i = 8"); r.Affected != 1 || r.HasRows {
			t.Fatalf("update: %+v", r)
		}
		if r := mustRun(t, d, "CREATE TABLE IF NOT EXISTS vals (x INTEGER)"); r.Affected != 0 {
			t.Fatalf("create: %+v", r)
		}
	})

	t.Run("limit", func(t *testing.T) {
		recreate(t, d, "many", "x INTEGER")
		mustRun(t, d, "INSERT INTO many (x) "+q.numbers(1500))
		r := mustRun(t, d, "SELECT x FROM many")
		if len(r.Rows) != 1000 || !r.More {
			t.Fatalf("%d rows, more %v", len(r.Rows), r.More)
		}
		mustRun(t, d, "SELECT 1")
		if r := d.Run(ctx, stmt("SELECT x FROM many"), 0); r.Err != nil || len(r.Rows) != 1500 || r.More {
			t.Fatalf("no limit: %d rows, %v", len(r.Rows), r.Err)
		}
		// A write with more rows than the limit must not stop.
		if q.returning {
			r = mustRun(t, d, "UPDATE many SET x = x + 1 RETURNING x")
			if len(r.Rows) != 1000 || !r.More {
				t.Fatalf("returning: %d rows, more %v", len(r.Rows), r.More)
			}
		} else if r = mustRun(t, d, "UPDATE many SET x = x + 1"); r.Affected != 1500 {
			t.Fatalf("update: %+v", r)
		}
		if got := mustRun(t, d, "SELECT max(x) FROM many").Rows[0][0].Text; got != "1501" {
			t.Fatalf("max %s", got)
		}
		// In a transaction, the limit does not cancel.
		mustRun(t, d, "BEGIN")
		mustRun(t, d, "DELETE FROM many WHERE x = 2")
		if r = mustRun(t, d, "SELECT x FROM many"); len(r.Rows) != 1000 || !r.More || !d.TxOpen() {
			t.Fatalf("in transaction: %d rows, open %v", len(r.Rows), d.TxOpen())
		}
		mustRun(t, d, "COMMIT")
		if got := count(t, d, "many"); got != "1499" {
			t.Fatalf("count %s", got)
		}
	})

	t.Run("stops at error", func(t *testing.T) {
		recreate(t, d, "stops", "x INTEGER")
		var results []Result
		err := d.RunAll(ctx, []sqltext.Statement{
			stmt("INSERT INTO stops VALUES (1)"),
			{Text: "bad", Line: 2},
			stmt("INSERT INTO stops VALUES (2)"),
		}, 1000, func(i int, r Result) {
			if i != len(results) {
				t.Errorf("index %d", i)
			}
			results = append(results, r)
		})
		if err == nil || len(results) != 2 || results[1].Err != err || results[1].Line != 2 {
			t.Fatalf("err %v, results %+v", err, results)
		}
		if got := count(t, d, "stops"); got != "1" {
			t.Fatalf("count %s", got)
		}
	})

	t.Run("transaction", func(t *testing.T) {
		recreate(t, d, "txn", "x INTEGER")
		mustRun(t, d, "BEGIN")
		if !d.TxOpen() {
			t.Fatal("not open after BEGIN")
		}
		mustRun(t, d, "INSERT INTO txn VALUES (1)")
		mustRun(t, d, "ROLLBACK")
		if d.TxOpen() || count(t, d, "txn") != "0" {
			t.Fatal("open, or a row after ROLLBACK")
		}
		// Only SQLite starts a transaction with SAVEPOINT.
		r := d.Run(ctx, stmt("SAVEPOINT a"), 0)
		if want := c.Driver == "sqlite"; d.TxOpen() != want || want && r.Err != nil {
			t.Fatalf("after SAVEPOINT: open %v, %v", d.TxOpen(), r.Err)
		}
		if !d.TxOpen() {
			mustRun(t, d, "BEGIN")
			mustRun(t, d, "SAVEPOINT a")
			mustRun(t, d, "RELEASE SAVEPOINT a")
			mustRun(t, d, "SAVEPOINT b")
			mustRun(t, d, "ROLLBACK TO SAVEPOINT b")
			if !d.TxOpen() {
				t.Fatal("not open after SAVEPOINT in a transaction")
			}
		}
		mustRun(t, d, "ROLLBACK")
		// An error keeps the transaction open.
		mustRun(t, d, "BEGIN")
		d.Run(ctx, stmt("bad"), 0)
		if !d.TxOpen() || !q.inTx(d) {
			t.Fatalf("after an error: TxOpen %v, real %v", d.TxOpen(), q.inTx(d))
		}
		mustRun(t, d, "ROLLBACK")
	})

	t.Run("cancelled write", func(t *testing.T) {
		recreate(t, d, "slow_t", "x INTEGER")
		mustRun(t, d, "BEGIN")
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		if r := d.Run(short, stmt(q.slowWrite), 0); !errors.Is(r.Err, context.DeadlineExceeded) {
			t.Fatalf("err %v", r.Err)
		}
		open := d.TxOpen()
		if want := q.inTx(d); open != want {
			t.Fatalf("TxOpen %v, real %v", open, want)
		}
		if open {
			mustRun(t, d, "ROLLBACK")
		}
		mustRun(t, d, "SELECT 1")
	})

	t.Run("cancel", func(t *testing.T) {
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		r := d.Run(short, stmt(q.slow), 1000)
		if !errors.Is(r.Err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
			t.Fatalf("err %v after %v", r.Err, time.Since(start))
		}
		if r := mustRun(t, d, "SELECT 1"); r.Rows[0][0].Text != "1" {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("cancel text", func(t *testing.T) { testCancelText(t, d, q) })

	t.Run("export", func(t *testing.T) { testExport(t, d, q) })

	t.Run("busy", func(t *testing.T) {
		c2, cancel := context.WithCancel(ctx)
		done := make(chan Result)
		go func() { done <- d.Run(c2, stmt(q.slow), 0) }()
		for !d.busy.Load() {
			time.Sleep(time.Millisecond)
		}
		if r := d.Run(ctx, stmt("SELECT 1"), 0); r.Err != ErrBusy {
			t.Errorf("Run: %v", r.Err)
		}
		if err := d.RunAll(ctx, []sqltext.Statement{stmt("SELECT 1")}, 0, func(int, Result) { t.Error("each ran") }); err != ErrBusy {
			t.Errorf("RunAll: %v", err)
		}
		cancel()
		if r := <-done; !errors.Is(r.Err, context.Canceled) {
			t.Errorf("slow: %v", r.Err)
		}
	})

	t.Run("close during a run", func(t *testing.T) {
		d := open(t, c, password)
		done := make(chan Result)
		go func() { done <- d.Run(ctx, stmt(q.slow), 0) }()
		for !d.busy.Load() {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		start := time.Now()
		if err := d.Close(); err != nil {
			t.Error(err)
		}
		if r := <-done; r.Err == nil || time.Since(start) > 5*time.Second {
			t.Errorf("err %v after %v", r.Err, time.Since(start))
		}
	})

	t.Run("schema", func(t *testing.T) {
		id := d.dl.quoteIdent
		parent, child, view := `Big "Parent"`, "Child Table", "The View"
		mustRun(t, d, "DROP VIEW IF EXISTS "+id(view))
		mustRun(t, d, "DROP TABLE IF EXISTS "+id(child))
		mustRun(t, d, "DROP TABLE IF EXISTS "+id(parent))
		mustRun(t, d, "CREATE TABLE "+id(parent)+" ("+id("Key A")+" INTEGER, "+id(`b"q`)+
			" VARCHAR(20), PRIMARY KEY ("+id(`b"q`)+", "+id("Key A")+"))")
		mustRun(t, d, "CREATE TABLE "+id(child)+" (id INTEGER PRIMARY KEY, a INTEGER, b VARCHAR(20), "+
			id("Note")+" VARCHAR(20) NOT NULL DEFAULT 'none', FOREIGN KEY (b, a) REFERENCES "+id(parent)+
			" ("+id(`b"q`)+", "+id("Key A")+"))")
		mustRun(t, d, "CREATE UNIQUE INDEX "+id("Child Index")+" ON "+id(child)+" (a, b)")
		mustRun(t, d, "CREATE VIEW "+id(view)+" AS SELECT id FROM "+id(child))

		tables, err := d.Tables(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]Table{}
		for _, x := range tables {
			found[x.Name] = x
		}
		if found[parent].Name == "" || found[child].View || !found[view].View || len(found[child].Columns) != 0 {
			t.Fatalf("tables %+v", tables)
		}
		get := func(name string) Table {
			x, err := d.Table(ctx, found[name].Schema, name)
			if err != nil {
				t.Fatal(err)
			}
			return x
		}
		if got := get(parent).PrimaryKey(); !reflect.DeepEqual(got, []string{`b"q`, "Key A"}) {
			t.Errorf("primary key %q", got)
		}
		ch := get(child)
		if ch.View || len(ch.Columns) != 4 || !reflect.DeepEqual(ch.PrimaryKey(), []string{"id"}) {
			t.Fatalf("child %+v", ch)
		}
		note := ch.Columns[3]
		if note.Name != "Note" || note.Nullable || !strings.Contains(note.Default, "none") ||
			!strings.Contains(strings.ToUpper(note.Type), "CHAR") || !ch.Columns[1].Nullable {
			t.Errorf("columns %+v", ch.Columns)
		}
		hasIndex := false
		for _, x := range ch.Indexes {
			hasIndex = hasIndex || x.Name == "Child Index" && x.Unique && reflect.DeepEqual(x.Columns, []string{"a", "b"})
		}
		if !hasIndex {
			t.Errorf("indexes %+v", ch.Indexes)
		}
		if len(ch.ForeignKeys) != 1 {
			t.Fatalf("foreign keys %+v", ch.ForeignKeys)
		}
		fk := ch.ForeignKeys[0]
		if fk.RefTable != parent || !reflect.DeepEqual(fk.Columns, []string{"b", "a"}) ||
			!reflect.DeepEqual(fk.RefColumns, []string{`b"q`, "Key A"}) {
			t.Errorf("foreign key %+v", fk)
		}
		if v := get(view); !v.View || len(v.Columns) != 1 {
			t.Errorf("view %+v", v)
		}
		if r := d.Browse(ctx, get(view), 0, 10); r.Err != nil {
			t.Errorf("browse view: %v", r.Err)
		}
		if r := d.Browse(ctx, get(parent), 0, 10); r.Err != nil || !reflect.DeepEqual(r.Columns, []string{"Key A", `b"q`}) {
			t.Errorf("browse: %q %v", r.Columns, r.Err)
		}
		if _, err := d.Table(ctx, "", "no such table"); err == nil {
			t.Error("no error for a missing table")
		}
	})

	t.Run("browse", func(t *testing.T) {
		recreate(t, d, "pages", "id INTEGER PRIMARY KEY")
		mustRun(t, d, "INSERT INTO pages (id) SELECT 451 - x FROM ("+q.numbers(450)+") n")
		tables, err := d.Tables(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var schema string
		for _, x := range tables {
			if x.Name == "pages" {
				schema = x.Schema
			}
		}
		table, err := d.Table(ctx, schema, "pages")
		if err != nil {
			t.Fatal(err)
		}
		next := 1
		for i, want := range []int{200, 200, 50} {
			r := d.Browse(ctx, table, i*200, 200)
			if r.Err != nil || len(r.Rows) != want {
				t.Fatalf("page %d: %d rows, %v", i, len(r.Rows), r.Err)
			}
			for _, row := range r.Rows {
				if row[0].Text != strconv.Itoa(next) {
					t.Fatalf("got %s, want %d", row[0].Text, next)
				}
				next++
			}
		}
	})

	t.Run("read only", func(t *testing.T) {
		recreate(t, d, "ro", "x INTEGER")
		c := c
		c.ReadOnly = true
		ro := open(t, c, password)
		if r := ro.Run(ctx, stmt("INSERT INTO ro VALUES (1)"), 0); r.Err == nil || !strings.Contains(r.Err.Error(), q.readOnly) {
			t.Errorf("INSERT: %v", r.Err)
		}
		if got := count(t, ro, "ro"); got != "0" {
			t.Errorf("count %s", got)
		}
	})

	t.Run("edit", func(t *testing.T) { testEdit(t, c, password) })
}

func sqliteFile(t *testing.T, name string) Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, nil, 0o644); err != nil { // an empty file is a valid database
		t.Fatal(err)
	}
	return Config{Driver: "sqlite", Path: p}
}

func TestSQLite(t *testing.T) {
	testDriver(t, sqliteFile(t, "a.db"), "")
}

func TestSQLiteOpen(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "no.db")
	text := filepath.Join(dir, "text.db")
	os.WriteFile(text, []byte(strings.Repeat("not a database ", 100)), 0o644)
	for _, p := range []string{missing, dir, text} {
		d, err := Open(context.Background(), Config{Driver: "sqlite", Path: p}, "")
		if err == nil {
			d.Close()
			t.Errorf("%s: no error", p)
		} else if !strings.Contains(err.Error(), p) {
			t.Errorf("error %q does not name %s", err, p)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Error("the file exists")
	}
	// Characters with a meaning in a URI are part of the name.
	c := sqliteFile(t, "a b #1 %41 é.db")
	mustRun(t, open(t, c, ""), "CREATE TABLE t (x)")
	if info, err := os.Stat(c.Path); err != nil || info.Size() == 0 {
		t.Errorf("the table is not in %s: %v", c.Path, err)
	}
}

func TestSQLiteSpecial(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	ctx := context.Background()
	browse := func(name string) Result {
		t.Helper()
		table, err := d.Table(ctx, "", name)
		if err != nil {
			t.Fatal(err)
		}
		r := d.Browse(ctx, table, 0, 100)
		if r.Err != nil {
			t.Fatal(r.Err)
		}
		return r
	}
	texts := func(r Result) (out []string) {
		for _, row := range r.Rows {
			for _, c := range row {
				out = append(out, c.Text)
			}
		}
		return out
	}

	t.Run("dates", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE dates (at DATETIME PRIMARY KEY, day DATE, ts TIMESTAMPTZ)")
		mustRun(t, d, "INSERT INTO dates VALUES ('2026-1-5 7:00', '2026-01-05', X'00')")
		mustRun(t, d, "INSERT INTO dates VALUES ('2026-01-05 07:00:00', NULL, NULL)")
		r := browse("dates")
		want := []string{"2026-01-05 07:00:00", "", "", "2026-1-5 7:00", "2026-01-05", "<binary 1 B>"}
		if got := texts(r); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %q", got)
		}
		if !reflect.DeepEqual(r.Columns, []string{"at", "day", "ts"}) {
			t.Fatalf("columns %q", r.Columns)
		}
		got := texts(mustRun(t, d, "SELECT day, at FROM dates WHERE day IS NOT NULL"))
		if !reflect.DeepEqual(got, []string{"2026-01-05", "2026-1-5 7:00"}) {
			t.Fatalf("user SQL %q", got)
		}
	})

	t.Run("user SQL keeps the date data", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE zones (at DATETIME, day DATE)")
		mustRun(t, d, "INSERT INTO zones VALUES ('2026-01-05 07:00:00+02:00', '2026-01-05 07:08:09')")
		got := texts(mustRun(t, d, "SELECT at, day FROM zones"))
		if !reflect.DeepEqual(got, []string{"2026-01-05 07:00:00+02:00", "2026-01-05 07:08:09"}) {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("browse tries again only without a rowid", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE nr (k TEXT PRIMARY KEY) WITHOUT ROWID")
		mustRun(t, d, "INSERT INTO nr VALUES ('a')")
		spy := &spyDialect{dialect: d.dl}
		d.dl = spy
		defer func() { d.dl = spy.dialect }()
		// Without the key, Browse orders by a rowid that does not exist.
		r := d.Browse(ctx, Table{Name: "nr", Columns: []Column{{Name: "k"}}}, 0, 10)
		if r.Err != nil || len(r.Rows) != 1 || spy.statements != 2 {
			t.Fatalf("%d statements, %+v", spy.statements, r)
		}
		spy.statements = 0
		r = d.Browse(ctx, Table{Name: "nr", Columns: []Column{{Name: "gone"}}}, 0, 10)
		if r.Err == nil || spy.statements != 1 {
			t.Fatalf("%d statements, %v", spy.statements, r.Err)
		}
	})

	t.Run("probe after a cancelled SAVEPOINT", func(t *testing.T) {
		spy := &spyDialect{dialect: d.dl}
		d.dl = spy
		defer func() { d.dl = spy.dialect }()
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if r := d.Run(cancelled, stmt("SAVEPOINT a"), 0); r.Err == nil || spy.probes != 1 {
			t.Fatalf("%d probes, %v", spy.probes, r.Err)
		}
	})

	t.Run("rowid, generated and virtual", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE r (rowid TEXT, g TEXT GENERATED ALWAYS AS (rowid || '!'))")
		mustRun(t, d, "INSERT INTO r (rowid) VALUES ('b')")
		mustRun(t, d, "INSERT INTO r (rowid) VALUES ('a')")
		if got := texts(browse("r")); !reflect.DeepEqual(got, []string{"b", "b!", "a", "a!"}) {
			t.Fatalf("got %q", got)
		}
		mustRun(t, d, "CREATE VIRTUAL TABLE f USING fts5(body)")
		mustRun(t, d, "INSERT INTO f VALUES ('hello')")
		if got := texts(browse("f")); !reflect.DeepEqual(got, []string{"hello"}) {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("key without target columns", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE p (id INTEGER PRIMARY KEY)")
		mustRun(t, d, "CREATE TABLE c (p REFERENCES p)")
		table, err := d.Table(ctx, "", "c")
		if err != nil {
			t.Fatal(err)
		}
		want := []ForeignKey{{Columns: []string{"p"}, RefTable: "p", RefColumns: []string{"id"}}}
		if !reflect.DeepEqual(table.ForeignKeys, want) {
			t.Fatalf("got %+v", table.ForeignKeys)
		}
		if r := d.Run(ctx, stmt("INSERT INTO c VALUES (9)"), 0); r.Err == nil {
			t.Error("foreign keys are off")
		}
	})

	t.Run("WITH that writes", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE w (x)")
		mustRun(t, d, "INSERT INTO w VALUES (1), (2)")
		if r := mustRun(t, d, "WITH a AS (SELECT 1) DELETE FROM w"); r.Affected != 2 || r.HasRows {
			t.Fatalf("got %+v", r)
		}
	})

	// The first row comes at once. The second row takes a long time.
	const gap = sqliteSeries + "SELECT x FROM c WHERE x = 1 OR x = 1000000000"

	t.Run("cancel between rows", func(t *testing.T) {
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		r := d.Run(short, stmt(gap), 0)
		if !errors.Is(r.Err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
			t.Fatalf("err %v after %v", r.Err, time.Since(start))
		}
		mustRun(t, d, "SELECT 1")
	})

	t.Run("limit cancels", func(t *testing.T) {
		start := time.Now()
		r := d.Run(ctx, stmt("SELECT x FROM ("+sqliteSeries+"SELECT x FROM c)"), 10)
		if r.Err != nil || len(r.Rows) != 10 || !r.More || time.Since(start) > 5*time.Second {
			t.Fatalf("%d rows, %v after %v", len(r.Rows), r.Err, time.Since(start))
		}
		mustRun(t, d, "SELECT 1")
	})
}

// spyDialect counts calls. end runs before the end of each statement.
type spyDialect struct {
	dialect
	statements, probes int
	end                func()
	costs              bool // each statement costs the session
}

func (s *spyDialect) cancel(ctx context.Context, conn *sql.Conn) (context.Context, context.CancelFunc, func() bool) {
	s.statements++
	query, stop, done := s.dialect.cancel(ctx, conn)
	return query, stop, func() bool {
		if s.end != nil {
			s.end()
		}
		return done() || s.costs
	}
}

func (s *spyDialect) txOpen(conn *sql.Conn) bool {
	s.probes++
	return s.dialect.txOpen(conn)
}

// The interrupt uses the SQLite handle until done. Close must wait for that.
func TestCloseWaitsForRun(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	ending, release := make(chan struct{}), make(chan struct{})
	d.dl = &spyDialect{dialect: d.dl, end: func() {
		close(ending)
		<-release
	}}
	ran := make(chan Result)
	go func() { ran <- d.Run(context.Background(), stmt("SELECT 1"), 0) }()
	<-ending
	closed := make(chan error)
	go func() { closed <- d.Close() }()
	select {
	case <-closed:
		t.Error("Close did not wait for the run")
		closed = nil
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-ran
	if closed != nil {
		if err := <-closed; err != nil {
			t.Error(err)
		}
	}
}

func TestRunAndClose(t *testing.T) {
	c := sqliteFile(t, "a.db")
	ctx := context.Background()
	// The failure is rare, so the test closes many databases.
	for range 20 {
		var wg sync.WaitGroup
		for range 64 {
			d := open(t, c, "")
			started := make(chan struct{})
			wg.Go(func() {
				close(started)
				for d.Run(ctx, stmt("SELECT 1"), 0).Err == nil {
				}
			})
			wg.Go(func() {
				<-started
				time.Sleep(time.Millisecond)
				if err := errors.Join(d.Close(), d.Close()); err != nil {
					t.Error(err)
				}
				if r := d.Run(ctx, stmt("SELECT 1"), 0); r.Err == nil {
					t.Error("no error after Close")
				}
			})
		}
		wg.Wait()
	}
}

// A new driver version can change the field that cancel reads.
func TestSQLiteHandle(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	if h := sqliteHandle(d.conn); h == 0 {
		t.Fatal("no handle: a long search for a later row will not stop")
	}
}

func TestCell(t *testing.T) {
	at := time.Date(2026, 1, 5, 7, 8, 9, 123456000, time.FixedZone("", 3600))
	for _, c := range []struct {
		v      any
		typ    string
		binary bool
		want   string
	}{
		{1e6, "", false, "1000000"},
		{float32(0.1), "", false, "0.1"},
		{1e20, "", false, "1e+20"},
		{0.0, "", false, "0"},
		{true, "BOOL", false, "true"},
		{at, "DATETIME", false, "2026-01-05 07:08:09.123456+01:00"},
		{at, "TIMESTAMPTZ", false, "2026-01-05 07:08:09.123456+01:00"},
		{at, "TIMESTAMP WITH TIME ZONE", false, "2026-01-05 07:08:09.123456+01:00"},
		{at, "DATE", false, "2026-01-05 07:08:09.123456+01:00"},
		{time.Date(2026, 1, 5, 7, 0, 0, 0, time.FixedZone("", 7200)), "DATETIME", false, "2026-01-05 07:00:00+02:00"},
		{time.Date(2026, 1, 5, 7, 8, 9, 0, time.UTC), "DATE", false, "2026-01-05 07:08:09"},
		{time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), "DATE", false, "2026-01-05"},
		{time.Date(2026, 1, 5, 0, 0, 0, 0, time.FixedZone("", -5400)), "DATE", false, "2026-01-05 00:00:00-01:30"},
		{time.Date(2026, 1, 5, 7, 0, 0, 0, time.UTC), "TIMESTAMPTZ", false, "2026-01-05 07:00:00+00:00"},
		{[]byte("é"), "TEXT", false, "é"},
		{[]byte{0xff}, "TEXT", false, "<binary 1 B>"},
		{make([]byte, 1229), "BLOB", true, "<binary 1.2 KB>"},
		{make([]byte, 3<<20), "BLOB", true, "<binary 3.0 MB>"},
	} {
		if got := cell(c.v, c.typ, c.binary); got.Text != c.want {
			t.Errorf("%T %s: got %q, want %q", c.v, c.typ, got.Text, c.want)
		}
	}
}

// panicDialect panics one time at a place in a run.
type panicDialect struct {
	dialect
	at string
}

func (p *panicDialect) boom(at string) {
	if p.at == at {
		p.at = ""
		panic("boom " + at)
	}
}

func (p *panicDialect) cancel(ctx context.Context, conn *sql.Conn) (context.Context, context.CancelFunc, func() bool) {
	p.boom("cancel")
	return p.dialect.cancel(ctx, conn)
}

func (p *panicDialect) binary(typ string) bool { // for each value of a row
	p.boom("row")
	return p.dialect.binary(typ)
}

func (p *panicDialect) txOpen(conn *sql.Conn) bool {
	p.boom("state")
	return p.dialect.txOpen(conn)
}

// A panic ends the run with an error. The connection works again after it.
func TestPanicInRun(t *testing.T) {
	ctx := context.Background()
	for _, at := range []string{"cancel", "row", "state"} {
		c := sqliteFile(t, "a.db")
		d := open(t, c, "")
		mustRun(t, d, "CREATE TABLE t (x)")
		mustRun(t, d, "BEGIN")
		mustRun(t, d, "INSERT INTO t VALUES (1)")
		d.dl = &panicDialect{d.dl, at}
		run, cancel := context.WithCancel(ctx)
		results := 0
		err := d.RunAll(run, []sqltext.Statement{stmt("SAVEPOINT a"), stmt("SELECT * FROM t"), stmt("INSERT INTO t VALUES (2)")}, 0,
			func(_ int, r Result) { results++ })
		if err == nil || !strings.Contains(err.Error(), "boom "+at) || results == 0 || results == 3 {
			t.Errorf("%s: %v after %d results", at, err, results)
		}
		cancel() // it must not reach the closed session
		if d.TxOpen() {
			t.Errorf("%s: open transaction", at)
		}
		done := make(chan Result, 1)
		go func() { done <- d.Run(ctx, stmt("SELECT count(*) FROM t"), 0) }()
		select {
		case r := <-done:
			if r.Err != nil || r.Rows[0][0].Text != "0" {
				t.Errorf("%s: next run: %+v", at, r)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the connection is locked", at)
		}
		closed := make(chan error, 1)
		go func() { closed <- d.Close() }()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: Close does not end", at)
		}
	}
}
