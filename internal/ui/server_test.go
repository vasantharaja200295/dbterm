package ui

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
)

// This test uses the PostgreSQL server of compose.yaml.
func TestPostgresApp(t *testing.T) {
	if os.Getenv("DBTERM_TEST_DOCKER") != "1" {
		t.Skip("DBTERM_TEST_DOCKER is not 1")
	}
	ctx := context.Background()
	open := func(database string, port int) *db.DB {
		t.Helper()
		d, err := db.Open(ctx, db.Config{Driver: "postgres", Host: "127.0.0.1", Port: port, User: "dbterm", Database: database}, "te st:/?#@%&=;")
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	admin := open("dbterm", 55432)
	defer admin.Close()
	exec := func(sql string) {
		t.Helper()
		if r := admin.Run(ctx, sqltext.Statement{Text: sql}, 0); r.Err != nil {
			t.Fatal(r.Err)
		}
	}
	exec("DROP DATABASE IF EXISTS ui_test WITH (FORCE)")
	exec("CREATE DATABASE ui_test")

	// The test can refuse the connection for a cancel.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			app, err := l.Accept()
			if err != nil {
				return
			}
			if server, err := net.Dial("tcp", "127.0.0.1:55432"); err == nil {
				go func() { io.Copy(server, app); server.Close() }()
				go func() { io.Copy(app, server); app.Close() }()
			}
		}
	}()

	root := t.TempDir()
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), `default = "shop"
[[connection]]
name = "shop"
driver = "postgres"
host = "127.0.0.1"
port = 55432
user = "dbterm"
database = "ui_test"
`)
	write(t, filepath.Join(root, "q.sql"), "")
	a := start(t, load(t, root), filepath.Join(root, "q.sql"), "")
	// The app has no password yet, so the test opens the connection.
	a.conn("shop")
	_, cmd := a.Update(connMsg{name: "shop", req: a.conns["shop"].req, db: open("ui_test", l.Addr().(*net.TCPAddr).Port)})
	settle(a, cmd)
	shows(t, a, "shop (postgres)", "No tables")

	run := func(sql string) {
		a.tab().SetText(sql)
		send(a, "alt+3", "f5")
	}
	run("SELECT 40 + 2 AS answer, '2026-01-05'::date AS day")
	shows(t, a, "answer", "42", "2026-01-05", "1/1  1 row")

	run("BEGIN")
	shows(t, a, "TX open")
	a.tab().SetText("SELECT pg_sleep(60)")
	_, cmd = a.Update(keyMsg("f5"))
	c := background(cmd)
	time.Sleep(200 * time.Millisecond)
	shows(t, a, "running")
	start := time.Now()
	send(a, "alt+x")
	finish(t, a, c)
	if time.Since(start) > 3*time.Second {
		t.Errorf("the cancel took %v", time.Since(start))
	}
	shows(t, a, "Cancelled", "TX open") // the failed transaction needs a ROLLBACK
	run("ROLLBACK")
	hides(t, a, "TX open")

	run("CREATE TABLE made_here (id int PRIMARY KEY, name text)")
	shows(t, a, "public", "made_here", "Done")
	run("INSERT INTO made_here VALUES (1, 'Asha')")
	shows(t, a, "1 row changed")
	run("CREATE TABLE nothing (); INSERT INTO nothing DEFAULT VALUES")
	send(a, "alt+2", "home", "down", "down", "enter")
	shows(t, a, "Asha")
	send(a, "down", "enter")
	if s := a.view(); s.table.name != "nothing" || s.table.err != "" || len(s.grid.res.Rows) != 1 {
		t.Errorf("table without columns: %+v\n%s", s.table, screen(a))
	}
	shows(t, a, "The table has no columns")

	kill := func() {
		exec("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'ui_test'")
		time.Sleep(100 * time.Millisecond)
	}
	run("BEGIN; INSERT INTO made_here VALUES (2, 'Ravi')")
	shows(t, a, "TX open")
	kill()
	run("INSERT INTO made_here VALUES (3, 'Mei'); SELECT 1")
	shows(t, a, "Open transaction is lost.", "1/1")
	hides(t, a, "TX open")
	run("SELECT string_agg(name, '+') || '.' FROM made_here")
	shows(t, a, "Asha.")
	kill()
	run("SELECT 1")
	if got := strings.Join(a.shown().resultsView(90, 10), "\n"); !strings.Contains(got, "Session restarted. Run the SQL again.") {
		t.Error(got)
	}

	// The cancel request cannot connect, so the cancel costs the session.
	run("BEGIN")
	l.Close()
	a.tab().SetText("SELECT pg_sleep(60)")
	_, cmd = a.Update(keyMsg("f5"))
	c = background(cmd)
	time.Sleep(200 * time.Millisecond)
	send(a, "alt+x")
	finish(t, a, c)
	if got := strings.Join(a.shown().resultsView(90, 10), "\n"); !strings.Contains(got, "Cancelled. Session restarted. Open transaction is lost.") {
		t.Error(got)
	}
	hides(t, a, "TX open", "Statement")
}

// The form, the question and the store with the PostgreSQL server of
// compose.yaml.
func TestPostgresPassword(t *testing.T) {
	if os.Getenv("DBTERM_TEST_DOCKER") != "1" {
		t.Skip("DBTERM_TEST_DOCKER is not 1")
	}
	const password = "te st:/?#@%&=;"
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	root, dir := t.TempDir(), t.TempDir()
	write(t, filepath.Join(root, "q.sql"), "SELECT 40 + 2 AS answer")
	a := startStore(t, root, "", "", dir)
	press := func(a *App, keys ...string) {
		t.Helper()
		for _, k := range keys {
			send(a, k)
			hides(t, a, password)
		}
	}
	openTabs(a, "q.sql")
	press(a, "ctrl+t", "a")
	fill(a, "shop", "", "127.0.0.1", "55432", "dbterm", "dbterm")
	press(a, "ctrl+t")
	shows(t, a, "The server refused the password")
	press(a, "enter")
	shows(t, a, "Saved shop")
	press(a, "f5")
	shows(t, a, "Password for this server", "User: dbterm", "Database: dbterm", "Port: 55432", "Host: 127.0.0.1")
	press(a, "x", "enter")
	shows(t, a, "The server refused the password")
	press(a, "f5", "x", "backspace")
	press(a, strings.Split(password, "")...)
	shows(t, a, strings.Repeat("•", len(password)))
	press(a, "enter")
	shows(t, a, "answer", "42", "1/1  1 row")
	noSecret(t, a, password, dir)
	press(a, "alt+h")
	press(a, "esc", "ctrl+t", "e")
	shows(t, a, "••••")
	press(a, "ctrl+t")
	shows(t, a, "Connected")
	press(a, "esc", "ctrl+q")

	b := startStore(t, root, "", "", dir)
	press(b, "alt+3", "f5")
	if b.dialog != nil {
		t.Fatal(screen(b))
	}
	shows(t, b, "42", "1/1  1 row")
	press(b, "ctrl+q")
	noSecret(t, b, password, dir)
}
