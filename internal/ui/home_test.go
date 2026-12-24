package ui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jackc/pgx/v5/pgconn"

	"dbterm/internal/db"
	"dbterm/internal/workspace"
)

func init() { toastTime = time.Millisecond } // settle waits for the end of a toast

// homeApp starts the app as main does, with a port where no server is.
func homeApp(t *testing.T, tab string) *App {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	root := t.TempDir()
	makeDB(t, filepath.Join(root, "local.db"), "CREATE TABLE users (id INTEGER PRIMARY KEY)")
	write(t, filepath.Join(root, "q.sql"), tab)
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), fmt.Sprintf(`default = "down"
[[connection]]
name = "down"
driver = "postgres"
host = "127.0.0.1"
port = %d
user = "app"
database = "shop"
[[connection]]
name = "local"
driver = "sqlite"
path = "local.db"
`, port))
	a := New(load(t, root), "", "", workspace.OpenStore(t.TempDir()))
	a.passwords[secretKey(a.config(a.w.Connections[0]))] = "pw"
	a.Auto = true
	a.ShowHome()
	cmd := a.Init()
	_, next := a.Update(tea.WindowSizeMsg{Width: 120, Height: 35})
	settle(a, tea.Batch(cmd, next))
	t.Cleanup(func() {
		a.dialog = nil
		if send(a, "ctrl+q"); a.dialog != nil {
			send(a, "y")
		}
	})
	return a
}

func TestHome(t *testing.T) {
	a := homeApp(t, "SELECT 1")
	if len(a.conns) != 0 {
		t.Fatal("the app connects before the user picks a connection")
	}
	shows(t, a, "Choose a connection", "down", "postgres", "127.0.0.1:", "local.db", "enter Connect")
	hides(t, a, "Schema", "Run file")
	t.Log("\n" + screen(a))

	// A failed connection shows one line, and the user can pick a different one.
	toastTime = time.Hour
	_, cmd := a.Update(keyMsg("enter"))
	msg := cmd()
	for {
		b, ok := msg.(tea.BatchMsg)
		if !ok {
			break
		}
		msg = b[0]()
	}
	a.Update(msg)
	toastTime = time.Millisecond
	shows(t, a, "╭ down", "Database unreachable at 127.0.0.1:", "✕ failed", "Choose a connection")
	hides(t, a, "dial tcp", "refused")
	send(a, "i")
	shows(t, a, "Connection error", "dial tcp")
	send(a, "esc")
	clickOn(t, a, "Database unreachable")
	if a.toast != nil {
		t.Error("a click does not close the toast")
	}

	send(a, "down", "enter")
	if a.home != nil || a.current() != "local" {
		t.Fatal(a.current(), screen(a))
	}
	shows(t, a, "Schema", "users")

	send(a, "alt+0")
	shows(t, a, "● connected")
	send(a, "esc")
	hides(t, a, "Choose a connection")
}

func TestHomeKeepsFiles(t *testing.T) {
	a := homeApp(t, "-- @conn down\nSELECT 1")
	send(a, "esc")
	if len(a.conns) != 0 {
		t.Error("esc connects")
	}
	openTabs(a, "q.sql") // it has its own connection
	send(a, "alt+0", "home", "down", "enter")
	if a.current() != "local" || a.tab().Text() != "" {
		t.Error("the file got a different connection", a.current())
	}
	if _, err := a.connFor(a.tabs[a.findTab(filepath.Join(a.w.Root, "q.sql"))]); err != nil {
		t.Error(err)
	}
	send(a, "alt+0", "a")
	shows(t, a, "New connection")
	send(a, "esc", "x", "ctrl+r")
	if a.home == nil || a.dialog != nil {
		t.Error("a key of the main screen works on the home screen")
	}
}

func TestHomeSize(t *testing.T) {
	a := homeApp(t, "")
	for i := range 40 {
		a.w.Connections = append(a.w.Connections, workspace.Connection{Name: fmt.Sprintf("日本 %d %s", i, strings.Repeat("x", i)), Driver: "mongodb", URI: "mongodb://h" + strings.Repeat("y", 3*i) + "/"})
	}
	for _, n := range []int{42, 0} {
		a.w.Connections = a.w.Connections[:n]
		for _, size := range [][2]int{{80, 20}, {200, 60}, {81, 21}} {
			a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			a.toast = &toast{"日本" + strings.Repeat("n", 80), strings.Repeat("long text ", 40)}
			for _, k := range []string{"end", "up", "home"} {
				send(a, k)
				lines := strings.Split(screen(a), "\n")
				if len(lines) != size[1] {
					t.Fatalf("%v: %d lines", size, len(lines))
				}
				for _, line := range lines {
					if w := widths.StringWidth(line); w != size[0] {
						t.Fatalf("%v: width %d %q", size, w, line)
					}
				}
			}
		}
	}
	shows(t, a, "No connections yet")
}

func TestShortError(t *testing.T) {
	pg := db.Config{Driver: "postgres", Host: "localhost", User: "u", Database: "shop"}
	mongo := db.Config{Driver: "mongodb", URI: "mongodb://h1:27017,h2/"}
	for _, c := range []struct {
		cfg  db.Config
		err  error
		want string
	}{
		{pg, errors.New("failed to connect to `user=postgres database=development`:\n\t[::1]:5432 (localhost): dial error: dial tcp [::1]:5432: connectex: No connection could be made because the target machine actively refused it."), "Database unreachable at localhost:5432"},
		{pg, fmt.Errorf("x: %w", context.DeadlineExceeded), "Database unreachable at localhost:5432: no answer"},
		{pg, fmt.Errorf("x: %w", &pgconn.PgError{Code: "28P01", Message: "password authentication failed"}), "Wrong user name or password"},
		{pg, &pgconn.PgError{Code: "3D000"}, "The database shop does not exist"},
		{pg, &pgconn.PgError{Code: "53300", Message: "sorry, too many clients already"}, "sorry, too many clients already"},
		{pg, errors.New("lookup nope: no such host"), "Unknown host: localhost:5432"},
		{mongo, errors.New("The server did not answer.\ndial tcp: connect: connection refused"), "Database unreachable at h1:27017,h2"},
		{mongo, errors.New("SSH: dial tcp: connection refused\nmore"), "SSH: dial tcp: connection refused"},
		{db.Config{Driver: "sqlite", Path: "C:/data/app.db"}, errors.New("unable to open database file: The system cannot find the file"), "Cannot open the file app.db"},
		{pg, errors.New(strings.Repeat("long ", 100) + "\nmore"), ""},
	} {
		got := shortError(c.cfg, c.err)
		if c.want != "" && got.Error() != c.want || strings.Contains(got.Error(), "\n") || len([]rune(got.Error())) > 110 || !errors.Is(got, c.err) {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}
