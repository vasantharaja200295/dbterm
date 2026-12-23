package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"dbterm/internal/sqltext"
)

const changedText = "Cancelled. The statement may have changed data. Check it first."

// testCancelText checks the text of a cancel of a statement that can write.
func testCancelText(t *testing.T, d *DB, q driverSQL) {
	recreate(t, d, "slow_t", "x INTEGER")
	run := func(sql string) error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(200*time.Millisecond, cancel)
		err := d.Run(ctx, stmt(sql), 0).Err
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: %v", sql, err)
		}
		return err
	}
	if err := run(q.slowWrite); err.Error() != changedText || !errors.Is(err, ErrMayHaveChanged) {
		t.Errorf("write: %v", err)
	}
	if err := run(q.slow); err != context.Canceled {
		t.Errorf("read: %v", err)
	}
	mustRun(t, d, "BEGIN")
	if err := run(q.slowWrite); err != context.Canceled && !(d.Dialect() == sqltext.SQLite && err.Error() == rolledBackText) {
		t.Errorf("in a transaction: %v", err)
	}
	if d.TxOpen() { // SQLite rolls back by itself
		mustRun(t, d, "ROLLBACK")
	}
	// The app does not send a statement after a cancel.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.Run(cancelled, stmt("INSERT INTO slow_t VALUES (1)"), 0).Err; err != context.Canceled {
		t.Errorf("not sent: %v", err)
	}
}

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

// goneSpy tells that the server closed the session.
type goneSpy struct{ dialect }

func (goneSpy) lost(context.Context, *sql.Conn) bool { return true }

// A statement that the app did not send cannot change data.
func TestCancelNotSentLost(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	mustRun(t, d, "CREATE TABLE t (x)")
	d.dl = goneSpy{d.dl}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.Run(ctx, stmt("INSERT INTO t VALUES (1)"), 0).Err; err != context.Canceled {
		t.Errorf("got %v", err)
	}
}
