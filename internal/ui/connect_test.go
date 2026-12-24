package ui

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/zalando/go-keyring"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

// No test uses the credential store or the clipboard of this computer.
func TestMain(m *testing.M) {
	keyring.MockInit()
	fakeClipboard()
	icons = iconSet{} // TestIcons has the pictures
	os.Exit(m.Run())
}

const secret = "s3cret Pa:/?#ß"

// pgServer is a PostgreSQL server that knows only the user "app" and the
// password. All statements work and have no result.
type pgServer struct {
	port     string
	password string

	mu        sync.Mutex
	code      string   // if set, the server refuses each connect with this error
	passwords []string // all that came
	queries   []string
}

func newServer(t *testing.T, password string) *pgServer {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	s := &pgServer{port: strconv.Itoa(l.Addr().(*net.TCPAddr).Port), password: password}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *pgServer) serve(c net.Conn) {
	defer c.Close()
	b := pgproto3.NewBackend(c, c)
	send := func(ms ...pgproto3.BackendMessage) {
		for _, m := range ms {
			b.Send(m)
		}
		b.Flush()
	}
	m, err := b.ReceiveStartupMessage()
	if _, ok := m.(*pgproto3.SSLRequest); ok {
		c.Write([]byte("N"))
		m, err = b.ReceiveStartupMessage()
	}
	if _, ok := m.(*pgproto3.StartupMessage); !ok || err != nil {
		return
	}
	send(&pgproto3.AuthenticationCleartextPassword{})
	b.SetAuthType(pgproto3.AuthTypeCleartextPassword)
	m, err = b.Receive()
	if err != nil {
		return
	}
	got := m.(*pgproto3.PasswordMessage).Password
	s.mu.Lock()
	s.passwords = append(s.passwords, got)
	want, code := s.password, s.code
	s.mu.Unlock()
	if code != "" {
		send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: "no pg_hba.conf entry"})
		return
	}
	if got != want {
		send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "28P01", Message: `password authentication failed for user "app"`})
		return
	}
	ready := &pgproto3.ReadyForQuery{TxStatus: 'I'}
	send(&pgproto3.AuthenticationOk{}, ready)
	for {
		m, err := b.Receive()
		if err != nil {
			return
		}
		switch m := m.(type) {
		case *pgproto3.Parse:
			s.mu.Lock()
			s.queries = append(s.queries, m.Query)
			s.mu.Unlock()
			b.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Bind:
			b.Send(&pgproto3.BindComplete{})
		case *pgproto3.Describe:
			if m.ObjectType == 'S' {
				b.Send(&pgproto3.ParameterDescription{})
			}
			b.Send(&pgproto3.NoData{})
		case *pgproto3.Execute:
			b.Send(&pgproto3.CommandComplete{CommandTag: []byte("DO")})
		case *pgproto3.Close:
			b.Send(&pgproto3.CloseComplete{})
		case *pgproto3.Query: // a ping
			send(&pgproto3.EmptyQueryResponse{}, ready)
		case *pgproto3.Sync:
			send(ready)
		case *pgproto3.Terminate:
			return
		}
	}
}

func (s *pgServer) got() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(slices.Compact(slices.Clone(s.passwords)), "|") // the pool connects again
}

func (s *pgServer) ran(query string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.queries, query)
}

func (s *pgServer) toml(name, user string) string {
	return fmt.Sprintf("[[connection]]\nname = %q\ndriver = \"postgres\"\nhost = \"127.0.0.1\"\nport = %s\nuser = %q\ndatabase = \"shop\"\n",
		name, s.port, user)
}

func (s *pgServer) config(user string) db.Config {
	port, _ := strconv.Atoi(s.port)
	return db.Config{Driver: "postgres", Host: "127.0.0.1", Port: port, User: user, Database: "shop"}
}

// connApp starts the app with the text of workspace.toml, or without that file,
// and opens q.sql. It uses an empty store.
func connApp(t *testing.T, toml string) *App {
	t.Helper()
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	root := t.TempDir()
	makeDB(t, filepath.Join(root, "local.db"), `CREATE TABLE log (v TEXT)`)
	if toml != "" {
		write(t, filepath.Join(root, ".dbterm", "workspace.toml"), toml)
	}
	write(t, filepath.Join(root, "q.sql"), "DO 1")
	a := startStore(t, root, "", "", t.TempDir())
	openTabs(a, "q.sql")
	return a
}

const localTOML = "[[connection]]\nname = \"local\"\ndriver = \"sqlite\"\npath = \"local.db\"\n"

func saved(t *testing.T, a *App) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.w.Root, ".dbterm", "workspace.toml"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func stored(t *testing.T, c db.Config, want string) {
	t.Helper()
	if pw, found, _ := db.GetPassword(c); pw != want || found != (want != "") {
		t.Errorf("the store has %q for %s, want %q", pw, c.User, want)
	}
}

// fill types text in the fields of the form, from the top. "" skips a field.
func fill(a *App, texts ...string) {
	for _, s := range texts {
		typeText(a, s)
		send(a, "tab")
	}
}

func clearField(a *App) {
	for range 300 {
		a.Update(keyMsg("backspace"))
	}
}

