package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func text(s string) Cell { return Cell{Text: s} }

// cells makes the values of one row from name, value, name, value. The value
// nil is NULL.
func cells(pairs ...any) map[string]Cell {
	m := map[string]Cell{}
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] == nil {
			m[pairs[i].(string)] = Cell{Null: true}
		} else {
			m[pairs[i].(string)] = text(fmt.Sprint(pairs[i+1]))
		}
	}
	return m
}

func tableOf(t *testing.T, d *DB, name string) Table {
	t.Helper()
	for _, x := range tablesOf(t, d) {
		if x.Name == name && (x.Schema == "" || x.Schema == "public") {
			table, err := d.Table(context.Background(), x.Schema, name)
			if err != nil {
				t.Fatal(err)
			}
			return table
		}
	}
	t.Fatalf("no table %q", name)
	return Table{}
}

func mustApply(t *testing.T, d *DB, table Table, cs ...Change) {
	t.Helper()
	if err := d.Apply(context.Background(), table, cs); err != nil {
		t.Fatal(err)
	}
}

// want compares all rows of the query with the values.
func want(t *testing.T, d *DB, query string, values ...string) {
	t.Helper()
	if got := rowText(mustRun(t, d, query)); !slices.Equal(got, values) {
		t.Fatalf("%s: got %q, want %q", query, got, values)
	}
}

func isConflict(t *testing.T, err error, index int, parts ...string) {
	t.Helper()
	var conflict ConflictError
	if !errors.As(err, &conflict) || conflict.Index != index {
		t.Fatalf("got %v, want a conflict of change %d", err, index)
	}
	for _, p := range parts {
		if !strings.Contains(conflict.Reason, p) {
			t.Fatalf("reason %q does not contain %q", conflict.Reason, p)
		}
	}
}

func contains(t *testing.T, err error, part string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		t.Fatalf("got %v, want %q", err, part)
	}
}

// spyLost runs a function at the last test of the connection before a COMMIT.
type spyLost struct {
	dialect
	before, after func()
}

func (s *spyLost) lost(ctx context.Context, conn *sql.Conn) bool {
	if s.before != nil {
		s.before()
	}
	lost := s.dialect.lost(ctx, conn)
	if s.after != nil {
		s.after()
	}
	return lost
}

// spyBegin changes the write connection before the app prepares it.
type spyBegin struct {
	dialect
	setup string
}

func (s *spyBegin) begin(ctx context.Context, c *appConn, t Table) error {
	if _, err := c.run(ctx, s.setup); err != nil {
		return err
	}
	return s.dialect.begin(ctx, c, t)
}

