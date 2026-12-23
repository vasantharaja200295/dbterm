package db

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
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
	testEditServer(t, c)
}

func TestMySQL(t *testing.T) {
	t.Parallel()
	c := dockerConfig(t, "mysql")
	testDriver(t, c, testPassword)
	testServer(t, c)
	testEditServer(t, c)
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

	const cancelledTx = "Cancelled. Session restarted. Open transaction is lost."

	t.Run("failed cancel request", func(t *testing.T) {
		for _, tx := range []bool{true, false} {
			c, p := throughProxy(t, c)
			d := open(t, c, testPassword)
			if tx {
				mustRun(t, d, "BEGIN")
			}
			run, cancel := context.WithCancel(ctx)
			p.Close() // no new connections
			time.AfterFunc(100*time.Millisecond, cancel)
			err := d.Run(run, stmt(q.slow), 0).Err
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrSessionLost) != tx || tx && err.Error() != cancelledTx || d.TxOpen() {
				t.Errorf("transaction %v: got %v, open %v", tx, err, d.TxOpen())
			}
		}
	})

	t.Run("dead network", func(t *testing.T) {
		for _, tx := range []bool{true, false} {
			c, p := throughProxy(t, c)
			d := open(t, c, testPassword)
			if tx {
				mustRun(t, d, "BEGIN")
			}
			p.dead.Store(true)
			run, cancel := context.WithCancel(ctx)
			time.AfterFunc(100*time.Millisecond, cancel)
			start := time.Now()
			err := d.Run(run, stmt("SELECT 1"), 0).Err
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrSessionLost) != tx || tx && err.Error() != cancelledTx || d.TxOpen() {
				t.Errorf("transaction %v: got %v, open %v", tx, err, d.TxOpen())
			}
			if time.Since(start) > 2*time.Second {
				t.Errorf("the cancel took %v", time.Since(start))
			}
		}
		c, p := throughProxy(t, c)

		// The COMMIT was correct before the loss, so no transaction is lost.
		d := open(t, c, testPassword)
		mustRun(t, d, "BEGIN")
		d.dl = &spyDialect{dialect: d.dl, costs: true, end: func() { p.dead.Store(true) }}
		start := time.Now()
		if r := d.Run(ctx, stmt("COMMIT"), 0); r.Err != nil || d.TxOpen() || time.Since(start) > 2*time.Second {
			t.Errorf("COMMIT: %v, open %v after %v", r.Err, d.TxOpen(), time.Since(start))
		}

		p.dead.Store(false)
		d = open(t, c, testPassword)
		p.dead.Store(true)
		done := make(chan Result)
		go func() { done <- d.Run(ctx, stmt("SELECT 1"), 0) }()
		time.Sleep(100 * time.Millisecond)
		start = time.Now()
		d.Close()
		if r := <-done; r.Err == nil || time.Since(start) > 2*time.Second {
			t.Errorf("Close: %v after %v", r.Err, time.Since(start))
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

	t.Run("limit with server functions", func(t *testing.T) {
		id := sessionID(t, d)
		start := time.Now()
		r := d.Run(ctx, stmt("SELECT a.x, lower('A'), now(), (SELECT count(*) FROM many) FROM many a, many b, many c"), 10)
		if r.Err != nil || len(r.Rows) != 10 || !r.More || time.Since(start) > 2*time.Second || sessionID(t, d) != id {
			t.Fatalf("%d rows, %v after %v", len(r.Rows), r.Err, time.Since(start))
		}
	})

	t.Run("limit with a full pool", func(t *testing.T) {
		const endless = "SELECT a.x FROM many a, many b, many c"
		fill := func(d *DB) {
			for range maxConns - 1 {
				conn, err := d.pool.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
			}
		}
		recreate(t, other, "full_w", "x INTEGER")
		if c.Driver == "mysql" {
			root := rootDB(t)
			mustRun(t, root, "DROP FUNCTION IF EXISTS full_f")
			mustRun(t, root, "CREATE FUNCTION full_f(i INT) RETURNS INT DETERMINISTIC BEGIN INSERT INTO full_w VALUES (i); RETURN SLEEP(0.002); END")
		} else {
			mustRun(t, other, "DROP FUNCTION IF EXISTS full_f")
			mustRun(t, other, "CREATE FUNCTION full_f(int) RETURNS int LANGUAGE sql AS 'INSERT INTO full_w VALUES ($1); SELECT 1 FROM pg_sleep(0.002)'")
		}
		d := open(t, c, testPassword)
		id := sessionID(t, d)
		fill(d)
		// The question gets no connection, so the app reads all rows. A cancel
		// would undo the writes of the function. The function is slow, so that
		// the query is not complete when the question ends. The rows are wide,
		// so that the server sends them immediately.
		start := time.Now()
		r := d.Run(ctx, stmt("SELECT full_f(x), repeat('x', 5000) FROM many"), 10)
		if took := time.Since(start); r.Err != nil || !r.More || took < time.Second || took > 10*time.Second {
			t.Errorf("%v after %v", r.Err, took)
		}
		if got := count(t, other, "full_w"); got != "1499" {
			t.Errorf("%s rows written", got)
		}
		run, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		start = time.Now()
		if err := d.Run(run, stmt(endless), 10).Err; !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 1500*time.Millisecond {
			t.Errorf("cancel: %v after %v", err, time.Since(start))
		}
		if sessionID(t, d) != id {
			t.Error("a new session")
		}
		done := make(chan Result)
		go func() { done <- d.Run(ctx, stmt(endless), 10) }()
		time.Sleep(500 * time.Millisecond)
		start = time.Now()
		d.Close()
		if r := <-done; r.Err == nil || time.Since(start) > time.Second {
			t.Errorf("Close: %v after %v", r.Err, time.Since(start))
		}
	})

	t.Run("lost during a COMMIT", func(t *testing.T) {
		const commit = "Session restarted. The COMMIT may have worked. Check the data first."
		for _, canceled := range []bool{true, false} {
			recreate(t, other, "sure_t", "x INTEGER")
			c, p := throughProxy(t, c)
			d := open(t, c, testPassword)
			mustRun(t, d, "BEGIN")
			mustRun(t, d, "INSERT INTO sure_t VALUES (1)")
			run, cancel := context.WithCancel(ctx)
			defer cancel()
			err := d.RunAll(run, []sqltext.Statement{stmt("SELECT 1"), stmt("COMMIT")}, 0, func(i int, _ Result) {
				if i > 0 {
					return
				}
				// The COMMIT arrives, the answer does not. PostgreSQL first
				// confirms the text of the statement.
				p.answers.Store(map[string]int64{"postgres": 1}[c.Driver])
				p.Close()
				if canceled {
					time.AfterFunc(200*time.Millisecond, cancel)
				} else {
					time.AfterFunc(200*time.Millisecond, p.cut)
				}
			})
			want := commit
			if canceled {
				want = "Cancelled. " + commit
			}
			if !errors.Is(err, ErrSessionLost) || !strings.HasPrefix(err.Error(), want) || errors.Is(err, context.Canceled) != canceled || d.TxOpen() {
				t.Errorf("got %v, want %q", err, want)
			}
			if got := count(t, other, "sure_t"); got != "1" {
				t.Errorf("%s rows: the test does not cover a saved COMMIT", got)
			}
		}
		// A COMMIT that the app did not send did not work.
		mustRun(t, d, "BEGIN")
		kill(sessionID(t, d))
		isLost(t, d.Run(ctx, stmt("COMMIT"), 0).Err, lostTx)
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
		for sql, want := range map[string]string{"COPY lost_t TO STDOUT": "does not show", "COPY lost_t FROM STDOUT": "cannot send"} {
			id := sessionID(t, d)
			short, cancel := context.WithTimeout(ctx, 3*time.Second)
			if err := d.Run(short, stmt(sql), 0).Err; err == nil || !strings.Contains(err.Error(), want) || sessionID(t, d) != id {
				t.Errorf("%s: %v", sql, err)
			}
			cancel()
		}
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

// proxy is a network between the app and the server.
type proxy struct {
	net.Listener
	dead atomic.Bool // the data does not arrive
	// answers is the number of packets of the server that still arrive.
	answers atomic.Int64
	mu      sync.Mutex
	open    []net.Conn
}

// cut closes all connections.
func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.open {
		c.Close()
	}
}

func throughProxy(t *testing.T, c Config) (Config, *proxy) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{Listener: l}
	p.answers.Store(1 << 40)
	t.Cleanup(func() { l.Close() })
	server := net.JoinHostPort(c.Host, fmt.Sprint(c.Port))
	move := func(to, from net.Conn, server bool) {
		defer to.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := from.Read(buf)
			if err != nil {
				return
			}
			if !p.dead.Load() && !(server && p.answers.Add(-1) < 0) {
				to.Write(buf[:n])
			}
		}
	}
	go func() {
		for {
			app, err := l.Accept()
			if err != nil {
				return
			}
			db, err := net.Dial("tcp", server)
			if err != nil {
				app.Close()
				continue
			}
			p.mu.Lock()
			p.open = append(p.open, app, db)
			p.mu.Unlock()
			go move(db, app, false)
			go move(app, db, true)
		}
	}()
	c.Port = l.Addr().(*net.TCPAddr).Port
	return c, p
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
	ctx, cancel := context.WithCancel(context.Background())
	sending := make(chan struct{})
	query, _, done := serverCancel(ctx, func(context.Context) error {
		close(sending)
		return errors.New("no route")
	})
	cancel()
	<-sending
	<-query.Done()
	if !done() {
		t.Fatal("done does not report the lost session")
	}
}

// A server ignores a request that comes before the statement.
func TestCancelRepeats(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	n, stopped := 0, make(chan struct{})
	query, _, done := serverCancel(ctx, func(context.Context) error {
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
	if done() {
		t.Error("the session is lost")
	}
}

// The server confirms each request, but the statement does not stop.
func TestCancelLimit(t *testing.T) {
	if cancelLimit != 5*time.Second {
		t.Errorf("limit %v", cancelLimit)
	}
	defer func(old time.Duration) { cancelLimit = old }(cancelLimit)
	cancelLimit = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	query, _, done := serverCancel(ctx, func(context.Context) error { return nil })
	cancel()
	start := time.Now()
	select {
	case <-query.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the statement still runs")
	}
	if time.Since(start) < 200*time.Millisecond || !done() {
		t.Errorf("ended after %v", time.Since(start))
	}
}

// A late cancel can cost the session after a statement that ended correctly.
func TestLostAfterSuccess(t *testing.T) {
	ctx := context.Background()
	start := func(sql ...string) (*DB, *spyDialect) {
		d := open(t, sqliteFile(t, "a.db"), "")
		mustRun(t, d, "CREATE TABLE t (x)")
		for _, s := range sql {
			mustRun(t, d, s)
		}
		spy := &spyDialect{dialect: d.dl, costs: true}
		d.dl = spy
		return d, spy
	}
	check := func(d *DB, spy *spyDialect, err error, text string, canceled bool) {
		t.Helper()
		if !errors.Is(err, ErrSessionLost) || err.Error() != text || errors.Is(err, context.Canceled) != canceled || d.TxOpen() {
			t.Fatalf("got %v, want %q, open %v", err, text, d.TxOpen())
		}
		spy.costs = false
		mustRun(t, d, "SELECT 1")
		if got := count(t, d, "t"); got != "0" {
			t.Fatalf("%s rows", got)
		}
	}
	for _, first := range []string{"INSERT INTO t VALUES (1)", "BEGIN"} {
		var d *DB
		var spy *spyDialect
		if first == "BEGIN" {
			d, spy = start()
		} else {
			d, spy = start("BEGIN")
		}
		run, cancel := context.WithCancel(ctx)
		spy.end = cancel // after the statement
		r := d.Run(run, stmt(first), 0)
		spy.end = nil
		check(d, spy, r.Err, "Cancelled. Session restarted. Open transaction is lost.", true)
	}
	d, spy := start("BEGIN")
	check(d, spy, d.Run(ctx, stmt("INSERT INTO t VALUES (1)"), 0).Err, lostTx, false)

	// The COMMIT was correct, so no transaction is lost. The next run tells
	// about the new session.
	for _, script := range []bool{false, true} {
		d, spy = start("BEGIN", "INSERT INTO t VALUES (1)")
		if !script {
			if r := d.Run(ctx, stmt("COMMIT"), 0); r.Err != nil || d.TxOpen() {
				t.Fatalf("got %v, open %v", r.Err, d.TxOpen())
			}
			spy.costs = false
		}
		ss := []sqltext.Statement{stmt("COMMIT"), stmt("INSERT INTO t VALUES (2)")}
		if !script {
			ss = ss[1:]
		}
		if err := d.RunAll(ctx, ss, 0, func(int, Result) {}); !errors.Is(err, ErrSessionLost) || err.Error() != lostIdle {
			t.Fatalf("got %v", err)
		}
		spy.costs = false
		if got := count(t, d, "t"); got != "1" {
			t.Fatalf("%s rows", got)
		}
	}
}

// runScript runs the statements as one script and returns the texts of the
// rows of the last one that ran.
func runScript(d *DB, sql ...string) (last []string, err error) {
	var ss []sqltext.Statement
	for _, s := range sql {
		ss = append(ss, stmt(s))
	}
	err = d.RunAll(context.Background(), ss, 0, func(_ int, r Result) { last = rowText(r) })
	return last, err
}

// The app tells if the session uses a different search path than at its start.
func TestPostgresMoved(t *testing.T) {
	t.Parallel()
	c := dockerConfig(t, "postgres")
	d, other := open(t, c, testPassword), open(t, c, testPassword)
	mustRun(t, other, "DROP SCHEMA IF EXISTS moved_s CASCADE")
	mustRun(t, other, "CREATE SCHEMA moved_s")
	mustRun(t, other, "CREATE PROCEDURE moved_s.moves() LANGUAGE plpgsql AS $$ BEGIN SET search_path = moved_s; END $$")
	const start = `"$user", public`
	for _, c := range []struct{ sql, want string }{
		{"SELECT 1", ""},
		{"SET search_path = moved_s, public", "moved_s, public"},
		{"SELECT 1", "moved_s, public"},
		{"SET search_path = " + start, ""}, // the same value as at the start
		{"SET search_path = moved_s", "moved_s"},
		{"RESET search_path", ""},
		{"DO $$ BEGIN SET search_path = moved_s; END $$", "moved_s"},
		{"DISCARD ALL", ""},
		{"SELECT set_config('search_path', '', false)", "(none)"},
		{"RESET ALL", ""},
		{"CALL moved_s.moves()", "moved_s"},
		{"RESET search_path", ""},
		{"PREPARE p AS SELECT set_config('search_path', 'moved_s', false)", ""},
		{"EXECUTE p", "moved_s"},
		{"RESET search_path", ""},
		// The end of a transaction can put the old value back.
		{"BEGIN", ""},
		{"SET LOCAL search_path = moved_s", "moved_s"},
		{"COMMIT", ""},
		{"BEGIN", ""},
		{"SET search_path = moved_s", "moved_s"},
		{"SAVEPOINT a", "moved_s"},
		{"SET search_path = public", "public"},
		{"ROLLBACK TO a", "moved_s"},
		{"SELECT 1/0", "moved_s"},
		{"SET search_path = public", "moved_s"}, // the transaction failed before
		{"ROLLBACK", ""},
	} {
		d.Run(context.Background(), stmt(c.sql), 0)
		if got := d.Moved(); got != c.want {
			t.Errorf("%s: %q, want %q", c.sql, got, c.want)
		}
	}

	// The question must not change an open or failed transaction. A query
	// before SET TRANSACTION would be an error.
	mustRun(t, d, "BEGIN")
	mustRun(t, d, "SET LOCAL search_path = moved_s")
	mustRun(t, d, "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE")
	if d.Run(context.Background(), stmt("SELECT 1/0"), 0).Err == nil || !d.TxOpen() {
		t.Error("the transaction is not open")
	}
	d.Run(context.Background(), stmt("SET search_path = moved_s"), 0)
	if !d.TxOpen() {
		t.Error("the question ended the transaction")
	}
	mustRun(t, d, "ROLLBACK")

	// An error ends the script after the change.
	if _, err := runScript(d, "SET search_path = moved_s", "SELECT * FROM gone"); err == nil || d.Moved() != "moved_s" {
		t.Error(err, d.Moved())
	}
	// A new session starts again.
	mustRun(t, other, "SELECT pg_terminate_backend("+sessionID(t, d)+")")
	time.Sleep(50 * time.Millisecond)
	if err := d.Run(context.Background(), stmt("SELECT 1"), 0).Err; !errors.Is(err, ErrSessionLost) || d.Moved() != "" {
		t.Error(err, d.Moved())
	}
	mustRun(t, d, "SET search_path = moved_s")
	if d.Moved() != "moved_s" {
		t.Error("the new session shows no change")
	}

	// The start is the value of the role or the database, not of the server.
	mustRun(t, other, "DROP ROLE IF EXISTS moved_role")
	mustRun(t, other, "CREATE ROLE moved_role LOGIN PASSWORD 'x'")
	mustRun(t, other, "ALTER ROLE moved_role SET search_path = moved_s")
	c.User = "moved_role"
	e := open(t, c, "x")
	mustRun(t, e, "COMMIT")
	if e.Moved() != "" {
		t.Error(e.Moved())
	}
	mustRun(t, e, "SET search_path = public")
	if e.Moved() != "public" {
		t.Error(e.Moved())
	}
}

func TestMySQLMoved(t *testing.T) {
	t.Parallel()
	c := dockerConfig(t, "mysql")
	c.User = "root"
	d, other := open(t, c, testPassword), open(t, c, testPassword)
	for _, name := range []string{"moved_a", "moved_é"} {
		mustRun(t, other, "DROP DATABASE IF EXISTS "+name)
		mustRun(t, other, "CREATE DATABASE "+name)
	}
	mustRun(t, other, "CREATE TABLE moved_a.t (x INT PRIMARY KEY)")
	mustRun(t, other, "CREATE PROCEDURE moved_a.warns() SIGNAL SQLSTATE '01000' SET MESSAGE_TEXT = 'careful'")
	for _, c := range []struct{ sql, want string }{
		{"SELECT 1", ""},
		{"USE moved_a", "moved_a"},
		{"SELECT 1", "moved_a"},
		{"USE gone", "moved_a"},
		{"SET character_set_results = latin1", "moved_a"},
		{"USE moved_é", "moved_é"},
		{"SET character_set_results = utf8mb4", "moved_é"},
		{"USE dbterm", ""},
		{"/*!40000 USE moved_é */", "moved_é"},
		{"DROP DATABASE moved_é", "(none)"},
		{"USE moved_a", "moved_a"},
		{"BEGIN", "moved_a"},
		{"USE dbterm", ""},
		{"USE moved_a", "moved_a"},
		{"ROLLBACK", "moved_a"},
	} {
		d.Run(context.Background(), stmt(c.sql), 0)
		if got := d.Moved(); got != c.want {
			t.Errorf("%s: %q, want %q", c.sql, got, c.want)
		}
	}

	// An open transaction stays, with its changes.
	mustRun(t, d, "BEGIN")
	mustRun(t, d, "INSERT INTO t VALUES (1)")
	mustRun(t, d, "USE dbterm")
	if !d.TxOpen() || !testSQL["mysql"].inTx(d) {
		t.Error("the question ended the transaction")
	}
	mustRun(t, d, "ROLLBACK")
	if got := count(t, d, "moved_a.t"); got != "0" {
		t.Error(got, "rows")
	}
	// This setting is only for the next transaction.
	mustRun(t, d, "SET TRANSACTION READ ONLY")
	mustRun(t, d, "START TRANSACTION")
	if err := d.Run(context.Background(), stmt("INSERT INTO moved_a.t VALUES (1)"), 0).Err; err == nil || !strings.Contains(err.Error(), "READ ONLY") {
		t.Error("the question used the setting:", err)
	}
	mustRun(t, d, "ROLLBACK")

	// The next statement of a script reads the diagnostics.
	if got, err := runScript(d, "USE moved_a", "CALL warns()", "SHOW WARNINGS"); err != nil || len(got) != 3 || got[2] != "careful" {
		t.Error(got, err)
	}
	if got, err := runScript(d, "INSERT INTO t VALUES (1), (2)", "SELECT SQL_CALC_FOUND_ROWS * FROM t LIMIT 1", "SET @a = 1", "SELECT FOUND_ROWS()"); err != nil || got[0] != "2" {
		t.Error(got, err)
	}
	if got, err := runScript(d, "USE dbterm", "SELECT ROW_COUNT()"); err != nil || got[0] != "0" || d.Moved() != "" {
		t.Error(got, err, d.Moved())
	}
	if _, err := runScript(d, "USE moved_a", "SHOW WARNINGS", "SELECT * FROM gone"); err == nil || d.Moved() != "moved_a" {
		t.Error(err, d.Moved())
	}

	mustRun(t, other, "KILL "+sessionID(t, d))
	time.Sleep(50 * time.Millisecond)
	if err := d.Run(context.Background(), stmt("SELECT 1"), 0).Err; !errors.Is(err, ErrSessionLost) || d.Moved() != "" {
		t.Error(err, d.Moved())
	}
	if got := mustRun(t, d, "SELECT DATABASE()"); got.Rows[0][0].Text != "dbterm" || d.Moved() != "" {
		t.Error(got.Rows, d.Moved())
	}
}