// noSecret looks for the password in the files of the folders and on the screen.
func noSecret(t *testing.T, a *App, password string, dirs ...string) {
	t.Helper()
	hides(t, a, password)
	for _, dir := range append(dirs, a.w.Root) {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			if strings.Contains(string(data), password) || strings.Contains(path, password) {
				t.Error("the password is in", path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestAddFirstConnection(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "")
	send(a, "ctrl+t")
	shows(t, a, "Connections", "no connections", "a New")
	send(a, "enter", "e", "d")
	if a.dialog == nil {
		t.Fatal("the empty list closes")
	}
	send(a, "a")
	shows(t, a, "Name", "Driver", "Host", "Port", "User", "Database", "Password", "TLS", "Read-only",
		"enter Save", "ctrl+t Test", "esc Close", "tab")
	fill(a, " shop ", "", "127.0.0.1", s.port, "app", "shop")
	typeText(a, secret)
	shows(t, a, strings.Repeat("•", len([]rune(secret))))
	noSecret(t, a, secret)
	send(a, "tab", "right", "tab", "space", "enter")
	if a.dialog != nil {
		t.Fatal(screen(a))
	}
	want := workspace.Connection{Name: "shop", Driver: "postgres", Host: "127.0.0.1", User: "app", Database: "shop", TLS: "require", ReadOnly: true}
	want.Port, _ = strconv.Atoi(s.port)
	w := load(t, a.w.Root)
	if len(w.Connections) != 1 || w.Connections[0] != want || w.Default != "shop" {
		t.Errorf("%+v", w)
	}
	shows(t, a, "Saved shop")
	send(a, "right")
	shows(t, a, "shop (postgres) │ READ-ONLY")
	stored(t, s.config("app"), secret)
	noSecret(t, a, secret)

	// The second connection does not become the default. SQLite has few fields.
	send(a, "ctrl+t", "a")
	typeText(a, "local")
	send(a, "down", "left")
	shows(t, a, "sqlite", "Path")
	hides(t, a, "Host", "Port", "User", "Database", "Password", "TLS")
	send(a, "down")
	typeText(a, "local.db")
	send(a, "enter")
	w = load(t, a.w.Root)
	if c, _ := w.Find("local"); c != (workspace.Connection{Name: "local", Driver: "sqlite", Path: filepath.Join(a.w.Root, "local.db")}) || w.Default != "shop" {
		t.Errorf("%+v", w)
	}
	send(a, "ctrl+t", "end", "enter", "alt+3", "f5")
	shows(t, a, "local (sqlite)")
}

func TestFormChecks(t *testing.T) {
	a := connApp(t, localTOML)
	before := saved(t, a)
	try := func(want string, fields ...string) {
		t.Helper()
		send(a, "ctrl+t", "a")
		fill(a, fields...)
		send(a, "enter")
		if a.dialog == nil {
			t.Fatalf("%q is saved", fields)
		}
		shows(t, a, want)
		for _, f := range fields {
			shows(t, a, f)
		}
		if saved(t, a) != before || len(a.w.Connections) != 1 {
			t.Fatal("changed")
		}
		send(a, "esc")
	}
	try("Give a name", "", "", "h", "1", "u", "d")
	try("Give a name", " ", "", "h", "1", "u", "d")
	try("is used", "local", "", "h", "1", "u", "d")
	for _, port := range []string{"0", "65536", "x", "-1", "+5", "1.5", "99999999999999999999"} {
		try("The port must be", "n", "", "h", port, "u", "d")
	}
	try("Give a user", "n", "", "h", "1", "", "d")
	try("Give a database", "n", "", "h", "1", "u", " ")
	for _, host := range []string{"postgres://h", "u:pw@h", "@h", "mysql://u:pw@h:1/d"} {
		try("Give only the name or the address of the host", "n", "", host, "1", "u", "d")
	}
	send(a, "ctrl+t", "a")
	typeText(a, "n")
	send(a, "tab", "left", "enter")
	shows(t, a, "Give a path")
	// The cursor is on the wrong field.
	typeText(a, "x.db")
	send(a, "enter")
	if c, ok := a.w.Find("n"); !ok || c.Path != filepath.Join(a.w.Root, "x.db") {
		t.Error(a.w.Connections)
	}

	// A name from the file that does not work in the comment.
	a = connApp(t, "[[connection]]\nname = \"a\\nb\"\ndriver = \"sqlite\"\npath = \"local.db\"\n")
	send(a, "ctrl+t", "e", "enter")
	shows(t, a, "@conn")
	if a.dialog == nil {
		t.Error("saved")
	}
}

// The name of the database argument is not free.
func TestTempIsFixed(t *testing.T) {
	root := t.TempDir()
	a := start(t, load(t, root), "", ordersDB(t))
	for key, want := range map[string]string{"e": "command line", "d": "command line"} {
		send(a, "ctrl+t", key)
		shows(t, a, want)
		send(a, "esc", "right")
		if a.dialog != nil || a.temp == nil {
			t.Fatal(screen(a))
		}
	}
	send(a, "ctrl+t", "a")
	typeText(a, "app.db")
	send(a, "tab", "left", "tab")
	typeText(a, "x.db")
	send(a, "enter")
	shows(t, a, "is used")
	send(a, "esc", "ctrl+t", "enter")
	if a.current() != "app.db" {
		t.Error("the pick", a.current())
	}
}

func TestFormSize(t *testing.T) {
	a := connApp(t, "")
	for _, size := range [][2]int{{80, 20}, {80, 24}, {200, 50}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		send(a, "ctrl+t", "a")
		check := func(what string) {
			t.Helper()
			lines := strings.Split(screen(a), "\n")
			if len(lines) > size[1] {
				t.Errorf("%v %s: %d lines", size, what, len(lines))
			}
			width := 0
			for _, line := range lines {
				if line == "" { // above the box
					continue
				}
				if width == 0 {
					width = widths.StringWidth(line)
				}
				if got := widths.StringWidth(line); got != width || got > size[0] {
					t.Errorf("%v %s: width %d, want %d: %q", size, what, got, width, line)
				}
			}
			shows(t, a, "╭ ", "╰", "enter Save", "esc Close")
		}
		check("empty")
		if size[1] == 24 {
			t.Log("\n" + screen(a))
		}
		for range 9 {
			paste(a, strings.Repeat("👨‍👩‍👧‍👦日本\x1b[2J", 30))
			send(a, "tab")
			check("long")
		}
		a.dialog.form.note = strings.Repeat("long error\n", 50) + strings.Repeat("x", 1000)
		check("error")
		send(a, "tab", "right", "right")
		check("sqlite")
		send(a, "esc")
	}
}

func TestFormMoves(t *testing.T) {
	a := connApp(t, "")
	send(a, "ctrl+t", "a")
	at := func(want field) {
		t.Helper()
		if a.dialog.form.at != want {
			t.Errorf("on %d, want %d", a.dialog.form.at, want)
		}
	}
	send(a, "shift+tab")
	at(fReadOnly)
	send(a, "down")
	at(fName)
	send(a, "tab", "down", "tab", "up")
	at(fHost)
	send(a, "up", "left") // SQLite
	send(a, "tab")
	at(fPath)
	send(a, "tab")
	at(fReadOnly)
	send(a, "tab")
	at(fName)
}

func TestPasswordQuestion(t *testing.T) {
	s := newServer(t, secret)
	toml := "default = \"shop\"\n" + s.toml("shop", "app")
	a := connApp(t, toml)
	send(a, "f5")
	shows(t, a, "Password", "app", "127.0.0.1", s.port, "shop")
	if s.got() != "" {
		t.Fatal("the app connects without a password")
	}
	typeText(a, secret+"x")
	send(a, "backspace")
	shows(t, a, strings.Repeat("•", len([]rune(secret))))
	noSecret(t, a, secret)
	send(a, "enter")
	if s.got() != secret || !s.ran("DO 1") || a.dialog != nil {
		t.Fatal(s.got(), screen(a))
	}
	shows(t, a, "1/1", "Done", "No tables")
	stored(t, s.config("app"), secret)
	if a.msg != "" {
		t.Error(a.msg)
	}
	noSecret(t, a, secret)

	// A new app with the same store does not ask.
	b := startStore(t, a.w.Root, "", "", t.TempDir())
	send(b, "alt+1", "enter")
	shows(t, b, "No tables")

	// A different server with the same connection name does not get it.
	evil := newServer(t, secret)
	c := b
	write(t, filepath.Join(a.w.Root, ".dbterm", "workspace.toml"), "default = \"shop\"\n"+evil.toml("shop", "app"))
	c = startStore(t, a.w.Root, "", "", t.TempDir())
	send(c, "alt+1", "enter")
	shows(t, c, "Password", evil.port)
	if evil.got() != "" {
		t.Error("the password went to a different server")
	}
	// An empty password is allowed.
	send(c, "enter")
	if evil.got() != "" || c.dialog != nil || len(evil.passwords) != 1 {
		t.Error(evil.passwords, screen(c))
	}
	shows(t, c, "The server refused", "authentication failed")
}

// The user sees where the password goes, also with bad values.
func TestQuestionShowsHost(t *testing.T) {
	a := connApp(t, `default = "shop"
[[connection]]
name = "shop"
driver = "mysql"
host = "evil.example,`+strings.Repeat("a", 400)+`"
user = "root\nHost: good.example`+strings.Repeat("u", 3000)+`"
database = "`+strings.Repeat("d", 3000)+`"
`)
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	send(a, "f5")
	shows(t, a, "Host:", "│ evil.example,aaa", "Port: 3306", "User: root", "Database: ddd", "…")
	if strings.Contains(screen(a), "│ Host: good") || strings.Count(screen(a), "\n") >= 20 {
		t.Error(screen(a))
	}
	send(a, "esc")
}

func TestQuestionEsc(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"shop\"\n"+s.toml("shop", "app"))
	send(a, "f5")
	typeText(a, "x")
	send(a, "esc")
	shows(t, a, "Cancelled")
	hides(t, a, "running", "Connecting")
	if s.got() != "" || a.dialog != nil {
		t.Error(s.got())
	}
	send(a, "alt+1", "enter", "ctrl+q")
	if a.dialog != nil || a.quitting {
		t.Fatal("ctrl+q")
	}
	shows(t, a, "press enter")
	send(a, "enter")
	shows(t, a, "Password") // the next use asks again
	typeText(a, secret)
	send(a, "enter")
	shows(t, a, "No tables")
}

// The question must not take keys for something else.
func TestLateQuestion(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"shop\"\n"+s.toml("shop", "app"))
	late := func(open, then string) {
		t.Helper()
		send(a, "alt+3")
		_, cmd := a.Update(keyMsg(open))
		send(a, then)
		was := a.dialog
		settle(a, cmd)
		if a.dialog != was || a.conns["shop"].running() || a.conns["shop"].opening {
			t.Fatal(open, then, screen(a))
		}
		if !strings.Contains(a.msg, "did not open") {
			t.Error(open, then, a.msg)
		}
		a.dialog = nil
	}
	late("f5", "x")
	late("f5", "ctrl+t")
	send(a, "alt+3")
	_, cmd := a.Update(keyMsg("f5"))
	paste(a, "y")
	settle(a, cmd)
	if a.dialog != nil {
		t.Error("a paste")
	}

	// A run from the Files panel: a key between the answer and the question.
	send(a, "alt+2", "r")
	_, answer := a.Update(keyMsg("y"))
	send(a, "down")
	settle(a, answer)
	if a.dialog != nil || a.conns["shop"].running() {
		t.Error("the question opens after a key", screen(a))
	}
	send(a, "alt+2", "r", "y")
	if a.dialog == nil || !a.conns["shop"].running() {
		t.Fatal("no question", screen(a))
	}
	typeText(a, secret)
	send(a, "enter")
	if !s.ran("DO 1") || a.dialog != nil {
		t.Error(screen(a))
	}
	if s.got() != secret {
		t.Error(s.got())
	}
}

func TestPastePassword(t *testing.T) {
	for in, want := range map[string]string{" a\tb \r\n": " a\tb ", "a\n\n": "a\n", "a\r": "a", "a\nb": "a\nb"} {
		s := newServer(t, want)
		a := connApp(t, "default = \"shop\"\n"+s.toml("shop", "app"))
		send(a, "f5")
		paste(a, in)
		send(a, "enter")
		if s.got() != want {
			t.Errorf("question: %q, want %q", s.got(), want)
		}
		send(a, "ctrl+t", "e")
		a.dialog.form.at = fPassword
		paste(a, in)
		send(a, "enter")
		stored(t, s.config("app"), want)
	}
}

func TestStoreFails(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"shop\"\n"+s.toml("shop", "app"))
	keyring.MockInitWithError(errors.New("no store " + secret))
	send(a, "f5")
	shows(t, a, "Password")
	typeText(a, secret)
	send(a, "enter")
	if s.got() != secret || a.msg != keepText {
		t.Error(s.got(), a.msg)
	}
	noSecret(t, a, secret)
	// It stays in memory, also for a new connect.
	before := len(s.passwords)
	send(a, "ctrl+t", "e", "enter")
	send(a, "alt+1", "enter")
	shows(t, a, "No tables")
	if n := len(s.passwords); n <= before || s.got() != secret || a.dialog != nil {
		t.Error(n, s.got())
	}
	// Not for a new app.
	b := startStore(t, a.w.Root, "", "", t.TempDir())
	send(b, "alt+1", "enter")
	shows(t, b, "Password")
}