// testEdit has the tests of row changes for all databases.
func testEdit(t *testing.T, c Config, password string) {
	ctx := context.Background()
	q := testSQL[c.Driver]
	d, other := open(t, c, password), open(t, c, password)
	// setup makes a table with three rows.
	const all = "SELECT id, a, b FROM edit_t ORDER BY id"
	setup := func(t *testing.T) Table {
		t.Helper()
		recreate(t, d, "edit_t", "id INTEGER PRIMARY KEY, a VARCHAR(100), b VARCHAR(100) UNIQUE")
		mustRun(t, d, "INSERT INTO edit_t VALUES (1, 'a1', 'b1'), (2, 'a2', 'b2'), (3, 'a3', 'b3')")
		return tableOf(t, d, "edit_t")
	}
	before := []string{"1", "a1", "b1", "2", "a2", "b2", "3", "a3", "b3"}
	first := Change{Kind: Update, Key: cells("id", 1), Old: cells("a", "a1"), New: cells("a", "new")}

	t.Run("batch", func(t *testing.T) {
		table := setup(t)
		mustApply(t, d, table, first,
			Change{Kind: Insert, New: cells("id", 4, "a", "a4")},
			Change{Kind: Delete, Key: cells("id", 2), Old: cells("id", 2, "a", "a2", "b", "b2")},
			// The order counts: the value is free after the delete.
			Change{Kind: Update, Key: cells("id", 3), Old: cells("b", "b3", "a", "a3"), New: cells("b", "b2", "a", nil)})
		want(t, d, all, "1", "new", "b1", "3", "NULL", "b2", "4", "a4", "NULL")
		if d.TxOpen() || q.inTx(d) {
			t.Error("the session has a transaction")
		}
		mustApply(t, d, table)
	})

	t.Run("conflict", func(t *testing.T) {
		table := setup(t)
		second := Change{Kind: Update, Key: cells("id", 2), Old: cells("a", "a2"), New: cells("a", "mine")}
		mustRun(t, other, "UPDATE edit_t SET a = '"+strings.Repeat("long ", 20)+"' WHERE id = 2")
		err := d.Apply(ctx, table, []Change{first, second})
		isConflict(t, err, 1, `"a"`, "long long")
		if len(err.Error()) > 120 {
			t.Errorf("the error is long: %v", err)
		}
		want(t, d, "SELECT a FROM edit_t WHERE id = 1", "a1")
		mustRun(t, other, "UPDATE edit_t SET a = NULL WHERE id = 2")
		isConflict(t, d.Apply(ctx, table, []Change{first, second}), 1, `"a"`, "NULL")
		isConflict(t, d.Apply(ctx, table, []Change{first, {Kind: Delete, Key: cells("id", 2), Old: cells("b", "b2", "a", "a2")}}), 1, `"a"`)
		mustRun(t, other, "DELETE FROM edit_t WHERE id = 2")
		isConflict(t, d.Apply(ctx, table, []Change{first, second}), 1, "gone")
		isConflict(t, d.Apply(ctx, table, []Change{first, {Kind: Delete, Key: cells("id", 2)}}), 1, "gone")
		// The first change makes the second one wrong.
		isConflict(t, d.Apply(ctx, table, []Change{first, first}), 1, "new")
		want(t, d, all, "1", "a1", "b1", "3", "a3", "b3")
	})

	t.Run("unique rule", func(t *testing.T) {
		table := setup(t)
		err := d.Apply(ctx, table, []Change{first, {Kind: Insert, New: cells("id", 9, "b", "b3")}})
		contains(t, err, "Change 2: ")
		if errors.Is(err, ErrCommitUnknown) {
			t.Error(err)
		}
		want(t, d, all, before...)
	})

	t.Run("NULL, empty and key", func(t *testing.T) {
		table := setup(t)
		mustApply(t, d, table, Change{Kind: Update, Key: cells("id", 1), Old: cells("a", "a1", "b", "b1"), New: cells("a", "", "b", nil)})
		want(t, d, "SELECT a, b FROM edit_t WHERE id = 1", "", "NULL")
		isConflict(t, d.Apply(ctx, table, []Change{{Kind: Update, Key: cells("id", 1), Old: cells("a", nil), New: cells("a", "x")}}), 0, `"a"`)
		isConflict(t, d.Apply(ctx, table, []Change{{Kind: Update, Key: cells("id", 1), Old: cells("b", ""), New: cells("b", "x")}}), 0, `"b"`)
		mustApply(t, d, table, Change{Kind: Update, Key: cells("id", 1), Old: cells("id", 1), New: cells("id", 7)},
			Change{Kind: Update, Key: cells("id", 7), Old: cells("a", "", "b", nil), New: cells("a", nil, "b", "")})
		want(t, d, "SELECT id, a, b FROM edit_t WHERE id = 7", "7", "NULL", "")
		contains(t, d.Apply(ctx, table, []Change{{Kind: Update, Key: cells("id", 7), Old: cells("id", 7), New: cells("id", nil)}}), "NULL")
	})

	t.Run("binary to NULL", func(t *testing.T) {
		typ, value := "BLOB", "X'00FF'"
		if c.Driver == "postgres" {
			typ, value = "BYTEA", `'\x00ff'`
		}
		recreate(t, d, "edit_b", "id INTEGER PRIMARY KEY, v "+typ+", must "+typ+" NOT NULL")
		mustRun(t, d, "INSERT INTO edit_b VALUES (1, "+value+", "+value+")")
		table := tableOf(t, d, "edit_b")
		clear := func(column, raw string) error {
			return d.Apply(ctx, table, []Change{{Kind: Update, Key: cells("id", 1),
				Old: map[string]Cell{column: {Text: "<binary 2 B>", Binary: true, Raw: raw}}, New: cells(column, nil)}})
		}
		isConflict(t, clear("v", "\x00\xfe"), 0, `"v"`) // the size is the same
		if err := clear("must", "\x00\xff"); err == nil || strings.Contains(err.Error(), "binary") {
			t.Error(err) // only the database knows the rule
		}
		if err := clear("v", "\x00\xff"); err != nil {
			t.Error(err)
		}
		if row := mustRun(t, d, "SELECT v, must FROM edit_b").Rows[0]; !row[0].Null || row[1].Raw != "\x00\xff" {
			t.Errorf("%+v", row)
		}
	})

	t.Run("same value", func(t *testing.T) {
		table := setup(t)
		mustApply(t, d, table, Change{Kind: Update, Key: cells("id", 1), Old: cells("a", "a1"), New: cells("a", "a1")})
		want(t, d, all, before...)
	})

	t.Run("open transaction", func(t *testing.T) {
		table := setup(t)
		mustRun(t, d, "BEGIN")
		if err := d.Apply(ctx, table, []Change{first}); err == nil || err.Error() != "Commit or roll back the open transaction first" {
			t.Fatal(err)
		}
		mustRun(t, d, "ROLLBACK")
		run, cancel := context.WithCancel(ctx)
		done := make(chan Result)
		go func() { done <- d.Run(run, stmt(q.slow), 0) }()
		for !d.busy.Load() {
			time.Sleep(time.Millisecond)
		}
		if err := d.Apply(ctx, table, []Change{first}); err != ErrBusy {
			t.Errorf("busy: %v", err)
		}
		if _, err := d.SessionTable(ctx, "", "edit_t"); err != ErrBusy {
			t.Errorf("SessionTable: %v", err)
		}
		cancel()
		<-done
		want(t, d, all, before...)
	})

	t.Run("checks", func(t *testing.T) {
		table := setup(t)
		mustRun(t, d, "DROP VIEW IF EXISTS edit_v")
		recreate(t, d, "edit_no_key", "id INTEGER, a VARCHAR(100)")
		mustRun(t, d, "CREATE VIEW edit_v AS SELECT id, a FROM edit_t")
		defer mustRun(t, d, "DROP VIEW edit_v")
		noKey, view := tableOf(t, d, "edit_no_key"), tableOf(t, d, "edit_v")
		ro := c
		ro.ReadOnly = true
		readOnly := open(t, ro, password)
		binary := map[string]Cell{"a": {Text: "<binary 1 B>", Binary: true, Raw: "\x00"}}
		for name, x := range map[string]struct {
			d     *DB
			table Table
			c     Change
			err   string
		}{
			"no key":         {d, noKey, first, "has no primary key"},
			"view":           {d, view, first, "view"},
			"read-only":      {readOnly, table, first, "read-only"},
			"binary new":     {d, table, Change{Kind: Insert, New: binary}, "binary"},
			"binary old":     {d, table, Change{Kind: Update, Key: cells("id", 1), Old: binary, New: cells("a", "x")}, "binary"},
			"binary key":     {d, table, Change{Kind: Delete, Key: map[string]Cell{"id": binary["a"]}}, "binary"},
			"key is NULL":    {d, table, Change{Kind: Delete, Key: cells("id", nil)}, `"id"`},
			"no key value":   {d, table, Change{Kind: Delete, Old: cells("id", 1)}, `"id"`},
			"not in the key": {d, table, Change{Kind: Delete, Key: cells("id", 1, "a", "a1")}, `"a"`},
			"column":         {d, table, Change{Kind: Insert, New: cells("nope", 1)}, `"nope"`},
			"no old value":   {d, table, Change{Kind: Update, Key: cells("id", 1), New: cells("a", "x")}, `"a"`},
			"no new value":   {d, table, Change{Kind: Update, Key: cells("id", 1), Old: cells("a", "a1")}, "new value"},
		} {
			spy := &spyDialect{dialect: x.d.dl}
			x.d.dl = spy
			// The error in the last change must also stop the first one.
			cs := []Change{x.c}
			if x.table.Name == "edit_t" {
				cs = []Change{first, x.c}
			}
			err := x.d.Apply(ctx, x.table, cs)
			x.d.dl = spy.dialect
			if err == nil || !strings.Contains(err.Error(), x.err) || spy.statements != 0 {
				t.Errorf("%s: %v, %d statements", name, err, spy.statements)
			}
		}
		want(t, d, all, before...)
	})

	t.Run("definition changed", func(t *testing.T) {
		for _, sql := range []string{"ALTER TABLE edit_t ADD COLUMN extra INTEGER", "DROP TABLE edit_t", "other key"} {
			table := setup(t)
			if sql == "other key" {
				recreate(t, other, "edit_t", "id INTEGER, a VARCHAR(100), b VARCHAR(100) UNIQUE, PRIMARY KEY (id, b)")
				mustRun(t, other, "INSERT INTO edit_t VALUES (1, 'a1', 'b1')")
			} else {
				mustRun(t, other, sql)
			}
			if err := d.Apply(ctx, table, []Change{first}); err == nil || errors.Is(err, ErrCommitUnknown) {
				t.Errorf("%s: %v", sql, err)
			}
			if sql != "DROP TABLE edit_t" {
				want(t, d, "SELECT a FROM edit_t WHERE id = 1", "a1")
			}
		}
	})

	t.Run("default values", func(t *testing.T) {
		recreate(t, d, "edit_d", "k VARCHAR(10) DEFAULT 'kk' PRIMARY KEY, n INTEGER DEFAULT 5")
		table := tableOf(t, d, "edit_d")
		mustApply(t, d, table, Change{Kind: Insert})
		want(t, d, "SELECT k, n FROM edit_d", "kk", "5")
		mustRun(t, d, "DELETE FROM edit_d")
		mustRun(t, d, d.Preview(table, []Change{{Kind: Insert}})[0])
		want(t, d, "SELECT k, n FROM edit_d", "kk", "5")
	})

	t.Run("names, quotes and preview", func(t *testing.T) {
		id := d.dl.quoteIdent
		name := "my \"t\" ? $1 `x`"
		recreate(t, d, id(name), id("the \"key\"")+" VARCHAR(40), n INTEGER, "+id("a b")+" VARCHAR(100), PRIMARY KEY ("+id("the \"key\"")+", n)")
		table := tableOf(t, d, name)
		odd := "O'Brien \\ \\' \" ? $1 é😀 -- /* \t\r\n\x1b[31m x\u0085"
		cs := []Change{
			{Kind: Insert, New: cells("the \"key\"", "O'Brien", "n", 1, "a b", "x")},
			{Kind: Insert, New: cells("the \"key\"", "O'Brien", "n", 2, "a b", "x")},
			{Kind: Insert, New: cells("the \"key\"", "gone", "n", 1)},
			{Kind: Update, Key: cells("the \"key\"", "O'Brien", "n", 2), Old: cells("a b", "x", "the \"key\"", "O'Brien"), New: cells("a b", odd, "the \"key\"", "\\")},
			{Kind: Delete, Key: cells("the \"key\"", "gone", "n", 1), Old: cells("a b", nil)},
		}
		read := "SELECT * FROM " + id(name) + " ORDER BY n"
		mustApply(t, d, table, cs...)
		result := []string{"O'Brien", "1", "x", "\\", "2", odd}
		want(t, d, read, result...)
		mustRun(t, d, "DELETE FROM "+id(name))
		sqls := d.Preview(table, cs)
		if len(sqls) != len(cs) {
			t.Fatalf("%d statements", len(sqls))
		}
		for _, sql := range sqls {
			if strings.ContainsFunc(sql, func(r rune) bool { return r < ' ' || r >= 0x7f && r < 0xa0 }) {
				t.Errorf("control characters in %q", sql)
			}
			mustRun(t, d, sql)
		}
		want(t, d, read, result...)
		if c.Driver != "sqlite" && !strings.HasPrefix(sqls[4], "DELETE FROM "+id(map[string]string{"postgres": "public", "mysql": "dbterm"}[c.Driver])+"."+id(name)+" WHERE ") {
			t.Errorf("not qualified: %s", sqls[4])
		}
		blob := map[string]Cell{"a b": {Text: "<binary 2 B>", Binary: true, Raw: "\x00\xff"}}
		if sql := d.Preview(table, []Change{{Kind: Insert, New: blob}})[0]; !strings.Contains(strings.ToLower(sql), "00ff") {
			t.Errorf("binary: %q", sql)
		}
	})

	// lock starts a transaction that holds the write lock of row 2.
	lock := func(t *testing.T, sql string) {
		t.Helper()
		// A failed test must not keep the lock.
		t.Cleanup(func() { other.Run(ctx, stmt("ROLLBACK"), 0) })
		mustRun(t, other, "BEGIN")
		mustRun(t, other, sql)
	}
	second := Change{Kind: Update, Key: cells("id", 2), Old: cells("a", "a2"), New: cells("a", "mine")}

	t.Run("wait for a lock", func(t *testing.T) {
		for _, end := range []string{"COMMIT", "ROLLBACK"} {
			table := setup(t)
			lock(t, "UPDATE edit_t SET a = 'theirs' WHERE id = 2")
			done := make(chan error, 1)
			go func() { done <- d.Apply(ctx, table, []Change{first, second}) }()
			time.Sleep(300 * time.Millisecond)
			start := time.Now()
			want(t, d, "SELECT 1", "1") // the session is free
			if time.Since(start) > time.Second {
				t.Errorf("the session waited %v", time.Since(start))
			}
			select {
			case err := <-done:
				t.Fatalf("no wait: %v", err)
			default:
			}
			mustRun(t, other, end)
			err := <-done
			if end == "COMMIT" {
				isConflict(t, err, 1, "theirs")
				want(t, d, all, "1", "a1", "b1", "2", "theirs", "b2", "3", "a3", "b3")
			} else if err != nil {
				t.Fatal(err)
			} else {
				want(t, d, all, "1", "new", "b1", "2", "mine", "b2", "3", "a3", "b3")
			}
		}
	})

	t.Run("cancel during the wait", func(t *testing.T) {
		table := setup(t)
		lock(t, "UPDATE edit_t SET a = 'theirs' WHERE id = 2")
		run, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := d.Apply(run, table, []Change{first, second})
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCommitUnknown) || time.Since(start) > 2*time.Second {
			t.Errorf("%v after %v", err, time.Since(start))
		}
		// The first row has no lock any more.
		start = time.Now()
		mustRun(t, other, "UPDATE edit_t SET b = 'free' WHERE id = 1")
		if time.Since(start) > time.Second {
			t.Errorf("the lock stayed %v", time.Since(start))
		}
		mustRun(t, other, "ROLLBACK")
		want(t, d, all, before...)
	})

	t.Run("close during the wait", func(t *testing.T) {
		d := open(t, c, password)
		table := setup(t)
		lock(t, "UPDATE edit_t SET a = 'theirs' WHERE id = 2")
		done := make(chan error, 1)
		go func() { done <- d.Apply(ctx, table, []Change{first, second}) }()
		time.Sleep(300 * time.Millisecond)
		start := time.Now()
		if err := d.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err == nil || time.Since(start) > 2*time.Second {
			t.Errorf("%v after %v", err, time.Since(start))
		}
		mustRun(t, other, "ROLLBACK")
		want(t, other, all, before...)
	})

	t.Run("cancel before the COMMIT", func(t *testing.T) {
		table := setup(t)
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		spy := &spyLost{dialect: d.dl, after: cancel}
		d.dl = spy
		err := d.Apply(run, table, []Change{first})
		d.dl = spy.dialect
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrCommitUnknown) {
			t.Errorf("got %v", err)
		}
		want(t, d, all, before...)
	})

	t.Run("session table", func(t *testing.T) {
		table := setup(t)
		mustRun(t, d, "DROP VIEW IF EXISTS edit_v")
		mustRun(t, d, "CREATE VIEW edit_v AS SELECT id, a FROM edit_t")
		defer mustRun(t, d, "DROP VIEW edit_v")
		same := func(schema string) {
			t.Helper()
			got, err := d.SessionTable(ctx, schema, "edit_t")
			if err != nil || got.Schema != table.Schema || got.Name != table.Name || !reflect.DeepEqual(got.Columns, table.Columns) {
				t.Fatalf("got %+v, %v", got, err)
			}
		}
		same("")
		same(map[string]string{"sqlite": "main", "postgres": "public", "mysql": "dbterm"}[c.Driver])
		_, err := d.SessionTable(ctx, "", "edit_v")
		contains(t, err, "view")
		_, err = d.SessionTable(ctx, "", "edit_missing")
		contains(t, err, "edit_missing")

		// The questions change nothing in an open transaction.
		mustRun(t, d, "BEGIN")
		mustRun(t, d, "INSERT INTO edit_t VALUES (8, 'a8', 'b8')")
		same("")
		if _, err := d.SessionTable(ctx, "", "edit_missing"); err == nil {
			t.Error("no error")
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := d.SessionTable(cancelled, "", "edit_t"); !errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
		if !d.TxOpen() || !q.inTx(d) {
			t.Fatal("the transaction ended")
		}
		mustRun(t, d, "COMMIT")
		want(t, d, "SELECT a FROM edit_t WHERE id = 8", "a8")

		mustRun(t, d, "CREATE TEMPORARY TABLE edit_t (id INTEGER PRIMARY KEY, a VARCHAR(100), b VARCHAR(100))")
		_, err = d.SessionTable(ctx, "", "edit_t")
		contains(t, err, "temporary")
		mustRun(t, d, map[string]string{"sqlite": "DROP TABLE temp.edit_t", "postgres": "DROP TABLE pg_temp.edit_t",
			"mysql": "DROP TEMPORARY TABLE edit_t"}[c.Driver])
		same("")

		// The result can be used for a write.
		got, _ := d.SessionTable(ctx, "", "edit_t")
		mustApply(t, d, got, first)
		want(t, d, "SELECT a FROM edit_t WHERE id = 1", "new")
	})
}

