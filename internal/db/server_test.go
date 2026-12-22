package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"dbterm/internal/sqltext"
)

// testPassword is the password in compose.yaml.
const testPassword = "te st:/?#@%&=;"

// dockerConfig returns the database of compose.yaml. Without the switch, it
// skips the test.
func dockerConfig(t *testing.T, driver string) Config {
	t.Helper()
	if os.Getenv("DBTERM_TEST_DOCKER") != "1" {
		t.Skip("DBTERM_TEST_DOCKER is not 1")
	}
	port := map[string]int{"postgres": 55432, "mysql": 53306}[driver]
	return Config{Driver: driver, Host: "127.0.0.1", Port: port, User: "dbterm", Database: "dbterm"}
}

func TestPostgres(t *testing.T) {
	t.Parallel()
	c := dockerConfig(t, "postgres")
	testDriver(t, c, testPassword)
	testServer(t, c)
}

func TestMySQL(t *testing.T) {
	t.Parallel()
	c := dockerConfig(t, "mysql")
	testDriver(t, c, testPassword)
	testServer(t, c)
}

const (
	lostTx   = "Session restarted. Open transaction is lost."
	lostIdle = "Session restarted. Run the SQL again."
	lostRun  = " The statement may have changed data. Check it first."
)

func sessionID(t *testing.T, d *DB) string {
	t.Helper()
	q := "SELECT pg_backend_pid()"
	if d.Dialect() == sqltext.MySQL {
		q = "SELECT CONNECTION_ID()"
	}
	return mustRun(t, d, q).Rows[0][0].Text
}