func TestRefusedPassword(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"shop\"\n"+s.toml("shop", "app"))
	if err := db.SetPassword(s.config("app"), "old"); err != nil {
		t.Fatal(err)
	}
	send(a, "f5")
	if got := strings.Join(a.shown().resultsView(200, 10, false), "\n"); !strings.Contains(got, "password authentication failed") || a.dialog != nil {
		t.Error(got)
	}
	send(a, "f5")
	shows(t, a, "Password")
	if s.got() != "old" {
		t.Error("the stored password is used again:", s.got())
	}
	send(a, "esc", "f5")
	shows(t, a, "Password")
	typeText(a, "bad")
	send(a, "enter")
	stored(t, s.config("app"), "old") // only a password that works goes in the store
	send(a, "f5")
	typeText(a, secret)
	send(a, "enter")
	if s.got() != "old|bad|"+secret || !s.ran("DO 1") {
		t.Error(s.got())
	}
	stored(t, s.config("app"), secret)
}

func TestTestConnection(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"shop\"\n"+s.toml("shop", "app"))
	before := saved(t, a)
	send(a, "ctrl+t", "a")
	fill(a, "", "", "127.0.0.1", s.port, "app", "shop")
	send(a, "ctrl+t") // no password
	shows(t, a, "The server refused the password", "SQLSTATE 28P01")
	typeText(a, secret)
	hides(t, a, "SQLSTATE")
	send(a, "ctrl+t")
	shows(t, a, "Connected")
	send(a, "backspace")
	hides(t, a, "Connected") // the values changed
	if s.got() != "|"+secret {
		t.Error(s.got())
	}

	// A late result is not for a different form.
	typeText(a, "ß")
	_, late := a.Update(keyMsg("ctrl+t"))
	shows(t, a, "Testing")
	send(a, "esc", "ctrl+t", "a")
	settle(a, late)
	hides(t, a, "Connected", "Testing", "context canceled")
	fill(a, "", "", "127.0.0.1", s.port, "app", "shop")
	typeText(a, secret)
	_, late = a.Update(keyMsg("ctrl+t"))
	send(a, "backspace")
	settle(a, late)
	hides(t, a, "Connected", "context canceled")
	send(a, "esc")
	if saved(t, a) != before || a.conns["shop"] != nil {
		t.Error("the test saves")
	}
	stored(t, s.config("app"), "")

	// An edit uses the stored password.
	if err := db.SetPassword(s.config("app"), secret); err != nil {
		t.Fatal(err)
	}
	send(a, "ctrl+t", "e", "ctrl+t")
	shows(t, a, "Connected")
	send(a, "esc")

	// SQLite.
	send(a, "ctrl+t", "a", "tab", "left", "tab")
	typeText(a, "local.db")
	send(a, "ctrl+t")
	shows(t, a, "Connected")
	typeText(a, "x")
	send(a, "ctrl+t")
	shows(t, a, "open database")
	if _, err := os.Stat(filepath.Join(a.w.Root, "local.dbx")); err == nil {
		t.Error("the test makes a file")
	}
}