// typed is a value of one column type.
type typed struct {
	typ, start, typed, stored string // start is SQL, stored is the shown result
}

// testTypes changes, inserts and finds a value of each type.
func testTypes(t *testing.T, d *DB, types []typed) {
	for _, x := range types {
		t.Run(x.typ+" "+x.typed, func(t *testing.T) {
			recreate(t, d, "types_t", "id INTEGER PRIMARY KEY, v "+x.typ)
			mustRun(t, d, "INSERT INTO types_t VALUES (1, "+x.start+"), (3, "+x.start+")")
			table := tableOf(t, d, "types_t")
			rows := map[string]Result{"browse": d.Browse(context.Background(), table, 0, 10), "run": mustRun(t, d, "SELECT id, v FROM types_t ORDER BY id")}
			i := 0
			for from, r := range rows {
				id := []string{"1", "3"}[i]
				change := Change{Kind: Update, Key: cells("id", id), Old: map[string]Cell{"v": r.Rows[i][1]}, New: cells("v", x.typed)}
				insert := Change{Kind: Insert, New: cells("id", 10+i, "v", x.typed)}
				if err := d.Apply(context.Background(), table, []Change{change, insert}); err != nil {
					t.Fatal(from, err)
				}
				want(t, d, "SELECT v FROM types_t WHERE id IN ("+id+", "+fmt.Sprint(10+i)+")", x.stored, x.stored)
				// The preview does the same.
				mustRun(t, d, "DELETE FROM types_t WHERE id > 10")
				mustRun(t, d, "UPDATE types_t SET v = "+x.start+" WHERE id = "+id)
				for _, sql := range d.Preview(table, []Change{change, {Kind: Insert, New: cells("id", 20+i, "v", x.typed)}}) {
					mustRun(t, d, sql)
				}
				want(t, d, "SELECT v FROM types_t WHERE id IN ("+id+", "+fmt.Sprint(20+i)+")", x.stored, x.stored)
				i++
			}
		})
	}
}

// refuses tells that the text is not a value of the type.
func refuses(t *testing.T, d *DB, typ string, bad ...string) {
	t.Helper()
	recreate(t, d, "types_t", "id INTEGER PRIMARY KEY, v "+typ)
	mustRun(t, d, "INSERT INTO types_t (id) VALUES (1)")
	table := tableOf(t, d, "types_t")
	for _, s := range bad {
		for _, c := range []Change{{Kind: Insert, New: cells("id", 2, "v", s)}, {Kind: Update, Key: cells("id", 1), Old: cells("v", nil), New: cells("v", s)}} {
			if err := d.Apply(context.Background(), table, []Change{c}); err == nil {
				t.Errorf("%s accepts %q as %q", typ, s, rowText(mustRun(t, d, "SELECT v FROM types_t WHERE v IS NOT NULL")))
				mustRun(t, d, "DELETE FROM types_t WHERE id = 2")
				mustRun(t, d, "UPDATE types_t SET v = NULL")
			}
		}
	}
}

// testKeys changes the row b of two rows with almost the same key.
func testKeys(t *testing.T, d *DB, keys [][3]string) {
	for _, k := range keys {
		t.Run("key "+k[0], func(t *testing.T) {
			recreate(t, d, "keys_t", "k "+k[0]+" PRIMARY KEY, v VARCHAR(10)")
			mustRun(t, d, "INSERT INTO keys_t VALUES ("+k[1]+", 'a'), ("+k[2]+", 'b')")
			r := mustRun(t, d, "SELECT k, v FROM keys_t WHERE v = 'b'")
			table := tableOf(t, d, "keys_t")
			mustApply(t, d, table, Change{Kind: Update, Key: map[string]Cell{"k": r.Rows[0][0]}, Old: cells("v", "b"), New: cells("v", "c")})
			want(t, d, "SELECT v FROM keys_t ORDER BY v", "a", "c")
			mustApply(t, d, table, Change{Kind: Delete, Key: map[string]Cell{"k": r.Rows[0][0]}, Old: map[string]Cell{"k": r.Rows[0][0], "v": text("c")}})
			want(t, d, "SELECT v FROM keys_t", "a")
		})
	}
}

// testEditServer has the tests of row changes for a database with a server.
func testEditServer(t *testing.T, c Config) {
	ctx := context.Background()
	other := open(t, c, testPassword)
	kill := func(id string) {
		sql := "SELECT pg_terminate_backend(" + id + ")"
		if c.Driver == "mysql" {
			sql = "KILL " + id
		}
		mustRun(t, other, sql)
		time.Sleep(50 * time.Millisecond)
	}
	setup := func() Table {
		recreate(t, other, "edit_t", "id INTEGER PRIMARY KEY, a VARCHAR(100)")
		mustRun(t, other, "INSERT INTO edit_t VALUES (1, 'a1')")
		return tableOf(t, other, "edit_t")
	}
	change := []Change{{Kind: Update, Key: cells("id", 1), Old: cells("a", "a1"), New: cells("a", "new")}}
	// writer returns the id of the session that has the lock of the row.
	writer := func() string {
		t.Helper()
		sql, admin := "SELECT DISTINCT pid FROM pg_locks WHERE relation = 'edit_t'::regclass AND mode = 'RowExclusiveLock'", other
		if c.Driver == "mysql" {
			sql, admin = `SELECT DISTINCT t.processlist_id FROM performance_schema.data_locks l
				JOIN performance_schema.threads t ON t.thread_id = l.thread_id
				WHERE l.object_schema = 'dbterm' AND l.object_name = 'edit_t'`, rootDB(t)
		}
		r := mustRun(t, admin, sql)
		if len(r.Rows) != 1 {
			t.Fatalf("%d writers", len(r.Rows))
		}
		return r.Rows[0][0].Text
	}

	t.Run("lost before the COMMIT", func(t *testing.T) {
		table := setup()
		d := open(t, c, testPassword)
		spy := &spyLost{dialect: d.dl, before: func() { kill(writer()) }}
		d.dl = spy
		err := d.Apply(ctx, table, change)
		d.dl = spy.dialect
		if err == nil || errors.Is(err, ErrCommitUnknown) {
			t.Fatalf("got %v", err)
		}
		want(t, other, "SELECT a FROM edit_t", "a1")
		mustApply(t, d, table, change...)
	})

	t.Run("lost during the COMMIT", func(t *testing.T) {
		for _, how := range []string{"killed", "saved", "cancelled"} {
			table := setup()
			c, p := throughProxy(t, c)
			d := open(t, c, testPassword)
			run, cancel := context.WithCancel(ctx)
			defer cancel()
			result := "new"
			d.dl = &spyLost{dialect: d.dl, after: func() {
				if how == "killed" {
					result = "a1"
					kill(writer())
					return
				}
				// The COMMIT arrives, the answer does not.
				p.answers.Store(map[string]int64{"postgres": 1}[c.Driver])
				p.Close()
				if how == "cancelled" {
					time.AfterFunc(200*time.Millisecond, cancel)
				} else {
					time.AfterFunc(200*time.Millisecond, p.cut)
				}
			}}
			start := time.Now()
			err := d.Apply(run, table, change)
			if !errors.Is(err, ErrCommitUnknown) || errors.Is(err, context.Canceled) || time.Since(start) > 3*time.Second {
				t.Errorf("%s: got %v after %v", how, err, time.Since(start))
			}
			want(t, other, "SELECT a FROM edit_t", result)
		}
	})

	t.Run("lost during a write", func(t *testing.T) {
		table := setup()
		d := open(t, c, testPassword)
		defer other.Run(ctx, stmt("ROLLBACK"), 0)
		mustRun(t, other, "BEGIN")
		mustRun(t, other, "UPDATE edit_t SET a = 'theirs'")
		done := make(chan error, 1)
		c, p := throughProxy(t, c)
		slow := open(t, c, testPassword)
		go func() { done <- slow.Apply(ctx, table, change) }()
		time.Sleep(300 * time.Millisecond)
		p.cut()
		if err := <-done; err == nil || errors.Is(err, ErrCommitUnknown) {
			t.Errorf("got %v", err)
		}
		mustRun(t, other, "ROLLBACK")
		want(t, d, "SELECT a FROM edit_t", "a1")
	})
}

