package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

const rolledBackText = "Cancelled. The open transaction is rolled back."

// cancelled runs the statements and cancels after the wait.
func cancelled(d *DB, wait time.Duration, sql ...string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(wait, cancel)
	var err error
	for _, s := range sql {
		if err = d.Run(ctx, stmt(s), 0).Err; err != nil {
			break
		}
	}
	return err
}

// The export has the stored text of the date columns.
func TestExportSQLiteDates(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	ctx := context.Background()
	mustRun(t, d, `CREATE TABLE d (id INTEGER, "a day" DATE, at DATETIME, ts TIMESTAMP)`)
	mustRun(t, d, `INSERT INTO d VALUES (1, '2024-01-02', '2024-01-02T03:04:05Z', X'00FF'), (2, NULL, 1704164645, '2024-1-5 7:00')`)
	// Duplicate names, the row order and a comment at the end.
	const query = "SELECT at, at, id AS \"x\"\"y\", \"a day\", ts, id + 1 FROM d ORDER BY id DESC -- the end"
	var b bytes.Buffer
	n, err := d.Export(ctx, &b, "csv", query)
	if err != nil {
		t.Fatal(err)
	}
	got, err := csv.NewReader(&b).ReadAll()
	want := [][]string{
		{"at", "at", `x"y`, "a day", "ts", "id + 1"},
		{"1704164645", "1704164645", "2", "", "2024-1-5 7:00", "3"},
		{"2024-01-02T03:04:05Z", "2024-01-02T03:04:05Z", "1", "2024-01-02", "0x00FF", "2"},
	}
	if err != nil || n != 2 || !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("%d rows, %q", n, got)
	}
	if r := mustRun(t, d, query); !r.AppDates {
		t.Error("a result with date columns")
	}
	if r := mustRun(t, d, "SELECT id FROM d"); r.AppDates {
		t.Error("a result without date columns")
	}
	table, err := d.Table(ctx, "", "d")
	if err != nil {
		t.Fatal(err)
	}
	if r := d.Browse(ctx, table, 0, 10); r.Err != nil || r.AppDates {
		t.Errorf("the table view has the stored text: %v", r.Err)
	}
}

// A cancel rolls back the transaction in SQLite.
func TestCancelRollsBack(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	mustRun(t, d, "CREATE TABLE slow_t (x)")
	mustRun(t, d, "BEGIN")
	err := cancelled(d, 200*time.Millisecond, testSQL["sqlite"].slowWrite)
	if err == nil || err.Error() != rolledBackText || !errors.Is(err, context.Canceled) ||
		!errors.Is(err, ErrCancelRolledBack) || d.TxOpen() {
		t.Errorf("got %v", err)
	}
}

// openSpy tells that a transaction is open after each statement.
type openSpy struct{ dialect }

func (openSpy) txUnsure(string, bool) bool { return true }
func (openSpy) txOpen(*sql.Conn) bool      { return true }

// In a transaction, a cancelled write is not saved.
func TestCancelInNewTransaction(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	mustRun(t, d, "CREATE TABLE slow_t (x)")
	d.dl = openSpy{d.dl}
	if err := cancelled(d, 200*time.Millisecond, testSQL["sqlite"].slowWrite); err != context.Canceled {
		t.Errorf("got %v", err)
	}
}

// A COMMIT can do work, and a cancel then ends the transaction.
func TestCancelledCommit(t *testing.T) {
	d := open(t, dockerConfig(t, "postgres"), testPassword)
	recreate(t, d, "commit_t", "x INTEGER")
	mustRun(t, d, "CREATE OR REPLACE FUNCTION commit_wait() RETURNS trigger LANGUAGE plpgsql AS "+
		"'BEGIN PERFORM pg_sleep(30); RETURN NULL; END'")
	mustRun(t, d, "CREATE CONSTRAINT TRIGGER wait_at_commit AFTER INSERT ON commit_t "+
		"DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION commit_wait()")
	defer mustRun(t, d, "DROP TABLE commit_t")
	mustRun(t, d, "BEGIN")
	mustRun(t, d, "INSERT INTO commit_t VALUES (1)")
	err := cancelled(d, 500*time.Millisecond, "COMMIT")
	if err == nil || err.Error() != changedText || d.TxOpen() {
		t.Errorf("got %v, open %v", err, d.TxOpen())
	}
}

// A statement with an implicit commit saves the statements before it.
func TestCancelAfterImplicitCommit(t *testing.T) {
	d := open(t, dockerConfig(t, "mysql"), testPassword)
	recreate(t, d, "implicit_t", "x INTEGER")
	mustRun(t, d, "DROP TABLE IF EXISTS implicit_made")
	mustRun(t, d, "BEGIN")
	mustRun(t, d, "INSERT INTO implicit_t VALUES (1)")
	err := cancelled(d, time.Second, "CREATE TABLE implicit_made AS SELECT 1 AS x FROM "+mysqlManyRows)
	if err == nil || err.Error() != changedText || !errors.Is(err, context.Canceled) || d.TxOpen() {
		t.Errorf("got %v, open %v", err, d.TxOpen())
	}
	if got := count(t, d, "implicit_t"); got != "1" {
		t.Errorf("%s rows: the test does not cover a commit", got)
	}
}

// A cancel that costs the session does not stop the statement.
func TestCancelCostsSession(t *testing.T) {
	slow := map[string]string{
		"postgres": "INSERT INTO cost_t SELECT 1 FROM (SELECT pg_sleep(2)) s",
		"mysql":    "INSERT INTO cost_t SELECT SLEEP(2)",
	}
	for driver, write := range slow {
		t.Run(driver, func(t *testing.T) {
			d := open(t, dockerConfig(t, driver), testPassword)
			recreate(t, d, "cost_t", "x INTEGER")
			defer func(old time.Duration) { cancelLimit = old }(cancelLimit)
			cancelLimit = time.Nanosecond
			err := cancelled(d, 500*time.Millisecond, write)
			if err == nil || err.Error() != changedText || !errors.Is(err, context.Canceled) {
				t.Errorf("write: %v", err)
			}
			if err := cancelled(d, 500*time.Millisecond, strings.Replace(testSQL[driver].slow, "60", "2", 1)); err != context.Canceled {
				t.Errorf("read: %v", err)
			}
			time.Sleep(3 * time.Second)
			t.Logf("rows after the cancel: %s", count(t, d, "cost_t"))
			mustRun(t, d, "DROP TABLE cost_t")
		})
	}
}