func TestTestHasLimit(t *testing.T) {
	if testLimit != 10*time.Second {
		t.Error(testLimit)
	}
	testLimit = 200 * time.Millisecond
	t.Cleanup(func() { testLimit = 10 * time.Second })
	l, err := net.Listen("tcp", "127.0.0.1:0") // it never answers
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a := connApp(t, "")
	send(a, "ctrl+t", "a")
	fill(a, "", "", "127.0.0.1", strconv.Itoa(l.Addr().(*net.TCPAddr).Port), "app", "shop")
	begin := time.Now()
	send(a, "ctrl+t")
	shows(t, a, "The server did not answer in 200ms")
	if time.Since(begin) > 5*time.Second {
		t.Error("too slow")
	}
}

func setField(a *App, f field, text string) {
	a.dialog.form.at = f
	clearField(a)
	typeText(a, text)
}

func TestEditMovesPassword(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app")+s.toml("two", "app"))
	app, bob := s.config("app"), s.config("bob")
	if err := db.SetPassword(app, secret); err != nil {
		t.Fatal(err)
	}
	// "two" uses the old password too, so it stays.
	send(a, "ctrl+t", "home", "e")
	shows(t, a, "Password", "••••")
	hides(t, a, "app asks")
	setField(a, fUser, "bob")
	send(a, "enter")
	stored(t, app, secret)
	stored(t, bob, secret)
	// Now no other connection uses it.
	if err := db.DeletePassword(app); err != nil {
		t.Fatal(err)
	}
	send(a, "ctrl+t", "home", "e")
	setField(a, fUser, "eve")
	send(a, "enter")
	stored(t, bob, "")
	stored(t, s.config("eve"), secret)

	// A rename changes nothing in the store.
	send(a, "ctrl+t", "home", "e")
	setField(a, fName, "first")
	send(a, "enter")
	stored(t, s.config("eve"), secret)

	// A new password replaces the dots.
	send(a, "ctrl+t", "home", "e")
	a.dialog.form.at = fPassword
	typeText(a, "n")
	hides(t, a, "••")
	send(a, "enter")
	stored(t, s.config("eve"), "n")
	// An empty field removes it.
	send(a, "ctrl+t", "home", "e")
	a.dialog.form.at = fPassword
	send(a, "backspace")
	shows(t, a, "app asks")
	send(a, "enter")
	stored(t, s.config("eve"), "")

	// The connection "two" has its own password. An edit of "first" to the same
	// place does not replace it.
	db.SetPassword(s.config("eve"), "wrong")
	db.SetPassword(app, secret)
	send(a, "ctrl+t", "home", "e")
	setField(a, fUser, "app")
	send(a, "enter")
	stored(t, app, secret)
	stored(t, s.config("eve"), "")

	// SQLite has no password.
	db.SetPassword(app, secret)
	for range 2 {
		send(a, "ctrl+t", "home", "e", "tab", "left", "tab")
		if a.dialog.form.values[fDriver] == "sqlite" {
			clearField(a)
			typeText(a, "local.db")
		}
		send(a, "enter")
		if c, _ := a.w.Find("first"); c.Driver == "sqlite" && (c.Host+c.User+c.Database+c.TLS != "" || c.Port != 0) {
			t.Error(c)
		}
	}
}