func TestSQLiteEdit(t *testing.T) {
	c := sqliteFile(t, "a.db")
	d, ctx := open(t, c, ""), context.Background()
	testTypes(t, d, []typed{
		{"INTEGER", "5", "9223372036854775807", "9223372036854775807"},
		{"DECIMAL(10,2)", "1.5", "12.25", "12.25"},
		{"REAL", "1.5", "0.1", "0.1"},
		{"BOOLEAN", "1", "0", "0"},
		{"TEXT", "'x'", `it's "a" \ \' é😀`, `it's "a" \ \' é😀`},
		{"TEXT", "'5'", "007", "007"},
		{"DATE", "'2026-01-05'", "2026-02-06", "2026-02-06"},
		{"DATETIME", "'2026-1-5 7:00'", "2026-1-5 8:00", "2026-1-5 8:00"},
		{"JSON", `'{"a": 1}'`, `{"a": [1, null]}`, `{"a": [1, null]}`},
	})
	testKeys(t, d, [][3]string{
		{"INTEGER", "9223372036854775806", "9223372036854775807"},
		{"TEXT", "'a'", "'A'"},
		{"TEXT", "'1'", "'1.0'"},
		{"REAL", "0.1", "0.30000000000000004"},
		{"DATETIME", "'2026-01-05 07:00:01'", "'2026-01-05 07:00:00'"},
		{"DATETIME", "'2026-01-05 07:00:01'", "'2026-01-05T07:00:00Z'"}, // the driver shows a different text
		{"DATE", "'2026-1-5'", "20260105"},
		// These columns do not convert a value.
		{"", "'a'", "5"}, {"", "0", "'a'"}, {"BLOB", "1", "'2'"}, {"", "1", "2.5"}, {"", "1e19", "1e20"}, {"ANY", "'x'", "7"},
	})
	key := func(s string) Change {
		return Change{Kind: Update, Key: cells("k", s), Old: cells("v", "b"), New: cells("v", "c")}
	}

	t.Run("two rows with one key text", func(t *testing.T) {
		for _, x := range [][4]string{{"", "1", "'1'", "1"}, {"DATETIME", "'2026-01-05T07:00:00Z'", "'2026-01-05 07:00:00'", "2026-01-05 07:00:00"}} {
			recreate(t, d, "twin", "k "+x[0]+" PRIMARY KEY, v TEXT")
			mustRun(t, d, "INSERT INTO twin VALUES ("+x[1]+", 'b'), ("+x[2]+", 'b')")
			contains(t, d.Apply(ctx, tableOf(t, d, "twin"), []Change{key(x[3])}), "more than one row")
			want(t, d, "SELECT v FROM twin", "b", "b")
		}
	})

	t.Run("storage class", func(t *testing.T) {
		recreate(t, d, "loose", "k PRIMARY KEY, v, b BLOB, n INTEGER")
		table := tableOf(t, d, "loose")
		for _, x := range []struct{ start, typed, class, preview string }{
			{"5", "6", "integer", "6"}, {"5", "1.5", "real", "1.5"}, {"5", "six", "text", "'six'"}, {"5", "007", "text", "'007'"},
			{"5", "99999999999999999999", "text", "'99999999999999999999'"}, {"5", "0x10", "text", "'0x10'"}, {"5", "inf", "text", "'inf'"},
			{"2.5", "3", "real", "3.0"}, {"2.5", "1e3", "real", "1000.0"}, {"2.5", "9007199254740993", "integer", "9007199254740993"},
			{"'x'", "6", "text", "'6'"}, {"NULL", "6", "text", "'6'"}, {"5", "", "text", "''"},
		} {
			mustRun(t, d, "DELETE FROM loose")
			mustRun(t, d, "INSERT INTO loose VALUES (1, "+x.start+", "+x.start+", 1)")
			r := mustRun(t, d, "SELECT k, v, b FROM loose")
			change := Change{Kind: Update, Key: map[string]Cell{"k": r.Rows[0][0]}, Old: map[string]Cell{"v": r.Rows[0][1], "b": r.Rows[0][2]},
				New: cells("v", x.typed, "b", x.typed)}
			mustApply(t, d, table, change)
			want(t, d, "SELECT typeof(v), typeof(b), typeof(k) FROM loose", x.class, x.class, "integer")
			if sql := d.Preview(table, []Change{change})[0]; !strings.Contains(sql, `"v" = `+x.preview+",") || !strings.HasSuffix(sql, `WHERE "k" = 1`) {
				t.Errorf("%s to %s: %s", x.start, x.typed, sql)
			}
		}
		mustRun(t, d, "UPDATE loose SET v = X'00'")
		isConflict(t, d.Apply(ctx, table, []Change{{Kind: Update, Key: cells("k", 1), Old: cells("v", "<binary 1 B>"), New: cells("v", "x")}}), 0, `"v"`)
	})

	t.Run("trigger", func(t *testing.T) {
		recreate(t, d, "trig", "k INTEGER PRIMARY KEY, v TEXT")
		mustRun(t, d, "INSERT INTO trig VALUES (1, 'b'), (2, 'b')")
		table := tableOf(t, d, "trig")
		for _, kind := range []string{"UPDATE", "DELETE", "INSERT"} {
			mustRun(t, d, "CREATE TRIGGER stop_"+kind+" BEFORE "+kind+" ON trig BEGIN SELECT RAISE(IGNORE); END")
			last := map[string]Change{"UPDATE": {Kind: Update, Key: cells("k", 2), Old: cells("v", "b"), New: cells("v", "c")},
				"DELETE": {Kind: Delete, Key: cells("k", 2)}, "INSERT": {Kind: Insert, New: cells("k", 3)}}[kind]
			cs := []Change{{Kind: Insert, New: cells("k", 9)}, last}
			if kind == "INSERT" {
				cs = []Change{key("1"), last}
			}
			contains(t, d.Apply(ctx, table, cs), "0 rows")
			mustRun(t, d, "DROP TRIGGER stop_"+kind)
		}
		// A trigger that also changes other rows does not count.
		mustRun(t, d, "CREATE TRIGGER more AFTER UPDATE OF v ON trig BEGIN UPDATE trig SET k = k + 10; END")
		mustApply(t, d, table, key("1"))
		want(t, d, "SELECT k, v FROM trig ORDER BY k", "11", "c", "12", "b")
	})

	t.Run("COMMIT fails", func(t *testing.T) {
		recreate(t, d, "child_t", "k INTEGER PRIMARY KEY, p INTEGER REFERENCES parent_t (k) DEFERRABLE INITIALLY DEFERRED")
		recreate(t, d, "parent_t", "k INTEGER PRIMARY KEY")
		err := d.Apply(ctx, tableOf(t, d, "child_t"), []Change{{Kind: Insert, New: cells("k", 1, "p", 5)}})
		contains(t, err, "FOREIGN KEY")
		if errors.Is(err, ErrCommitUnknown) {
			t.Error(err)
		}
		want(t, d, "SELECT count(*) FROM child_t", "0")
	})

	t.Run("answer of the COMMIT", func(t *testing.T) {
		conn, err := d.pool.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		// Without a transaction, a ROLLBACK is not possible after the error.
		if err := (&appConn{d: d, conn: conn}).commit(ctx); !errors.Is(err, ErrCommitUnknown) {
			t.Errorf("got %v", err)
		}
	})

	t.Run("conflict rule of the table", func(t *testing.T) {
		recreate(t, d, "rule", "k INTEGER PRIMARY KEY ON CONFLICT REPLACE, u TEXT UNIQUE ON CONFLICT REPLACE, n TEXT NOT NULL ON CONFLICT REPLACE DEFAULT 'dd'")
		mustRun(t, d, "INSERT INTO rule VALUES (1, 'a', 'x'), (2, 'b', 'y')")
		table := tableOf(t, d, "rule")
		for _, c := range []Change{
			{Kind: Update, Key: cells("k", 1), Old: cells("u", "a"), New: cells("u", "b")},
			{Kind: Update, Key: cells("k", 1), New: cells("k", 2)},
			{Kind: Update, Key: cells("k", 1), Old: cells("n", "x"), New: cells("n", nil)},
			{Kind: Insert, New: cells("k", 3, "u", "b", "n", "z")},
			{Kind: Insert, New: cells("k", 2, "n", "z")},
			{Kind: Insert, New: cells("k", 3, "n", nil)},
		} {
			if err := d.Apply(ctx, table, []Change{c}); err == nil || !strings.Contains(err.Error(), "constraint failed") {
				t.Errorf("%+v: %v", c, err)
			}
			if r := d.Run(ctx, stmt(d.Preview(table, []Change{c})[0]), 0); r.Err == nil {
				t.Errorf("no error for the preview %s", r.SQL)
			}
			want(t, d, "SELECT * FROM rule ORDER BY k", "1", "a", "x", "2", "b", "y")
		}
	})

	t.Run("trigger with a conflict rule", func(t *testing.T) {
		recreate(t, d, "audited", "k INTEGER PRIMARY KEY, v TEXT")
		recreate(t, d, "audit", "k INTEGER PRIMARY KEY, v TEXT")
		mustRun(t, d, "CREATE TRIGGER audit_u AFTER UPDATE ON audited BEGIN INSERT OR REPLACE INTO audit VALUES (1, NEW.v); END")
		mustRun(t, d, "CREATE TRIGGER audit_i AFTER INSERT ON audited BEGIN INSERT OR REPLACE INTO audit VALUES (1, NEW.v); END")
		mustRun(t, d, "INSERT INTO audited VALUES (1, 'a')")
		table := tableOf(t, d, "audited")
		cs := []Change{{Kind: Update, Key: cells("k", 1), Old: cells("v", "a"), New: cells("v", "b")}, {Kind: Insert, New: cells("k", 2, "v", "c")}}
		for i, c := range cs {
			mustApply(t, d, table, c)
			want(t, d, "SELECT * FROM audit", "1", []string{"b", "c"}[i])
		}
		if sql := strings.Join(d.Preview(table, cs), " "); strings.Contains(sql, "ABORT") {
			t.Errorf("preview %s", sql)
		}
		// Apply reads the rule again.
		recreate(t, d, "audited", "k INTEGER PRIMARY KEY, v TEXT UNIQUE on conflict replace")
		mustRun(t, d, "INSERT INTO audited VALUES (1, 'a'), (2, 'b')")
		contains(t, d.Apply(ctx, table, cs[:1]), "UNIQUE constraint failed: audited.v")
		want(t, d, "SELECT * FROM audited ORDER BY k", "1", "a", "2", "b")
	})

	t.Run("query_only", func(t *testing.T) {
		mustRun(t, d, "PRAGMA query_only = 1")
		_, err := d.SessionTable(ctx, "", "rule")
		contains(t, err, "query_only")
		mustRun(t, d, "PRAGMA query_only = 0")
		if _, err := d.SessionTable(ctx, "", "rule"); err != nil {
			t.Error(err)
		}
	})

	t.Run("WITHOUT ROWID and attached", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE norow (k TEXT PRIMARY KEY, v TEXT) WITHOUT ROWID")
		mustRun(t, d, "INSERT INTO norow VALUES ('1', 'b')")
		mustApply(t, d, tableOf(t, d, "norow"), key("1"))
		want(t, d, "SELECT v FROM norow", "c")

		mustRun(t, d, "ATTACH ':memory:' AS far")
		mustRun(t, d, "CREATE TABLE far.only_far (k INTEGER PRIMARY KEY)")
		mustRun(t, d, "CREATE TABLE far.norow (k TEXT PRIMARY KEY, v TEXT)")
		for _, schema := range []string{"", "FAR"} {
			_, err := d.SessionTable(ctx, schema, "only_far")
			contains(t, err, "attached")
		}
		_, err := d.SessionTable(ctx, "far", "norow")
		contains(t, err, "attached")
		if table, err := d.SessionTable(ctx, "", "NoRow"); err != nil || len(table.PrimaryKey()) != 1 {
			t.Errorf("got %+v, %v", table, err)
		}
	})
}

