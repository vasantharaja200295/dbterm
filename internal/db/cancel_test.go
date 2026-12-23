package db

import (
	"context"
	"errors"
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