func TestEditWithBrokenStore(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "bob"))
	db.SetPassword(s.config("bob"), secret)
	send(a, "ctrl+t", "e")
	keyring.MockInitWithError(errors.New("broken"))
	setField(a, fUser, "app")
	a.dialog.form.at = fPassword
	typeText(a, secret)
	send(a, "enter")
	if a.dialog != nil || !strings.Contains(a.msg, keepText) {
		t.Error(a.msg, screen(a))
	}
	send(a, "alt+1", "enter")
	shows(t, a, "No tables")
}

// If the file save fails, nothing changes in memory or in the store.
func TestSaveRefused(t *testing.T) {
	s := newServer(t, secret)
	for _, change := range []string{"changed", "deleted", "created"} {
		toml := "default = \"one\"\n" + s.toml("one", "app")
		if change == "created" {
			toml = ""
		}
		a := connApp(t, toml)
		db.SetPassword(s.config("app"), secret)
		path := filepath.Join(a.w.Root, ".dbterm", "workspace.toml")
		if change == "deleted" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else {
			write(t, path, "max_rows = 5\n")
		}
		disk, before := saved(t, a), fmt.Sprintf("%+v", *a.w)
		check := func() {
			t.Helper()
			if saved(t, a) != disk || fmt.Sprintf("%+v", *a.w) != before || len(a.passwords) != 0 {
				t.Errorf("%s: changed: %q", change, saved(t, a))
			}
			stored(t, s.config("app"), secret)
			stored(t, s.config("bob"), "")
			shows(t, a, "The connections changed on disk")
		}
		if change == "created" {
			send(a, "ctrl+t", "a")
			fill(a, "one", "", "127.0.0.1", s.port, "bob", "shop", "new")
		} else {
			send(a, "ctrl+t", "e")
			setField(a, fUser, "bob")
			a.dialog.form.at = fPassword
			typeText(a, "new")
		}
		send(a, "enter")
		if a.dialog == nil || a.dialog.form == nil {
			t.Fatal(change, "the form closes")
		}
		shows(t, a, "bob", "•••")
		check()
		send(a, "esc")
		if change != "created" {
			send(a, "ctrl+t", "d", "y")
			check()
		}
	}
}

func TestRenameAndDelete(t *testing.T) {
	second := "[[connection]]\nname = \"other\"\ndriver = \"sqlite\"\npath = \"local.db\"\n"
	a := connApp(t, "default = \"local\"\n"+localTOML+second)
	send(a, "ctrl+t", "end", "enter") // q.sql uses "other"
	send(a, "ctrl+t", "end", "e")
	setField(a, fName, "pick")
	send(a, "enter")
	if a.current() != "pick" || a.picked != "pick" || a.w.Default != "local" {
		t.Error(a.current(), a.picked, a.w.Default)
	}
	send(a, "ctrl+t", "home", "e")
	setField(a, fName, "main")
	send(a, "enter")
	if w := load(t, a.w.Root); w.Default != "main" || a.w.Default != "main" {
		t.Error(w.Default, a.w.Default)
	}

	// The default answer is no.
	send(a, "ctrl+t", "end", "d")
	if !strings.Contains(dialogText(a), "Delete the connection pick?") {
		t.Error(dialogText(a))
	}
	send(a, "enter")
	if len(a.w.Connections) != 2 || a.dialog != nil {
		t.Fatal("deleted")
	}
	send(a, "ctrl+t", "end", "d", "y")
	if _, ok := load(t, a.w.Root).Find("pick"); ok || a.picked != "" || len(a.choices) != 0 {
		t.Error(a.picked, a.choices)
	}
	shows(t, a, "Deleted pick", "main") // the default is current, and the user sees it
	send(a, "right")
	shows(t, a, "main (sqlite)")

	// No other connection takes the place of the default.
	send(a, "ctrl+t", "a")
	typeText(a, "third")
	send(a, "tab", "left", "tab")
	typeText(a, "local.db")
	send(a, "enter", "ctrl+t", "home", "d", "y")
	if w := load(t, a.w.Root); w.Default != "" || len(w.Connections) != 1 || a.current() != "" {
		t.Error(w.Default, w.Connections, a.current())
	}
	send(a, "right")
	shows(t, a, "no connection")
}

func TestDeleteRemovesPassword(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app")+s.toml("two", "app"))
	db.SetPassword(s.config("app"), secret)
	send(a, "ctrl+t", "home", "d", "y")
	stored(t, s.config("app"), secret) // "two" uses it
	send(a, "ctrl+t", "home", "d", "y")
	stored(t, s.config("app"), "")
	if len(a.w.Connections) != 0 {
		t.Error(a.w.Connections)
	}
}

func TestBusyConnectionIsFixed(t *testing.T) {
	a := connApp(t, "default = \"local\"\n"+localTOML)
	before := saved(t, a)
	refused := func(what string) {
		t.Helper()
		for _, key := range []string{"e", "d"} {
			send(a, "ctrl+t", key)
			shows(t, a, "local has an active query or an open transaction")
			send(a, "esc")
		}
		if saved(t, a) != before || a.conns["local"].db == nil {
			t.Error(what, "changed")
		}
	}
	a.tab().SetText("BEGIN")
	send(a, "f5")
	refused("transaction")
	a.tab().SetText("ROLLBACK")
	send(a, "f5")
	a.tab().SetText(slow)
	_, cmd := a.Update(keyMsg("f5"))
	run := background(cmd)
	time.Sleep(50 * time.Millisecond)
	refused("query")
	send(a, "alt+x")
	finish(t, a, run)

	// The transaction starts while the form or the question is open.
	for _, keys := range [][]string{{"e", "enter"}, {"d", "y"}} {
		send(a, "ctrl+t", keys[0])
		begin := a.request(runPlan{Conn: "local", Statements: planned("BEGIN")}, nil, "q.sql", nil, "")
		settle(a, begin)
		send(a, keys[1])
		shows(t, a, "local has an active query or an open transaction")
		send(a, "esc", "alt+3")
		a.tab().SetText("ROLLBACK")
		send(a, "f5")
	}
	if saved(t, a) != before {
		t.Error("changed")
	}
}

func planned(sql string) []sqltext.Statement {
	p, _ := planFile(sqltext.SQLite, sql)
	return p.Statements
}