func TestPostgresEdit(t *testing.T) {
	t.Parallel()
	c := dockerConfig(t, "postgres")
	// A database of its own keeps the tables away from other tests.
	admin := open(t, c, testPassword)
	mustRun(t, admin, "DROP DATABASE IF EXISTS edit_db")
	mustRun(t, admin, "CREATE DATABASE edit_db")
	c.Database = "edit_db"
	d, ctx := open(t, c, testPassword), context.Background()
	mustRun(t, d, "CREATE TYPE mood AS ENUM ('sad', 'so ok', '2')")
	mustRun(t, d, "CREATE DOMAIN small AS int CHECK (VALUE < 10)")
	const uuid = "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"
	testTypes(t, d, []typed{
		{"integer", "5", "-2147483648", "-2147483648"},
		{"bigint", "5", "9223372036854775807", "9223372036854775807"},
		{"numeric(40,2)", "1.5", "12345678901234567890123456789012345678.91", "12345678901234567890123456789012345678.91"},
		{"real", "1.5", "0.1", "0.1"},
		{"double precision", "1.5", "0.30000000000000004", "0.30000000000000004"},
		{"boolean", "true", "false", "false"},
		{"text", "'x'", `it's "a" \ \' é😀`, `it's "a" \ \' é😀`},
		{"date", "'2026-01-05'", "2026-02-06", "2026-02-06"},
		{"time", "'07:00'", "08:09:10.5", "08:09:10.5"},
		{"timestamp", "'2026-01-05 07:00'", "2026-02-06 08:09:10.123456", "2026-02-06 08:09:10.123456"},
		{"timestamptz", "'2026-01-05 07:00+00'", "2026-02-06 08:09:10+02", "2026-02-06 06:09:10+00"},
		{"interval", "'1 day'", "2 days 03:00:00", "2 days 03:00:00"},
		{"json", `'{"a":  1}'`, `{"a":  [1, null]}`, `{"a":  [1, null]}`},
		{"jsonb", `'{"a":  1}'`, `{"b": 1, "a": "it's \\ x"}`, `{"a": "it's \\ x", "b": 1}`},
		{"mood", "'sad'", "2", "2"},
		{"uuid", "'" + strings.Replace(uuid, "a", "b", 1) + "'", uuid, uuid},
		{"integer[]", "'{1,2}'", "{1,NULL,3}", "{1,NULL,3}"},
		{"text[]", "'{a}'", `{"a b","c\"d",\\x}`, `{"a b","c\"d","\\x"}`},
		{"mood[]", "'{sad}'", `{"so ok"}`, `{"so ok"}`},
		{"small", "5", "6", "6"},
		{"bit(3)", "B'101'", "011", "011"},
		{"money", "5", "$12.50", "$12.50"},
		{"inet", "'10.0.0.1'", "10.0.0.2", "10.0.0.2"},
		{"int4range", "'[1,5)'", "[2,6)", "[2,6)"},
		{"point", "'(1,2)'", "(3,4)", "(3,4)"},
	})
	refuses(t, d, "integer", "1.5", "x", "", "2147483648")
	refuses(t, d, "mood", "1", "happy")
	refuses(t, d, "varchar(3)", "abcd")
	refuses(t, d, "date", "2026-02-31")
	testKeys(t, d, [][3]string{
		{"bigint", "9223372036854775806", "9223372036854775807"}, {"text", "'a'", "'A'"}, {"varchar(5)", "'1'", "'1.0'"}, {"char(5)", "'a'", "'b'"},
		{"numeric", "12345678901234567890.1", "12345678901234567890.2"}, {"real", "0.1", "0.10000001"},
		{"double precision", "0.3", "0.30000000000000004"}, {"timestamptz", "'2026-01-05 07:00+00'", "'2026-01-05 08:00+00'"},
		{"date", "'2026-01-05'", "'2026-05-01'"}, {"uuid", "'" + strings.Replace(uuid, "a", "b", 1) + "'", "'" + uuid + "'"}, {"mood", "'sad'", "'so ok'"},
		{"integer[]", "'{1}'", "'{1,2}'"}, {"boolean", "false", "true"}, {"small", "1", "2"}, {"interval", "'1 day'", "'2 days'"},
	})
	change := func(key Cell, old, new string) []Change {
		return []Change{{Kind: Update, Key: map[string]Cell{"k": key}, Old: cells("v", old), New: cells("v", new)}}
	}

	t.Run("settings of the session", func(t *testing.T) {
		defer mustRun(t, d, "RESET ALL")
		for _, x := range []struct{ typ, wrong, right, setting string }{
			// The text of the second key means the first row in the other session.
			{"date", "'2026-05-01'", "'2026-01-05'", "SET DateStyle = 'SQL, DMY'"},
			{"timestamptz", "'2026-01-05 07:00+00'", "'2026-01-05 01:30+00'", "SET TIME ZONE 'Asia/Kolkata'"},
			{"interval", "'1 day'", "'-1 day'", "SET IntervalStyle = 'sql_standard'"},
		} {
			mustRun(t, d, "RESET ALL")
			recreate(t, d, "sets", "k "+x.typ+" PRIMARY KEY, v "+x.typ)
			mustRun(t, d, "INSERT INTO sets VALUES ("+x.wrong+", "+x.wrong+"), ("+x.right+", "+x.right+")")
			plain := tableOf(t, d, "sets")
			mustRun(t, d, x.setting)
			row := mustRun(t, d, "SELECT k, v FROM sets WHERE k = "+x.right).Rows[0]
			// A table of the pool can give a conflict, and no wrong write.
			if err := d.Apply(ctx, plain, change(row[0], row[1].Text, row[0].Text)); err != nil {
				isConflict(t, err, 0)
			}
			want(t, d, "SELECT count(*) FROM sets WHERE k = v", "2")
			// A value of Browse does not depend on the session.
			page := d.Browse(ctx, plain, 0, 1).Rows[0]
			mustApply(t, d, plain, change(page[0], page[1].Text, page[1].Text)...)
			table, err := d.SessionTable(ctx, "", "sets")
			if err != nil {
				t.Fatal(err)
			}
			first := mustRun(t, d, "SELECT k FROM sets WHERE k = "+x.wrong).Rows[0][0].Text
			mustApply(t, d, table, change(row[0], row[1].Text, first)...)
			want(t, d, "SELECT count(*) FROM sets WHERE v = "+x.wrong, "2")
		}
		mustRun(t, d, "SET client_encoding = 'LATIN1'")
		_, err := d.SessionTable(ctx, "", "sets")
		contains(t, err, "UTF8")
		mustRun(t, d, "RESET client_encoding")
		// The pool can also hide digits.
		recreate(t, d, "sets", "k double precision PRIMARY KEY, v text")
		mustRun(t, d, "INSERT INTO sets VALUES (0.1, 'a'), (0.1000000000000001, 'a')")
		mustRun(t, d, "ALTER DATABASE edit_db SET extra_float_digits = 0")
		defer mustRun(t, d, "ALTER DATABASE edit_db RESET extra_float_digits")
		short := open(t, c, testPassword)
		contains(t, short.Apply(ctx, tableOf(t, short, "sets"), change(text("0.1"), "a", "b")), "digits")
	})

	t.Run("defaults of the server", func(t *testing.T) {
		drop := func() {
			for _, sql := range []string{"DROP DATABASE IF EXISTS edit_style_db WITH (FORCE)", "DROP ROLE IF EXISTS edit_style_role"} {
				if r := admin.Run(ctx, stmt(sql), 0); r.Err != nil {
					t.Error(r.Err)
				}
			}
		}
		drop()
		t.Cleanup(drop) // after the connections are closed, also after a failure
		mustRun(t, admin, "CREATE ROLE edit_style_role LOGIN PASSWORD '"+testPassword+"'")
		mustRun(t, admin, "CREATE DATABASE edit_style_db OWNER edit_style_role")
		c := c
		c.User, c.Database = "edit_style_role", "edit_style_db"
		// The order of day and month stays as the server has it.
		for _, x := range []struct{ target, style, day string }{
			{"DATABASE edit_style_db", "SQL, MDY", "2026-05-01"}, {"ROLE edit_style_role", "Postgres, DMY", "2026-01-05"},
		} {
			mustRun(t, admin, "ALTER "+x.target+" SET DateStyle = '"+x.style+"'")
			mustRun(t, admin, "ALTER "+x.target+" SET TimeZone = 'Asia/Kolkata'")
			d := open(t, c, testPassword)
			recreate(t, d, "styles", "k int PRIMARY KEY, at timestamptz, day date")
			mustRun(t, d, "INSERT INTO styles VALUES (1, '2026-01-05 07:00+00', NULL)")
			table := tableOf(t, d, "styles")
			for i := range 2 {
				r := d.Browse(ctx, table, 0, 1)
				if i == 1 {
					r = mustRun(t, d, "SELECT * FROM styles WHERE k = 1")
					var err error
					if table, err = d.SessionTable(ctx, "", "styles"); err != nil {
						t.Fatal(err)
					}
				}
				at := map[string]Cell{"at": r.Rows[0][1]}
				if at["at"].Text != "2026-01-05 12:30:00+05:30" {
					t.Errorf("%s: shown as %q", x.style, at["at"].Text)
				}
				next := map[string]Cell{"k": text(fmt.Sprint(i + 2)), "at": at["at"], "day": text("05/01/2026")}
				mustApply(t, d, table, Change{Kind: Update, Key: cells("k", 1), Old: at, New: at}, Change{Kind: Insert, New: next})
				want(t, d, "SELECT count(*) FROM styles WHERE at <> '2026-01-05 07:00+00'", "0")
				want(t, d, "SELECT day FROM styles WHERE k = "+fmt.Sprint(i+2), x.day)
			}
			mustRun(t, d, "RESET DateStyle")
			_, err := d.SessionTable(ctx, "", "styles")
			contains(t, err, "DateStyle")
		}
	})

	t.Run("ambiguous settings", func(t *testing.T) {
		defer mustRun(t, d, "RESET ALL")
		mustRun(t, d, "CREATE DOMAIN moment AS timestamptz")
		mustRun(t, d, "CREATE DOMAIN ratio AS float8")
		mustRun(t, d, "CREATE TYPE pair AS (a int, b moment[])")
		mustRun(t, d, "CREATE TYPE share AS (a int, b ratio)")
		for typ, setting := range map[string]string{
			"timestamptz": "DateStyle", "timestamptz[]": "DateStyle", "moment": "DateStyle", "moment[]": "DateStyle", "pair": "DateStyle",
			"pair[]": "DateStyle", "tstzrange": "DateStyle", "tstzmultirange": "DateStyle",
			"real": "extra_float_digits", "double precision": "extra_float_digits", "float8[]": "extra_float_digits", "ratio": "extra_float_digits",
			"share": "extra_float_digits", "point": "extra_float_digits",
		} {
			mustRun(t, d, "RESET ALL")
			recreate(t, d, "ambi", "k int PRIMARY KEY, v "+typ)
			if _, err := d.SessionTable(ctx, "", "ambi"); err != nil {
				t.Errorf("%s: %v", typ, err)
			}
			mustRun(t, d, "SET "+setting+" = "+map[string]string{"DateStyle": "'SQL, DMY'", "extra_float_digits": "0"}[setting])
			if _, err := d.SessionTable(ctx, "", "ambi"); err == nil || !strings.Contains(err.Error(), setting) {
				t.Errorf("%s: got %v", typ, err)
			}
		}
		mustRun(t, d, "RESET ALL")
		mustRun(t, d, "SET DateStyle = 'ISO, DMY'")
		recreate(t, d, "ambi", "k timestamptz PRIMARY KEY")
		if _, err := d.SessionTable(ctx, "", "ambi"); err != nil {
			t.Error(err)
		}
		// The text of a name depends on the search path.
		mustRun(t, d, "CREATE DOMAIN rel AS regclass")
		for _, typ := range []string{"regclass", "regtype", "rel"} {
			recreate(t, d, "ambi", "k "+typ+" PRIMARY KEY, v text")
			mustRun(t, d, "INSERT INTO ambi VALUES ('"+map[string]string{"regtype": "int4"}[typ]+map[string]string{"regclass": "ambi", "rel": "ambi"}[typ]+"', 'a')")
			r := mustRun(t, d, "SELECT k FROM ambi")
			contains(t, d.Apply(ctx, tableOf(t, d, "ambi"), change(r.Rows[0][0], "a", "b")), "reg")
		}
	})

	t.Run("constant defaults", func(t *testing.T) {
		defer mustRun(t, d, "RESET ALL")
		for _, x := range [][2]string{
			{"timestamptz DEFAULT '2026-01-05 07:00+00'", "SET TIME ZONE 'Asia/Kolkata'"}, {"date DEFAULT '2026-01-05'", "SET DateStyle = 'SQL, DMY'"},
			{"interval DEFAULT '1 day 02:00'", "SET IntervalStyle = 'iso_8601'"}, {`bytea DEFAULT '\x00ff'`, "SET bytea_output = 'escape'"},
		} {
			mustRun(t, d, "RESET ALL")
			recreate(t, d, "defs", "k int PRIMARY KEY, v "+x[0]+", w text")
			mustRun(t, d, "INSERT INTO defs (k, w) VALUES (1, 'a')")
			mustRun(t, d, x[1])
			table, err := d.SessionTable(ctx, "", "defs")
			if err != nil {
				t.Fatal(err)
			}
			if err := d.Apply(ctx, table, []Change{{Kind: Update, Key: cells("k", 1), Old: cells("w", "a"), New: cells("w", "b")}}); err != nil {
				t.Errorf("%s: %v", x[0], err)
			}
		}
	})

	t.Run("limits of the session", func(t *testing.T) {
		recreate(t, d, "limits", "k int PRIMARY KEY, v text")
		mustRun(t, d, "CREATE ROLE edit_role")
		defer mustRun(t, d, "DROP ROLE edit_role")
		for _, x := range [][3]string{
			{"SET default_transaction_read_only = on", "RESET default_transaction_read_only", "read-only"},
			{"BEGIN READ ONLY", "ROLLBACK", "read-only"}, {"SET ROLE edit_role", "RESET ROLE", "edit_role"},
			{"SET SESSION AUTHORIZATION edit_role", "RESET SESSION AUTHORIZATION", "edit_role"},
		} {
			mustRun(t, d, x[0])
			_, err := d.SessionTable(ctx, "", "limits")
			mustRun(t, d, x[1])
			contains(t, err, x[2])
		}
		if _, err := d.SessionTable(ctx, "", "limits"); err != nil {
			t.Error(err)
		}
	})

	t.Run("binary column", func(t *testing.T) {
		refuses(t, d, "bytea", "x", "", `\x00`)
		mustApply(t, d, tableOf(t, d, "types_t"), Change{Kind: Insert, New: cells("id", 5, "v", nil)})
	})

	t.Run("search path", func(t *testing.T) {
		defer mustRun(t, d, "SET search_path = public")
		mustRun(t, d, "CREATE SCHEMA s1")
		mustRun(t, d, `CREATE SCHEMA "S 2"`)
		mustRun(t, d, "CREATE TABLE s1.t (k int PRIMARY KEY, v text)")
		mustRun(t, d, `CREATE TABLE "S 2".t (k int PRIMARY KEY, v text)`)
		mustRun(t, d, "CREATE TABLE public.t (k int PRIMARY KEY, v text)")
		for path, schema := range map[string]string{"s1, public": "s1", `"S 2", s1`: "S 2", "public": "public", "missing, public, s1": "public"} {
			mustRun(t, d, "SET search_path = "+path)
			table, err := d.SessionTable(ctx, "", "t")
			if err != nil || table.Schema != schema || table.Name != "t" {
				t.Fatalf("%s: got %+v, %v", path, table, err)
			}
			mustApply(t, d, table, Change{Kind: Insert, New: cells("k", 1, "v", schema)})
			want(t, d, "SELECT v FROM t", schema)
			mustRun(t, d, "DELETE FROM t")
		}
		mustRun(t, d, "SET search_path = ''")
		_, err := d.SessionTable(ctx, "", "t")
		contains(t, err, "does not exist")
		if table, err := d.SessionTable(ctx, "s1", "t"); err != nil || table.Schema != "s1" {
			t.Errorf("got %+v, %v", table, err)
		}
		for name, part := range map[string]string{"pg_class": "system", "tables": "does not exist", "T": "does not exist"} {
			_, err := d.SessionTable(ctx, "", name)
			contains(t, err, part)
		}
		mustRun(t, d, "CREATE TEMPORARY TABLE tmp (k int PRIMARY KEY)")
		_, err = d.SessionTable(ctx, "pg_temp", "tmp")
		contains(t, err, "temporary")
	})

	t.Run("failed transaction", func(t *testing.T) {
		mustRun(t, d, "BEGIN")
		d.Run(ctx, stmt("SELECT 1/0"), 0)
		if _, err := d.SessionTable(ctx, "", "t"); err == nil || !d.TxOpen() {
			t.Errorf("got %v, open %v", err, d.TxOpen())
		}
		mustRun(t, d, "ROLLBACK")
		// A cancel or a limit of the user stops the question, not the transaction.
		other := open(t, c, testPassword)
		mustRun(t, d, "CREATE TABLE keep_it (k int)")
		mustRun(t, d, "BEGIN")
		mustRun(t, d, "SAVEPOINT mine")
		mustRun(t, d, "INSERT INTO keep_it VALUES (1)")
		mustRun(t, d, "SET LOCAL lock_timeout = '1s'")
		mustRun(t, other, "BEGIN")
		mustRun(t, other, "LOCK TABLE pg_catalog.pg_class IN ACCESS EXCLUSIVE MODE")
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		if _, err := d.SessionTable(short, "", "t"); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrSessionLost) {
			t.Errorf("got %v", err)
		}
		_, err := d.SessionTable(ctx, "", "t")
		contains(t, err, "lock timeout")
		mustRun(t, other, "ROLLBACK")
		if !d.TxOpen() {
			t.Error("the transaction ended")
		}
		mustRun(t, d, "RELEASE SAVEPOINT mine")
		mustRun(t, d, "COMMIT")
		want(t, d, "SELECT count(*) FROM keep_it", "1")
	})

	t.Run("triggers and rules", func(t *testing.T) {
		recreate(t, d, "trig", "k int PRIMARY KEY, v text")
		mustRun(t, d, "INSERT INTO trig VALUES (1, 'a'), (2, 'a')")
		table := tableOf(t, d, "trig")
		mustRun(t, d, "CREATE FUNCTION nothing() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'")
		last := map[string]Change{"UPDATE": change(text("2"), "a", "b")[0], "DELETE": {Kind: Delete, Key: cells("k", 2)}, "INSERT": {Kind: Insert, New: cells("k", 3)}}
		for kind, c := range last {
			for _, sql := range []string{"CREATE TRIGGER x BEFORE " + kind + " ON trig FOR EACH ROW EXECUTE FUNCTION nothing()",
				"CREATE RULE x AS ON " + kind + " TO trig DO INSTEAD NOTHING"} {
				mustRun(t, d, sql)
				one := Change{Kind: Insert, New: cells("k", 9)}
				if kind == "INSERT" {
					one = change(text("1"), "a", "b")[0]
				}
				contains(t, d.Apply(ctx, table, []Change{one, c}), "0 rows")
				mustRun(t, d, "DROP "+strings.Fields(sql)[1]+" x ON trig")
			}
		}
		mustRun(t, d, "CREATE RULE x AS ON UPDATE TO trig DO INSTEAD UPDATE trig SET v = 'all'")
		if err := d.Apply(ctx, table, change(text("1"), "a", "b")); err == nil {
			t.Error("no error for two rows")
		}
		mustRun(t, d, "DROP RULE x ON trig")
		want(t, d, "SELECT k, v FROM trig ORDER BY k", "1", "a", "2", "a")
		// An error of the COMMIT is a clear answer.
		mustRun(t, d, "CREATE FUNCTION fails() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''not today''; END'")
		mustRun(t, d, "CREATE CONSTRAINT TRIGGER x AFTER UPDATE ON trig DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION fails()")
		err := d.Apply(ctx, table, change(text("1"), "a", "b"))
		contains(t, err, "not today")
		if errors.Is(err, ErrCommitUnknown) {
			t.Error(err)
		}
		// The user cancels the COMMIT.
		mustRun(t, d, "CREATE OR REPLACE FUNCTION fails() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN PERFORM pg_sleep(20); RETURN NULL; END'")
		short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		start := time.Now()
		if err := d.Apply(short, table, change(text("1"), "a", "b")); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Errorf("got %v after %v", err, time.Since(start))
		}
		// The end of the session gives a FATAL error. It is not a clear answer.
		done := make(chan error, 1)
		go func() { done <- d.Apply(ctx, table, change(text("1"), "a", "b")) }()
		killed := false
		for range 100 {
			r := mustRun(t, admin, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query = 'COMMIT' AND state = 'active' AND datname = 'edit_db'")
			if killed = len(r.Rows) == 1; killed {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err := <-done; !killed || !errors.Is(err, ErrCommitUnknown) || !strings.Contains(err.Error(), "57P01") {
			t.Errorf("killed %v: got %v", killed, err)
		}
		want(t, d, "SELECT k, v FROM trig ORDER BY k", "1", "a", "2", "a")
	})

	t.Run("COMMIT answers ROLLBACK", func(t *testing.T) {
		conn, err := d.pool.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.ExecContext(ctx, "BEGIN")
		conn.ExecContext(ctx, "SELECT 1/0")
		if err := (&appConn{d: d, conn: conn}).commit(ctx); err == nil || errors.Is(err, ErrCommitUnknown) {
			t.Errorf("got %v", err)
		}
	})

	t.Run("inheritance and default isolation", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE base (k int PRIMARY KEY, v text)")
		mustRun(t, d, "CREATE TABLE sub () INHERITS (base)")
		mustRun(t, d, "INSERT INTO base VALUES (1, 'a')")
		mustRun(t, d, "INSERT INTO sub VALUES (1, 'a')")
		contains(t, d.Apply(ctx, tableOf(t, d, "base"), change(text("1"), "a", "b")), "more than one row")
		want(t, d, "SELECT v FROM base", "a", "a")
	})
}