// testServer runs the tests for a database with a server.
func testServer(t *testing.T, c Config) {
	ctx := context.Background()
	q := testSQL[c.Driver]
	d := open(t, c, testPassword)
	other := open(t, c, testPassword)
	kill := func(id string) {
		sql := "SELECT pg_terminate_backend(" + id + ")"
		if c.Driver == "mysql" {
			sql = "KILL " + id
		}
		if r := other.Run(ctx, stmt(sql), 0); r.Err != nil {
			t.Error(r.Err)
		}
		time.Sleep(50 * time.Millisecond) // the server ends the session after the reply
	}
	isLost := func(t *testing.T, err error, text string) {
		t.Helper()
		if !errors.Is(err, ErrSessionLost) || err.Error() != text {
			t.Fatalf("got %v, want %q", err, text)
		}
		if d.TxOpen() {
			t.Fatal("TxOpen after a lost session")
		}
	}

	t.Run("lost transaction", func(t *testing.T) {
		recreate(t, d, "lost_t", "x INTEGER")
		id := sessionID(t, d)
		mustRun(t, d, "BEGIN")
		mustRun(t, d, "INSERT INTO lost_t VALUES (1)")
		kill(id)
		if !d.TxOpen() {
			t.Fatal("the app cannot know the loss yet")
		}
		isLost(t, d.Run(ctx, stmt("INSERT INTO lost_t VALUES (2)"), 0).Err, lostTx)
		if got := count(t, other, "lost_t"); got != "0" {
			t.Fatalf("%s rows", got)
		}
		mustRun(t, d, "INSERT INTO lost_t VALUES (3)")
		if d.TxOpen() || count(t, other, "lost_t") != "1" || sessionID(t, d) == id {
			t.Fatal("the new session is not correct")
		}
	})

	t.Run("lost without a transaction", func(t *testing.T) {
		kill(sessionID(t, d))
		n := 0
		err := d.RunAll(ctx, []sqltext.Statement{
			stmt("INSERT INTO lost_t VALUES (4)"), stmt("INSERT INTO lost_t VALUES (5)"),
		}, 0, func(i int, r Result) {
			n++
			isLost(t, r.Err, lostIdle)
		})
		isLost(t, err, lostIdle)
		if got := count(t, d, "lost_t"); n != 1 || got != "1" {
			t.Fatalf("%d results, %s rows", n, got)
		}
	})

	t.Run("lost during a run", func(t *testing.T) {
		for _, tx := range []bool{false, true} {
			id, want := sessionID(t, d), lostIdle+lostRun
			if tx {
				mustRun(t, d, "BEGIN")
				want = lostTx + lostRun
			}
			go func() { time.Sleep(200 * time.Millisecond); kill(id) }()
			err := d.Run(ctx, stmt(q.slowWrite), 0).Err
			if !errors.Is(err, ErrSessionLost) || !strings.HasPrefix(err.Error(), want) || d.TxOpen() {
				t.Fatalf("got %v, want %q", err, want)
			}
			mustRun(t, d, "SELECT 1")
		}
	})

	t.Run("new session is read-only", func(t *testing.T) {
		c := c
		c.ReadOnly = true
		ro := open(t, c, testPassword)
		kill(sessionID(t, ro))
		if err := ro.Run(ctx, stmt("SELECT 1"), 0).Err; !errors.Is(err, ErrSessionLost) {
			t.Fatal(err)
		}
		if err := ro.Run(ctx, stmt("INSERT INTO lost_t VALUES (9)"), 0).Err; err == nil || !strings.Contains(err.Error(), q.readOnly) {
			t.Fatal(err)
		}
		// The new session has the correct id for a cancel.
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		id := sessionID(t, ro)
		if err := ro.Run(short, stmt(q.slow), 0).Err; !errors.Is(err, context.DeadlineExceeded) || sessionID(t, ro) != id {
			t.Fatal(err)
		}
	})

	t.Run("cancel keeps the session", func(t *testing.T) {
		id := sessionID(t, d)
		mustRun(t, d, "CREATE TEMPORARY TABLE keep_t (x INTEGER)")
		mustRun(t, d, "BEGIN")
		mustRun(t, d, "INSERT INTO keep_t VALUES (1)")
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if err := d.Run(short, stmt(q.slow), 0).Err; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if !d.TxOpen() || !q.inTx(d) {
			t.Fatal("the cancel ended the transaction")
		}
		mustRun(t, d, "ROLLBACK")
		// A context that ended before the run sends nothing.
		ended, stop := context.WithCancel(ctx)
		stop()
		if err := d.Run(ended, stmt("CREATE TABLE never_t (x INTEGER)"), 0).Err; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if d.Run(ctx, stmt("SELECT * FROM never_t"), 0).Err == nil {
			t.Fatal("the statement ran")
		}
		if sessionID(t, d) != id {
			t.Fatal("a new session")
		}
	})

	t.Run("late cancel", func(t *testing.T) {
		id := sessionID(t, d)
		nap := "SELECT pg_sleep(0.005)"
		if c.Driver == "mysql" {
			nap = "SELECT SLEEP(0.005)"
		}
		cancelled := 0
		for i := range 150 {
			run, cancel := context.WithCancel(ctx)
			// The cancel comes before, during and after the statement.
			time.AfterFunc(time.Duration(i%50)*200*time.Microsecond, cancel)
			if err := d.Run(run, stmt(nap), 0).Err; errors.Is(err, context.Canceled) {
				cancelled++
			} else if err != nil {
				t.Fatal(i, err)
			}
			// SLEEP gives 1 if a KILL QUERY reaches it.
			next := "SELECT 0 FROM pg_sleep(0.002)"
			if c.Driver == "mysql" {
				next = "SELECT SLEEP(0.002)"
			}
			if r := d.Run(ctx, stmt(next), 0); r.Err != nil || r.Rows[0][0].Text != "0" {
				t.Fatalf("round %d: %+v", i, r)
			}
			cancel()
		}
		if cancelled == 0 || cancelled == 150 {
			t.Errorf("%d cancelled runs: the test does not cover the limit", cancelled)
		}
		if sessionID(t, d) != id {
			t.Error("a cancel cost the session")
		}
	})

	t.Run("early cancel", func(t *testing.T) {
		// The server ignores a cancel that comes before the statement.
		id := sessionID(t, d)
		for i := range 40 {
			run, cancel := context.WithCancel(ctx)
			time.AfterFunc(time.Duration(i)*50*time.Microsecond, cancel)
			start := time.Now()
			if err := d.Run(run, stmt(q.slow), 0).Err; !errors.Is(err, context.Canceled) || time.Since(start) > 3*time.Second {
				t.Fatalf("round %d: %v after %v", i, err, time.Since(start))
			}
		}
		if sessionID(t, d) != id {
			t.Error("a cancel cost the session")
		}
	})

	t.Run("limit keeps the session", func(t *testing.T) {
		id := sessionID(t, d)
		many := "SELECT a.x FROM many a, many b, many c"
		start := time.Now()
		if r := d.Run(ctx, stmt(many), 10); r.Err != nil || len(r.Rows) != 10 || !r.More || time.Since(start) > 5*time.Second {
			t.Fatalf("%d rows, %v after %v", len(r.Rows), r.Err, time.Since(start))
		}
		if sessionID(t, d) != id {
			t.Error("the limit cost the session")
		}
	})

	t.Run("client data", func(t *testing.T) {
		sql := "COPY lost_t FROM STDIN"
		if c.Driver == "mysql" {
			sql = "LOAD DATA LOCAL INFILE 'x.csv' INTO TABLE lost_t"
		}
		id := sessionID(t, d)
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx, stmt(sql), 0).Err }()
		select {
		case err := <-done:
			if err == nil || errors.Is(err, ErrSessionLost) || sessionID(t, d) != id {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the statement waits")
		}
	})

	if c.Driver == "postgres" {
		mustRun(t, d, "COPY lost_t TO STDOUT") // it must not wait
	}

	t.Run("WITH that writes", func(t *testing.T) {
		recreate(t, d, "w", "x INTEGER")
		mustRun(t, d, "INSERT INTO w VALUES (1), (2)")
		if r := mustRun(t, d, "WITH a AS (SELECT 1 AS n) DELETE FROM w WHERE x IN (SELECT n FROM a)"); r.Affected != 1 || r.HasRows {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("no primary key", func(t *testing.T) {
		recreate(t, d, "no_key", "x INTEGER, rowid INTEGER")
		mustRun(t, d, "INSERT INTO no_key VALUES (1, 2)")
		for _, x := range tablesOf(t, d) {
			if x.Name == "no_key" {
				table, err := d.Table(ctx, x.Schema, x.Name)
				if err != nil {
					t.Fatal(err)
				}
				if r := d.Browse(ctx, table, 0, 10); r.Err != nil || len(r.Rows) != 1 || strings.Contains(r.SQL, "ORDER") {
					t.Fatalf("got %+v", r)
				}
				return
			}
		}
		t.Fatal("no table")
	})

	t.Run("password", func(t *testing.T) {
		for _, wrong := range []string{"wrong-secret", `a'b\c"d e%41@/?`, testPassword + "x"} {
			for _, tls := range []string{"", "disable", "prefer"} {
				c := c
				c.TLS = tls
				d, err := Open(ctx, c, wrong)
				if err == nil {
					d.Close()
					t.Fatal("no error")
				}
				if strings.Contains(err.Error(), wrong) || strings.Contains(fmt.Sprintf("%q", err), wrong) {
					t.Errorf("the error contains the password: %v", err)
				}
			}
		}
	})

	t.Run("server stops", func(t *testing.T) {
		// The pool does not give a dead connection to a schema read.
		d := open(t, c, testPassword)
		tablesOf(t, d)
		var id string
		err := d.pool.QueryRowContext(ctx, map[string]string{"postgres": "SELECT pg_backend_pid()",
			"mysql": "SELECT CONNECTION_ID()"}[c.Driver]).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		kill(id)
		tablesOf(t, d)
	})
}

func tablesOf(t *testing.T, d *DB) []Table {
	t.Helper()
	tables, err := d.Tables(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return tables
}

// These tests do not need a server.

func TestServerSettings(t *testing.T) {
	for _, name := range []string{"postgres", "mysql"} {
		good := Config{Driver: name, Host: "h.invalid", User: "u", Database: "d"}
		for want, change := range map[string]func(*Config){
			"Set a database name for this connection": func(c *Config) { c.Database = "" },
			"Set a user name for this connection":     func(c *Config) { c.User = "" },
			`"verify"`:                                func(c *Config) { c.TLS = "verify" },
			"port":                                    func(c *Config) { c.Port = 70000 },
		} {
			c := good
			change(&c)
			d, err := Open(context.Background(), c, "secret")
			if err == nil {
				d.Close()
			}
			if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
				t.Errorf("%s: got %v, want %q", name, err, want)
			}
		}
	}
}

// A server that accepts the connection and never answers.
func TestConnectLimit(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if connectLimit != 10*time.Second {
		t.Errorf("limit %v", connectLimit)
	}
	defer func(old time.Duration) { connectLimit = old }(connectLimit)
	for _, name := range []string{"postgres", "mysql"} {
		c := Config{Driver: name, Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, User: "u", Database: "d"}
		connectLimit = 200 * time.Millisecond
		start := time.Now()
		if _, err := Open(context.Background(), c, ""); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Errorf("%s: %v after %v", name, err, time.Since(start))
		}
		connectLimit = time.Minute
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		start = time.Now()
		if _, err := Open(ctx, c, ""); err == nil || time.Since(start) > 3*time.Second {
			t.Errorf("%s: %v after %v", name, err, time.Since(start))
		}
	}
}

// A statement that ends while the cancel request fails costs the session: the
// request can still reach the server.
func TestFailedCancel(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	ctx, cancel := context.WithCancel(context.Background())
	sending := make(chan struct{})
	query, _, done := serverCancel(ctx, d.conn, func(context.Context) error {
		close(sending)
		return errors.New("no route")
	})
	cancel()
	<-sending
	<-query.Done()
	done()
	if err := d.conn.Raw(func(any) error { return nil }); err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("the session is still open: %v", err)
	}
}

// A server ignores a request that comes before the statement.
func TestCancelRepeats(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	ctx, cancel := context.WithCancel(context.Background())
	n, stopped := 0, make(chan struct{})
	query, _, done := serverCancel(ctx, d.conn, func(context.Context) error {
		if n++; n == 2 {
			close(stopped)
		}
		return nil
	})
	cancel()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("only one request")
	}
	if query.Err() != nil {
		t.Error("the context of the query ended")
	}
	done()
	if err := d.conn.Raw(func(any) error { return nil }); err != nil {
		t.Error("the session is closed:", err)
	}
}