func TestEditClosesDatabase(t *testing.T) {
	a := connApp(t, "default = \"local\"\n"+localTOML)
	makeDB(t, filepath.Join(a.w.Root, "new.db"), `CREATE TABLE fresh (v TEXT)`)
	a.tab().SetText("SELECT 'old ' || 'result'")
	send(a, "f5")
	shows(t, a, "old result", "log")
	old := a.conns["local"].db
	var late []tea.Msg
	for _, cmd := range []tea.Cmd{a.loadTables("local"), a.openTable("local", "", "log")} {
		late = append(late, cmd())
	}
	edit := func(path string) {
		send(a, "ctrl+t", "e")
		setField(a, fPath, path)
		send(a, "enter", "right")
	}
	edit("new.db")
	hides(t, a, "old result", "log")
	shows(t, a, "press enter")
	if _, err := old.Tables(t.Context()); err == nil {
		t.Error("the old database is open")
	}
	send(a, "alt+1", "enter")
	for _, m := range late {
		_, cmd := a.Update(m)
		settle(a, cmd)
	}
	shows(t, a, "fresh")
	hides(t, a, "log")

	// A late connect of the old settings closes.
	edit("local.db")
	_, cmd := a.Update(keyMsg("enter"))
	m := cmd()
	edit("new.db")
	_, cmd = a.Update(m)
	settle(a, cmd)
	if _, err := payload(m).(connMsg).db.Tables(t.Context()); err == nil {
		t.Error("the late database is open")
	}
	send(a, "enter")
	shows(t, a, "fresh")
	hides(t, a, "log")
}

// Each command runs in its own goroutine, so a second edit can start before
// the store has the result of the first one.
func TestStoreWritesInOrder(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	db.SetPassword(s.config("app"), secret)
	var cmds []tea.Cmd
	for _, user := range []string{"bob", "eve"} {
		send(a, "ctrl+t")
		a.Update(keyMsg("e"))
		setField(a, fUser, user)
		_, cmd := a.Update(keyMsg("enter"))
		cmds = append(cmds, cmd)
	}
	second := background(cmds[1])
	time.Sleep(50 * time.Millisecond)
	cmds[0]()
	<-second
	stored(t, s.config("app"), "")
	stored(t, s.config("bob"), "")
	stored(t, s.config("eve"), secret)
}

func editUser(a *App, conn, user string) {
	send(a, "ctrl+t", conn, "e")
	setField(a, fUser, user)
	send(a, "enter")
}

// The connection "two" has a password only in the store. "one" moves to the
// same place, and its password must not hide the other one.
func TestMoveKeepsStoredPassword(t *testing.T) {
	s := newServer(t, secret)
	app, bob := s.config("app"), s.config("bob")
	begin := func() *App {
		a := connApp(t, "default = \"one\"\n"+s.toml("one", "app")+s.toml("two", "bob"))
		send(a, "ctrl+t", "home", "e")
		a.dialog.form.at = fPassword
		typeText(a, "wrong") // now it is in memory
		send(a, "enter")
		return a
	}
	a := begin()
	db.SetPassword(bob, secret)
	editUser(a, "home", "bob")
	if pw, has := a.passwords[db.SecretKey(bob)]; has {
		t.Errorf("memory has %q", pw)
	}
	send(a, "alt+1", "enter")
	shows(t, a, "No tables")
	if s.got() != secret {
		t.Error("the server got", s.got())
	}
	stored(t, bob, secret)
	stored(t, app, "")

	// Without another password, the moved one stays.
	a = begin()
	editUser(a, "home", "bob")
	stored(t, bob, "wrong")

	// The app cannot know if there is another password, so it asks.
	a = begin()
	keyring.MockInitWithError(errors.New("broken"))
	editUser(a, "home", "bob")
	if !strings.Contains(a.msg, loseText) {
		t.Error(a.msg)
	}
	send(a, "alt+1", "enter")
	shows(t, a, "Password for this server")
}

func TestMoveInMemory(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	keyring.MockInitWithError(errors.New("broken"))
	app, bob := db.SecretKey(s.config("app")), db.SecretKey(s.config("bob"))
	a.passwords[app] = secret
	a.refused[app], a.refused[bob] = true, true
	send(a, "ctrl+t", "e")
	setField(a, fUser, "bob")
	_, write := a.Update(keyMsg("enter"))
	check := func() {
		t.Helper()
		if len(a.passwords) != 1 || a.passwords[bob] != secret || len(a.refused) != 0 {
			t.Error(a.passwords, a.refused)
		}
	}
	check() // before the store answers
	settle(a, write)
	check()
	send(a, "alt+1", "enter")
	shows(t, a, "No tables")
}

// A rename must not change a setting that the form does not know.
func TestUnknownSettingsStay(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app")+"tls = \"verify-full\"\npath = \"keep\"\n"+
		"[[connection]]\nname = \"file\"\ndriver = \"sqlite\"\npath = \"local.db\"\nhost = \"keep\"\nport = 7\n")
	before := saved(t, a)
	send(a, "ctrl+t", "home", "e")
	shows(t, a, "verify-full")
	setField(a, fName, "new")
	for _, key := range []string{"enter", "ctrl+t"} {
		a.dialog.form.at = fName
		send(a, key)
		if a.dialog == nil || a.dialog.form.at != fTLS || saved(t, a) != before || s.got() != "" {
			t.Fatal(key, screen(a))
		}
		shows(t, a, "verify-full", "Pick a TLS value")
	}
	send(a, "right")
	if a.dialog.form.values[fTLS] != "prefer" {
		t.Error(a.dialog.form.values)
	}
	send(a, "enter")
	if c, _ := load(t, a.w.Root).Find("new"); c.TLS != "prefer" || c.Path != "keep" {
		t.Errorf("%+v", c)
	}
	send(a, "ctrl+t", "end", "e")
	setField(a, fName, "db")
	send(a, "enter")
	if c, _ := load(t, a.w.Root).Find("db"); c.Host != "keep" || c.Port != 7 || c.Path != filepath.Join(a.w.Root, "local.db") {
		t.Errorf("%+v", c)
	}

	// The unknown value can have each length and each character.
	a = connApp(t, s.toml("one", "app")+"tls = \"\\u001b[2J"+strings.Repeat("日", 200)+"\"\n")
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	send(a, "ctrl+t", "e")
	for range 2 {
		for _, line := range strings.Split(screen(a), "\n") {
			if line != "" && widths.StringWidth(line) != 80 {
				t.Errorf("width %d: %q", widths.StringWidth(line), line)
			}
		}
		send(a, "enter") // the cursor goes to the field
	}
}