func TestMySQLEdit(t *testing.T) {
	t.Parallel()
	root, ctx := rootDB(t), context.Background()
	for _, sql := range []string{"DROP DATABASE IF EXISTS edit_db", "DROP DATABASE IF EXISTS edit_db2", "CREATE DATABASE edit_db", "CREATE DATABASE edit_db2"} {
		mustRun(t, root, sql)
	}
	c := dockerConfig(t, "mysql")
	c.User, c.Database = "root", "edit_db"
	d := open(t, c, testPassword)
	types := []typed{
		{"INT", "5", "-2147483648", "-2147483648"},
		{"BIGINT UNSIGNED", "5", "18446744073709551615", "18446744073709551615"},
		{"DECIMAL(40,2)", "1.5", "12345678901234567890123456789012345678.91", "12345678901234567890123456789012345678.91"},
		{"FLOAT", "1.5", "0.1", "0.1"},
		{"DOUBLE", "1.5", "0.30000000000000004", "0.30000000000000004"},
		{"BOOLEAN", "TRUE", "0", "0"},
		{"TEXT", "'x'", `it's "a" \ \' é😀`, `it's "a" \ \' é😀`},
		{"DATE", "'2026-01-05'", "2026-02-06", "2026-02-06"},
		{"TIME", "'07:00:00'", "-100:00:01", "-100:00:01"},
		{"DATETIME(3)", "'2026-01-05 07:00:00'", "2026-02-06 08:09:10.120", "2026-02-06 08:09:10.120"},
		{"TIMESTAMP NULL", "'2026-01-05 07:00:00'", "2026-02-06 08:09:10", "2026-02-06 08:09:10"},
		{"YEAR", "2026", "2027", "2027"},
		{"JSON", `'{"a": 1}'`, `{"a": "it's \\ x"}`, `{"a": "it's \\ x"}`},
		{"ENUM('a','b c','it''s','2')", "'a'", "2", "2"},
		{"ENUM('a','b c','it''s','2')", "'a'", "it's", "it's"},
		{"SET('x','y')", "'x'", "x,y", "x,y"},
		{"BIT(10)", "b'101'", "513", "513"},
		{"BIT(64)", "1", "18446744073709551615", "18446744073709551615"},
		{"BIT", "0", "1", "1"},
	}
	testTypes(t, d, types)
	testKeys(t, d, [][3]string{
		{"BIGINT UNSIGNED", "18446744073709551614", "18446744073709551615"}, {"VARCHAR(5)", "'a'", "'b'"},
		{"DECIMAL(40,5)", "12345678901234567890.1", "12345678901234567890.2"}, {"BIT(10)", "49", "513"}, {"BIT(10)", "513", "1"},
		{"DOUBLE", "0.3", "0.30000000000000004"}, {"DATETIME(6)", "'2026-01-05 07:00:00.000001'", "'2026-01-05 07:00:00.000002'"},
		{"ENUM('a','b')", "'a'", "'b'"}, {"YEAR", "2026", "0"}, {"TIME", "'07:00:00'", "'-07:00:00'"},
	})

	t.Run("server without strict mode", func(t *testing.T) {
		loose := open(t, c, testPassword)
		plain := loose.dl
		for _, m := range []string{"", "NO_BACKSLASH_ESCAPES,ANSI_QUOTES"} {
			// The server can also hide the notes.
			loose.dl = &spyBegin{plain, "SET sql_mode = '" + m + "', sql_notes = 0, max_error_count = 0"}
			for typ, bad := range map[string][]string{
				"INT": {"1.5", "x", "", "2147483648"}, "INT UNSIGNED": {"-1"}, "TINYINT": {"300"}, "DECIMAL(5,2)": {"x", "12345"},
				"VARCHAR(3)": {"abcd", "ab   "}, "DATE": {"2026-02-31", "x", "2026-01-05 10:00:00"},
				"ENUM('a','b''2''c')": {"2", "c", " 1", "+1"}, "SET('x','y')": {"3", "x,2"}, "ENUM('2','a')": {" 2"}, "SET('2','a')": {" 2"},
				"BIT(10)": {"x", "1024", "-1", "1.5"}, "BIT(64)": {"-1"}, "JSON": {"{"}, "TIME": {"x"},
			} {
				refuses(t, loose, typ, bad...)
			}
		}
		// The write must not leave its settings in the pool.
		recreate(t, loose, "zero", "k INT AUTO_INCREMENT PRIMARY KEY, v VARCHAR(40)")
		mustApply(t, loose, tableOf(t, loose, "zero"), Change{Kind: Insert, New: cells("k", 0, "v", `\' x`)})
		want(t, loose, "SELECT k, v FROM zero", "0", `\' x`)
		for range maxConns - 1 {
			conn, err := loose.pool.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			var mode string
			if err := conn.QueryRowContext(ctx, "SELECT @@sql_mode").Scan(&mode); err != nil || strings.Contains(mode, "STRICT_ALL") {
				t.Errorf("mode %q, %v", mode, err)
			}
		}
	})

	t.Run("binary column", func(t *testing.T) {
		for _, typ := range []string{"BINARY(2)", "VARBINARY(5)", "BLOB", "LONGBLOB", "GEOMETRY", "POINT", "MULTIPOLYGON"} {
			refuses(t, d, typ, "", "x")
			mustApply(t, d, tableOf(t, d, "types_t"), Change{Kind: Insert, New: cells("id", 5, "v", nil)})
		}
	})

	t.Run("generated column", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE gen (k INT PRIMARY KEY, price DECIMAL(10,2), total DECIMAL(10,2) AS (price * 1.175), day DATE, `a'b` VARCHAR(3))")
		mustRun(t, d, "INSERT INTO gen (k, price) VALUES (1, 1)")
		table := tableOf(t, d, "gen")
		mustApply(t, d, table, Change{Kind: Update, Key: cells("k", 1), Old: cells("price", "1.00"), New: cells("price", "1.11")},
			Change{Kind: Insert, New: cells("k", 2, "price", "1.11")})
		want(t, d, "SELECT total FROM gen", "1.30", "1.30")
		// The server can have a different language for its notes.
		spy := &spyBegin{d.dl, "SET lc_messages = 'de_DE'"}
		d.dl = spy
		err := d.Apply(ctx, table, []Change{{Kind: Update, Key: cells("k", 1), Old: cells("price", "1.11"), New: cells("price", "1.13")}})
		d.dl = spy.dialect
		if err != nil {
			t.Errorf("German notes: %v", err)
		}
		for _, bad := range []map[string]Cell{cells("price", "1.111"), cells("price", "1.11", "day", "2026-01-05 10:00:00"), cells("price", "1.11", "a'b", "ab  ")} {
			bad["k"] = text("3")
			contains(t, d.Apply(ctx, table, []Change{{Kind: Insert, New: bad}}), "for column")
		}
	})

	t.Run("TIMESTAMP in the key", func(t *testing.T) {
		defer mustRun(t, d, "SET time_zone = DEFAULT")
		mustRun(t, d, "CREATE TABLE stamps (at TIMESTAMP, n INT, v VARCHAR(5), PRIMARY KEY (n, at))")
		mustRun(t, d, "SET time_zone = '+00:00'")
		// These two rows show the same text in Berlin.
		mustRun(t, d, "INSERT INTO stamps VALUES ('2026-10-25 00:30:00', 1, 'a'), ('2026-10-25 01:30:00', 1, 'a')")
		for _, zone := range []string{"Europe/Berlin", "+05:00", "-03:30", "UTC", "SYSTEM"} {
			mustRun(t, d, "SET time_zone = '"+zone+"'")
			r := mustRun(t, d, "SELECT * FROM stamps LIMIT 1")
			table, err := d.SessionTable(ctx, "", "stamps")
			if err != nil {
				t.Fatal(err)
			}
			at := map[string]Cell{"at": r.Rows[0][0], "n": text("1")}
			err = d.Apply(ctx, table, []Change{{Kind: Update, Key: at, Old: cells("v", "a"), New: cells("v", "a")}})
			if zone == "Europe/Berlin" {
				contains(t, err, "TIMESTAMP")
			} else if err != nil {
				t.Errorf("%s: %v", zone, err)
			}
		}
	})

	t.Run("limits of the session", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE limits (k INT PRIMARY KEY)")
		mustRun(t, d, "DROP ROLE IF EXISTS edit_role")
		mustRun(t, d, "CREATE ROLE edit_role")
		defer mustRun(t, d, "DROP ROLE edit_role")
		mustRun(t, d, "GRANT edit_role TO root")
		for _, x := range [][3]string{{"SET SESSION TRANSACTION READ ONLY", "SET SESSION TRANSACTION READ WRITE", "read-only"}, {"SET ROLE edit_role", "SET ROLE NONE", "edit_role"}} {
			mustRun(t, d, x[0])
			_, err := d.SessionTable(ctx, "", "limits")
			mustRun(t, d, x[1])
			contains(t, err, x[2])
		}
		if _, err := d.SessionTable(ctx, "", "limits"); err != nil {
			t.Error(err)
		}
	})

	t.Run("full length of CHAR", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE pads (k CHAR(5) PRIMARY KEY, v CHAR(5))")
		mustRun(t, d, "INSERT INTO pads VALUES ('a', 'x'), ('b', 'x')")
		mustRun(t, d, "SET @old = @@sql_mode")
		mustRun(t, d, "SET sql_mode = CONCAT(@@sql_mode, ',PAD_CHAR_TO_FULL_LENGTH')")
		row := mustRun(t, d, "SELECT * FROM pads WHERE v = 'x    ' ORDER BY k LIMIT 1").Rows[0]
		table, err := d.SessionTable(ctx, "", "pads")
		mustRun(t, d, "SET sql_mode = @old")
		if err != nil || row[0].Text != "a    " {
			t.Fatalf("%+v, %v", row, err)
		}
		mustApply(t, d, table, Change{Kind: Update, Key: map[string]Cell{"k": row[0]}, Old: map[string]Cell{"v": row[1]}, New: cells("v", "y")})
		want(t, d, "SELECT * FROM pads", "a", "y", "b", "x")
	})

	t.Run("engine and key", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE isam (k INT PRIMARY KEY, v VARCHAR(5)) ENGINE=MyISAM")
		contains(t, d.Apply(ctx, tableOf(t, d, "isam"), []Change{{Kind: Insert, New: cells("k", 1)}}), "MyISAM")
		want(t, d, "SELECT count(*) FROM isam", "0")
		// Two different values can have the same text.
		mustRun(t, d, "CREATE TABLE floats (k FLOAT PRIMARY KEY, v VARCHAR(5))")
		mustRun(t, d, "INSERT INTO floats VALUES (0.5, 'a'), (0.50000006, 'a')")
		contains(t, d.Apply(ctx, tableOf(t, d, "floats"), []Change{{Kind: Delete, Key: cells("k", "0.5")}}), "digits")
		// The database finds the key without a check of the letter case.
		mustRun(t, d, "CREATE TABLE letters (k VARCHAR(5) PRIMARY KEY, v VARCHAR(5))")
		mustRun(t, d, "INSERT INTO letters VALUES ('ABC', 'a')")
		isConflict(t, d.Apply(ctx, tableOf(t, d, "letters"), []Change{{Kind: Delete, Key: cells("k", "abc")}}), 0, `"k"`, "ABC")
	})

	t.Run("time zone of the session", func(t *testing.T) {
		defer mustRun(t, d, "SET time_zone = DEFAULT")
		mustRun(t, d, "SET time_zone = '+00:00'")
		mustRun(t, d, "CREATE TABLE zones (k TIMESTAMP PRIMARY KEY, v VARCHAR(5), at TIMESTAMP NULL)")
		mustRun(t, d, "INSERT INTO zones VALUES ('2026-01-05 07:00:00', 'a', NULL), ('2026-01-05 12:00:00', 'a', NULL)")
		mustRun(t, d, "SET time_zone = '+05:00'")
		// This text means the second row for the pool.
		table, err := d.SessionTable(ctx, "", "zones")
		if err != nil {
			t.Fatal(err)
		}
		mustApply(t, d, table, Change{Kind: Update, Key: cells("k", "2026-01-05 12:00:00"), Old: cells("v", "a", "at", nil), New: cells("v", "b", "at", "2026-01-05 13:00:00")})
		mustRun(t, d, "SET time_zone = '+00:00'")
		want(t, d, "SELECT * FROM zones ORDER BY k", "2026-01-05 07:00:00", "b", "2026-01-05 08:00:00", "2026-01-05 12:00:00", "a", "NULL")
		mustRun(t, d, "SET NAMES latin1")
		_, err = d.SessionTable(ctx, "", "zones")
		contains(t, err, "utf8mb4")
		mustRun(t, d, "SET NAMES utf8mb4")
	})

	t.Run("other database", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE here (k INT PRIMARY KEY)")
		mustRun(t, d, "CREATE TABLE edit_db2.here (k INT PRIMARY KEY)")
		mustRun(t, d, "USE edit_db2")
		for _, schema := range []string{"", "edit_db2"} {
			_, err := d.SessionTable(ctx, schema, "here")
			contains(t, err, "database")
		}
		table, err := d.SessionTable(ctx, "edit_db", "here")
		if err != nil {
			t.Fatal(err)
		}
		mustApply(t, d, table, Change{Kind: Insert, New: cells("k", 1)})
		want(t, d, "SELECT count(*) FROM edit_db.here", "1")
		mustRun(t, d, "DROP DATABASE edit_db2") // the session has no database now
		if _, err := d.SessionTable(ctx, "", "here"); err == nil {
			t.Error("no error")
		}
		mustRun(t, d, "USE edit_db")
	})

	t.Run("trigger", func(t *testing.T) {
		mustRun(t, d, "CREATE TABLE trig (k INT PRIMARY KEY, v VARCHAR(5))")
		mustRun(t, d, "INSERT INTO trig VALUES (1, 'a')")
		mustRun(t, d, "CREATE TRIGGER x BEFORE UPDATE ON trig FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'not today'")
		contains(t, d.Apply(ctx, tableOf(t, d, "trig"), []Change{{Kind: Insert, New: cells("k", 2)},
			{Kind: Update, Key: cells("k", 1), Old: cells("v", "a"), New: cells("v", "b")}}), "not today")
		want(t, d, "SELECT * FROM trig", "1", "a")
	})
}

// The next session cannot know which table a name meant.
func TestSessionTableOfLostSession(t *testing.T) {
	for _, name := range []string{"postgres", "mysql"} {
		t.Run(name, func(t *testing.T) {
			c := dockerConfig(t, name)
			c, p := throughProxy(t, c)
			d := open(t, c, testPassword)
			mustRun(t, d, "BEGIN")
			p.cut()
			_, err := d.SessionTable(context.Background(), "", "x")
			if !errors.Is(err, ErrSessionLost) || err.Error() != lostTx || d.TxOpen() {
				t.Errorf("got %v, open %v", err, d.TxOpen())
			}
			if _, err := d.SessionTable(context.Background(), "", "x"); err == nil {
				t.Error("a new session cannot know the table")
			}
		})
	}
}