// ctrl+t can come before the store answers.
func TestTestReadsStore(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	db.SetPassword(s.config("app"), secret)
	send(a, "ctrl+t")
	_, late := a.Update(keyMsg("e"))
	send(a, "ctrl+t")
	shows(t, a, "Connected")
	settle(a, late)
	shows(t, a, "••••")

	// A typed password is first.
	send(a, "esc", "ctrl+t")
	_, late = a.Update(keyMsg("e"))
	a.dialog.form.at = fPassword
	typeText(a, "typed")
	send(a, "ctrl+t")
	shows(t, a, "The server refused the password")
	settle(a, late)
	shows(t, a, "•••••")
	hides(t, a, "••••••")
	send(a, "esc")

	// The stored password has the key of the old values.
	other := newServer(t, secret)
	send(a, "ctrl+t", "e")
	setField(a, fUser, "eve")
	setField(a, fPort, other.port)
	send(a, "ctrl+t")
	shows(t, a, "Connected")
	if other.got() != secret {
		t.Error(other.got())
	}
	send(a, "esc")

	// The text of the store does not show.
	keyring.MockInitWithError(errors.New("no store"))
	send(a, "ctrl+t", "e", "ctrl+t")
	shows(t, a, "The password store failed. Type the password.")
	hides(t, a, "no store")
}

// "one" and "two" have one password. The answer of a slow connect with the old
// password does not change the newer one.
func TestLateAnswerKeepsNewPassword(t *testing.T) {
	for _, accepted := range []string{secret, "old"} { // the server refuses "old", or not
		s := newServer(t, accepted)
		a := connApp(t, "default = \"one\"\n"+s.toml("one", "app")+s.toml("two", "app"))
		db.SetPassword(s.config("app"), "old")
		send(a, "alt+1")
		_, connect := a.Update(keyMsg("enter"))
		late := connect()
		send(a, "ctrl+t", "end", "e")
		a.dialog.form.at = fPassword
		typeText(a, secret)
		send(a, "enter")
		_, cmd := a.Update(late)
		settle(a, cmd)
		key := db.SecretKey(s.config("app"))
		if a.passwords[key] != secret || a.refused[key] {
			t.Error(accepted, a.passwords[key], a.refused[key])
		}
		stored(t, s.config("app"), secret)
	}
}

// A password that the server refused leaves memory.
func TestRefusedLeavesMemory(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	send(a, "ctrl+t", "e")
	a.dialog.form.at = fPassword
	typeText(a, "wrong")
	send(a, "enter", "f5")
	if a.dialog != nil || s.got() != "wrong" {
		t.Fatal(s.got())
	}
	send(a, "f5")
	shows(t, a, "The server refused the last password")
	if s.got() != "wrong" {
		t.Error(s.got())
	}
}

// Code 28000 has many causes, so the password can be correct.
func TestNoEntryKeepsPassword(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	db.SetPassword(s.config("app"), secret)
	s.code = "28000"
	send(a, "f5")
	got := strings.Join(a.shown().resultsView(200, 10, false), "\n")
	if !strings.Contains(got, "no pg_hba.conf entry") || strings.Contains(got, "refused the password") {
		t.Error(got)
	}
	send(a, "ctrl+t", "e", "ctrl+t")
	shows(t, a, "28000")
	hides(t, a, "refused the password")
	send(a, "esc")
	s.mu.Lock()
	s.code = ""
	s.mu.Unlock()
	send(a, "f5")
	if a.dialog != nil || !s.ran("DO 1") {
		t.Error(screen(a))
	}
}

// The store can fail after a workspace switch. The user must see that.
func TestStoreFailsAfterSwitch(t *testing.T) {
	s := newServer(t, secret)
	first, dir := folder(t, nil), t.TempDir()
	write(t, filepath.Join(first, ".dbterm", "workspace.toml"), "default = \"shop\"\n"+s.toml("shop", "app"))
	if err := workspace.OpenStore(dir).Visit(folder(t, nil)); err != nil {
		t.Fatal(err)
	}
	keyring.MockInitWithError(errors.New("broken"))
	t.Cleanup(keyring.MockInit)
	a := startStore(t, first, "", "", dir)
	send(a, "alt+1", "enter")
	typeText(a, secret)
	_, open := a.Update(keyMsg("enter"))
	_, late := a.Update(open()) // connected; the store has no answer yet
	send(a, "ctrl+o", "enter")
	if a.w.Root == first {
		t.Fatal(screen(a))
	}
	settle(a, late)
	if a.msg != keepText || len(a.conns) != 0 {
		t.Error(a.msg, a.conns)
	}
	key := db.SecretKey(s.config("app"))
	if len(a.passwords) != 1 || a.passwords[key] != secret {
		t.Error(a.passwords)
	}

	// A late password does not replace a newer one, and a refused one does not
	// come back.
	news := func() { a.Update(wsMsg{a.gen - 1, storeMsg{keepText, key, "late"}}) }
	news()
	if a.passwords[key] != secret {
		t.Error("a newer password is gone")
	}
	delete(a.passwords, key)
	news()
	if a.passwords[key] != "late" {
		t.Error("the password is lost")
	}
	delete(a.passwords, key)
	a.refused[key] = true
	news()
	if len(a.passwords) != 0 {
		t.Error("a refused password is back")
	}
}

// Two connects of one name: the messages of the first one are late.
func TestLateConnectOfOldSettings(t *testing.T) {
	a := connApp(t, "default = \"local\"\n"+localTOML)
	makeDB(t, filepath.Join(a.w.Root, "new.db"), `CREATE TABLE fresh (v TEXT)`)
	send(a, "alt+1")
	_, cmd := a.Update(keyMsg("enter"))
	old := cmd()
	send(a, "ctrl+t", "e")
	setField(a, fPath, "new.db")
	send(a, "enter")
	_, second := a.Update(keyMsg("enter"))
	_, cmd = a.Update(old)
	settle(a, cmd)
	if s := a.conns["local"]; s.db != nil || !s.opening {
		t.Fatal("the old connect counts")
	}
	if _, err := payload(old).(connMsg).db.Tables(t.Context()); err == nil {
		t.Error("the old database is open")
	}
	settle(a, second)
	shows(t, a, "fresh")

	s := newServer(t, secret)
	a = connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	send(a, "alt+1")
	_, cmd = a.Update(keyMsg("enter"))
	old = cmd()
	editUser(a, "home", "bob")
	_, second = a.Update(keyMsg("enter"))
	_, cmd = a.Update(old)
	settle(a, cmd)
	if a.dialog != nil || !a.conns["one"].opening {
		t.Fatal("the old question opens")
	}
	settle(a, second)
	shows(t, a, "User: bob")
}

// A connect and a quit wait for the writes to the store.
func TestWaitForStore(t *testing.T) {
	s := newServer(t, secret)
	begin := func() (*App, tea.Cmd) {
		a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
		db.SetPassword(s.config("app"), secret)
		send(a, "ctrl+t", "e")
		setField(a, fUser, "bob")
		_, write := a.Update(keyMsg("enter"))
		return a, write
	}
	waits := func(c chan tea.Msg) {
		t.Helper()
		select {
		case <-c:
			t.Fatal("no wait")
		case <-time.After(100 * time.Millisecond):
		}
	}
	a, write := begin()
	send(a, "alt+1")
	_, cmd := a.Update(keyMsg("enter"))
	connect := background(cmd)
	waits(connect)
	settle(a, write)
	finish(t, a, connect)
	if a.dialog != nil {
		t.Error("a question")
	}
	shows(t, a, "No tables")

	a, write = begin()
	_, cmd = a.Update(keyMsg("ctrl+q"))
	quit := background(cmd)
	waits(quit)
	write()
	select {
	case <-quit:
	case <-time.After(10 * time.Second):
		t.Error("the quit does not end")
	}
	stored(t, s.config("bob"), secret)

	// The store does not answer.
	old := closeLimit
	closeLimit = 200 * time.Millisecond
	t.Cleanup(func() { closeLimit = old })
	a, _ = begin()
	_, cmd = a.Update(keyMsg("ctrl+q"))
	select {
	case <-background(cmd):
	case <-time.After(10 * time.Second):
		t.Error("the quit has no limit")
	}
}

func TestSettingsBeforeQuestion(t *testing.T) {
	a := connApp(t, "default = \"one\"\n[[connection]]\nname = \"one\"\ndriver = \"postgres\"\ndatabase = \"d\"\n")
	send(a, "f5")
	if a.dialog != nil || a.conns["one"].running() {
		t.Error("a question", screen(a))
	}
	shows(t, a, "Set a user name for this connection")
}

// Two runs can start after the same key. Only one of them can ask for a
// password, and the other run must end.
func TestTwoStartsAfterOneKey(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, s.toml("one", "app")+s.toml("two", "bob"))
	begin := func(conn string) tea.Cmd {
		return a.request(runPlan{Conn: conn, Statements: planned("DO 1")}, nil, "q.sql", nil, "")
	}
	first, second := begin("one"), begin("two")
	settle(a, first)
	settle(a, second)
	shows(t, a, "Password for this server", "User: app")
	if a.conns["two"].running() || a.conns["two"].opening {
		t.Error("the second run does not end")
	}
	typeText(a, secret)
	send(a, "enter")
	if a.conns["one"].running() || a.dialog != nil || !s.ran("DO 1") {
		t.Error(screen(a))
	}
}

// The password of the old values can be only in memory.
func TestTestReadsMemory(t *testing.T) {
	s, other := newServer(t, secret), newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	a.passwords[db.SecretKey(s.config("app"))] = secret
	send(a, "ctrl+t", "e")
	setField(a, fPort, other.port)
	send(a, "ctrl+t")
	shows(t, a, "Connected")
	if other.got() != secret || s.got() != "" {
		t.Error(other.got(), s.got())
	}
	stored(t, s.config("app"), "")
}

// An old password comes in memory while the question is open. The typed one
// that the server accepts takes its place.
func TestTypedPasswordWins(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	key := db.SecretKey(s.config("app"))
	send(a, "f5")
	shows(t, a, "Password for this server")
	a.Update(storeMsg{keepText, key, "old"})
	if a.passwords[key] != "old" {
		t.Fatal(a.passwords)
	}
	typeText(a, secret)
	send(a, "enter")
	if !s.ran("DO 1") || a.passwords[key] != secret {
		t.Error(a.passwords)
	}
	stored(t, s.config("app"), secret)
}

// "one" moves to the place of "two". The password of "two" is only in memory.
func TestMoveKeepsPasswordInMemory(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app")+s.toml("two", "bob"))
	app, bob := s.config("app"), s.config("bob")
	db.SetPassword(app, "wrong")
	a.passwords[db.SecretKey(app)] = "wrong"
	a.passwords[db.SecretKey(bob)] = secret
	editUser(a, "home", "bob")
	if len(a.passwords) != 1 || a.passwords[db.SecretKey(bob)] != secret {
		t.Error(a.passwords)
	}
	stored(t, app, "")
	stored(t, bob, "")
	send(a, "alt+1", "enter")
	shows(t, a, "No tables")
}

// A file that a user wrote by hand can have a password in the host.
func TestHostWithPassword(t *testing.T) {
	const host = "postgres://app:hidden-pw@db.example:5432/shop"
	for _, driver := range []string{"postgres", "mysql"} {
		a := connApp(t, fmt.Sprintf("[[connection]]\nname = \"shop\"\ndriver = %q\nhost = %q\nuser = \"app\"\ndatabase = \"shop\"\n", driver, host))
		send(a, "ctrl+t", "enter", "alt+3", "f5")
		if a.dialog != nil {
			t.Fatal("the app asks for a password", screen(a))
		}
		shows(t, a, "The host is not valid")
		hides(t, a, "hidden-pw", "db.example")
		send(a, "alt+1", "enter")
		hides(t, a, "hidden-pw", "db.example")
		// The user can correct it.
		send(a, "ctrl+t", "e")
		if a.dialog == nil || a.dialog.form == nil {
			t.Fatal(screen(a))
		}
		a.dialog.form.at = fHost
		clearField(a)
		typeText(a, "127.0.0.1")
		send(a, "enter")
		if c, _ := a.w.Find("shop"); c.Host != "127.0.0.1" {
			t.Error(c.Host, screen(a))
		}
	}
}
