package ui

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
)

// exportApp has runApp with more tables in "local": "big" with 1500 rows, a view
// that has an error at row 300, and a view that does not end.
func exportApp(t *testing.T) *App {
	t.Helper()
	a := runApp(t, map[string]string{"q.sql": ""}, "q.sql")
	pool, err := sql.Open("sqlite", filepath.Join(a.w.Root, "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	const series = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n"
	for _, s := range []string{
		"CREATE TABLE big (id INTEGER PRIMARY KEY, note TEXT)",
		series + " WHERE i < 1500) INSERT INTO big SELECT i, 'n' || i FROM n",
		"CREATE VIEW late AS SELECT CASE WHEN id < 300 THEN id ELSE abs(-9223372036854775807 - 1) END AS v FROM big",
		"CREATE VIEW endless AS " + series + ") SELECT i FROM n",
	} {
		if _, err := pool.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	send(a, "alt+2", "enter", "alt+4")
	return a
}

// toPath presses x, picks the format and replaces the suggested path.
func toPath(a *App, format, path string) {
	send(a, "x")
	if format == "json" {
		send(a, "down")
	}
	send(a, "enter")
	if path != "" {
		a.dialog.value = ""
		paste(a, path)
	}
}

func file(t *testing.T, a *App, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(a.w.Root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func noTemp(t *testing.T, a *App) {
	t.Helper()
	if temps, _ := filepath.Glob(filepath.Join(a.w.Root, ".dbterm-*.tmp")); len(temps) > 0 {
		t.Errorf("temporary files %q", temps)
	}
}

func records(t *testing.T, a *App, name string) [][]string {
	t.Helper()
	out, err := csv.NewReader(strings.NewReader(file(t, a, name))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const users = "id,name\n1,Asha\n2,Ravi\n3,Mei\n"

func TestExportResult(t *testing.T) {
	a := exportApp(t)
	send(a, "x")
	shows(t, a, "There is nothing to export")
	execute(a, "DELETE FROM log")
	send(a, "x")
	shows(t, a, "There is nothing to export")
	execute(a, "SELECT * FROM users")

	send(a, "x")
	shows(t, a, "Export", "Connection: local (sqlite)", "Export: 3 rows of the result", "SQL: SELECT * FROM users", "CSV", "JSON")
	send(a, "enter")
	if a.dialog == nil || a.dialog.value != "result.csv" {
		t.Fatalf("dialog %+v", a.dialog)
	}
	shows(t, a, "Connection: local (sqlite)", "Export: 3 rows of the result")
	send(a, "enter")
	shows(t, a, "Exported 3 rows to", "result.csv")
	if got := file(t, a, "result.csv"); got != users {
		t.Errorf("got %q", got)
	}

	// An existing file asks, and the default is no.
	write(t, filepath.Join(a.w.Root, "result.csv"), "old")
	toPath(a, "csv", "")
	send(a, "enter")
	if !strings.Contains(dialogText(a), "Replace") {
		t.Fatalf("question %q", dialogText(a))
	}
	send(a, "enter")
	if got := file(t, a, "result.csv"); got != "old" || a.dialog != nil {
		t.Errorf("got %q", got)
	}
	toPath(a, "csv", "")
	send(a, "enter", "y")
	if got := file(t, a, "result.csv"); got != users {
		t.Errorf("got %q", got)
	}

	toPath(a, "json", "")
	if a.dialog.value != "result.json" {
		t.Errorf("path %q", a.dialog.value)
	}
	// An absolute path, and a folder that is new.
	abs := filepath.Join(t.TempDir(), "new", "u.json")
	a.dialog.value = abs
	send(a, "enter")
	var got []map[string]string
	data, err := os.ReadFile(abs)
	if err == nil {
		err = json.Unmarshal(data, &got)
	}
	if err != nil || len(got) != 3 || got[2]["name"] != "Mei" {
		t.Errorf("%v %v", got, err)
	}

	toPath(a, "csv", ".dbterm")
	send(a, "enter")
	shows(t, a, "is a folder")
	toPath(a, "csv", "local.db/x.csv") // a file is not a folder
	send(a, "enter")
	shows(t, a, "Export failed")
	noTemp(t, a)
}

func TestExportMore(t *testing.T) {
	a := exportApp(t)
	execute(a, "SELECT id FROM big ORDER BY id")
	send(a, "x")
	shows(t, a, "all rows of the SELECT. The app runs it again.")
	send(a, "esc")
	toPath(a, "csv", "")
	send(a, "enter")
	shows(t, a, "Exported 1500 rows", "first 1000 rows") // the result stays
	if got := records(t, a, "result.csv"); len(got) != 1501 || got[1500][0] != "1500" {
		t.Errorf("%d records", len(got))
	}

	// A statement that is not a SELECT does not run again.
	execute(a, "WITH a AS (SELECT id FROM big ORDER BY id) SELECT id FROM a")
	toPath(a, "csv", "with.csv")
	shows(t, a, "Only the first 1000 rows are available")
	send(a, "enter")
	if got := records(t, a, "with.csv"); len(got) != 1001 {
		t.Errorf("%d records", len(got))
	}
	execute(a, "DELETE FROM big WHERE id > 100 RETURNING id")
	toPath(a, "csv", "del.csv")
	shows(t, a, "Only the first 1000 rows are available")
	send(a, "enter")
	if got := records(t, a, "del.csv"); len(got) != 1001 || inDB(t, a, "local", "SELECT count(*) FROM big") != "100" {
		t.Errorf("%d records", len(got))
	}
	noTemp(t, a)
}

func TestExportTable(t *testing.T) {
	a := exportApp(t)
	rows(a, "big")
	edit(a, 0, 1, "mine")
	send(a, "x")
	shows(t, a, "Export: all rows of the table", "Table: big", "The changes that are not written are not in the export.")
	send(a, "esc")
	toPath(a, "csv", "")
	if a.dialog.value != "big.csv" {
		t.Errorf("path %q", a.dialog.value)
	}
	send(a, "enter")
	got := records(t, a, "big.csv")
	if len(got) != 1501 || got[1][1] != "n1" || changes(a) != 1 {
		t.Errorf("%d records, %q, %d changes", len(got), got[1], changes(a))
	}
	send(a, "u")

	// An error keeps the old file.
	write(t, filepath.Join(a.w.Root, "late.csv"), "old")
	rows(a, "late")
	toPath(a, "csv", "")
	send(a, "enter", "y")
	shows(t, a, "Export failed", "overflow")
	if got := file(t, a, "late.csv"); got != "old" {
		t.Errorf("got %q", got)
	}
	noTemp(t, a)
}

// startExport presses enter in the path dialog, and waits until the export
// writes its file.
func startExport(t *testing.T, a *App) chan tea.Msg {
	t.Helper()
	_, cmd := a.Update(keyMsg("enter"))
	c := background(cmd)
	waitFor(t, "temporary file", func() bool {
		temps, _ := filepath.Glob(filepath.Join(a.w.Root, ".dbterm-*.tmp"))
		if len(temps) != 1 {
			return false
		}
		info, err := os.Stat(temps[0])
		return err == nil && info.Size() > 0
	})
	return c
}

func TestExportCancelAndQuit(t *testing.T) {
	a := exportApp(t)
	write(t, filepath.Join(a.w.Root, "endless.csv"), "old")
	rows(a, "endless")
	toPath(a, "csv", "")
	send(a, "enter") // the question to replace
	a.dialog.onYes = true
	c := startExport(t, a)
	shows(t, a, "running")
	send(a, "x")
	shows(t, a, "An export is already running")
	send(a, "alt+x")
	finish(t, a, c)
	shows(t, a, "Export cancelled. No file is written.")
	hides(t, a, "running")
	if got := file(t, a, "endless.csv"); got != "old" {
		t.Errorf("got %q", got)
	}
	noTemp(t, a)

	// The SELECT runs in the session, so it is a run for the other keys.
	execute(a, "SELECT i FROM endless")
	toPath(a, "csv", "all.csv")
	c = startExport(t, a)
	shows(t, a, "running", "first 1000 rows")
	send(a, "alt+3", "f5")
	shows(t, a, busyText)
	send(a, "ctrl+q")
	if !strings.Contains(dialogText(a), "The export on local will stop.") {
		t.Errorf("question %q", dialogText(a))
	}
	send(a, "n", "alt+4", "esc")
	finish(t, a, c)
	shows(t, a, "Export cancelled")
	if _, err := os.Stat(filepath.Join(a.w.Root, "all.csv")); !os.IsNotExist(err) {
		t.Error("the file exists", err)
	}
	execute(a, "SELECT 'next'")
	shows(t, a, "next")

	// A quit waits until the temporary file is gone.
	execute(a, "SELECT i FROM endless")
	toPath(a, "json", "")
	c = startExport(t, a)
	done := make(chan struct{})
	go func() { <-c; close(done) }()
	send(a, "ctrl+q")
	if !send(a, "y") {
		t.Error("no quit")
	}
	noTemp(t, a)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the export does not end")
	}
}

func TestStructure(t *testing.T) {
	a := exportApp(t)
	pool, err := openPool(a, "local")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	long := strings.Repeat("wide界", 30)
	for _, s := range []string{
		"CREATE TABLE p (a INTEGER, b TEXT, PRIMARY KEY (b, a))",
		"CREATE TABLE \"zz\ncc\" (id INTEGER PRIMARY KEY, a INTEGER NOT NULL, b TEXT DEFAULT 'x\x1by', " +
			"\"" + long + "\" TEXT, FOREIGN KEY (b, a) REFERENCES p)",
		"CREATE UNIQUE INDEX ab ON \"zz\ncc\" (a, b)",
	} {
		if _, err := pool.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	settle(a, a.loadTables("local"))
	send(a, "alt+2")
	to := func(name string) {
		t.Helper()
		s := &a.view().schema
		for i, n := range s.rows() {
			if n.table != nil && n.table.Name == name {
				s.cursor = i
				return
			}
		}
		t.Fatal("no table ", name)
	}
	check := func(want ...string) {
		t.Helper()
		var text strings.Builder
		for range 4 {
			got := screen(a)
			text.WriteString(got)
			for _, line := range strings.Split(got, "\n") {
				if w := widths.StringWidth(strings.TrimLeft(line, " ")); line != "" && w != 78 {
					t.Errorf("width %d: %q", w, line)
				}
			}
			if strings.ContainsAny(got, "\x1b\t") {
				t.Errorf("control characters in %q", got)
			}
			send(a, "pgdown")
		}
		for _, w := range want {
			if !strings.Contains(text.String(), w) {
				t.Errorf("no %q in\n%s", w, text.String())
			}
		}
		send(a, "esc")
	}
	to("zz\ncc")
	send(a, "i")
	if a.dialog == nil {
		t.Fatal("no dialog")
	}
	check("Structure of zz↵cc", "Connection: local (sqlite)", "Table: zz↵cc",
		"id  INTEGER, null, key 1", "a  INTEGER, not null", "b  TEXT, null, default 'x␛y'",
		"Indexes", "ab (a, b) unique", "Foreign keys", "(b, a) → p (b, a)")
	to("late")
	send(a, "i")
	check("View: late", "v  ", "Indexes", "none")

	// A late answer does not open the dialog after a different key.
	to("users")
	_, cmd := a.Update(keyMsg("i"))
	send(a, "up")
	settle(a, cmd)
	if a.dialog != nil {
		t.Error("a late dialog")
	}
	shows(t, a, "Press i again")

	// The table view has the same key.
	rows(a, "big")
	send(a, "i")
	check("Table: big", "note  TEXT, null")
	// A table that is gone.
	to("users")
	if _, err := pool.Exec("DROP TABLE users"); err != nil {
		t.Fatal(err)
	}
	a.focus = schemaID
	send(a, "i")
	if a.dialog != nil {
		t.Error("a dialog")
	}
	a.Update(tea.WindowSizeMsg{Width: 200, Height: 30})
	shows(t, a, "Cannot read the structure of users")
}

func TestExportLate(t *testing.T) {
	a := exportApp(t)
	execute(a, "SELECT * FROM users")
	toPath(a, "csv", "")
	_, cmd := a.Update(keyMsg("enter"))
	// The result changes before the export writes.
	execute(a, "SELECT "+strconv.Itoa(7)+" AS other")
	settle(a, cmd)
	shows(t, a, "other")
	if got := file(t, a, "result.csv"); got != users {
		t.Errorf("got %q", got)
	}
}

// testJob is a job that writes the text "new". after runs after the text.
func testJob(a *App, session bool, after func()) exportJob {
	return exportJob{conn: "local", state: a.view(), session: session,
		write: func(_ context.Context, w io.Writer, _ string) (int64, error) {
			_, err := io.WriteString(w, "new")
			if after != nil {
				after()
			}
			return 1, err
		}}
}

func TestExportGuards(t *testing.T) {
	a := exportApp(t)
	s := a.view()
	path := filepath.Join(a.w.Root, "g.csv")
	refused := func(job exportJob, want string) {
		t.Helper()
		a.msg = ""
		if cmd := a.startExport(job, "csv", path, false); cmd != nil {
			settle(a, cmd)
			t.Error("the export started: " + want)
		}
		shows(t, a, want)
	}
	execute(a, "SELECT 1")
	s.run.done = false
	refused(testJob(a, true, nil), busyText)
	s.run.done = true
	s.write = &activeWrite{func() {}}
	refused(testJob(a, true, nil), writingText)
	s.write = nil
	s.ask = &tableAsk{cancel: func() {}}
	refused(testJob(a, true, nil), "reads the definition of the table")
	s.ask = nil
	gone := testJob(a, false, nil)
	gone.state = &connState{}
	refused(gone, "The connection is gone. No file is written.")

	// No edit key and no write during a session export.
	execute(a, "SELECT id, note FROM big")
	s.export = &activeExport{cancel: func() {}, session: true}
	send(a, "e")
	shows(t, a, "Not editable: the export is still running")
	s.export = nil
	edit(a, 0, 1, "mine")
	s.export = &activeExport{cancel: func() {}, session: true}
	send(a, "w")
	shows(t, a, busyText)
	if a.dialog != nil {
		t.Error("the app asks for a write")
		a.dialog = nil
	}
	// No connection edit during an export.
	s.export.session = false
	if got := a.busy("local"); got != "local has an active export" {
		t.Errorf("busy %q", got)
	}
	s.export = nil
	send(a, "u")
}

func TestExportKeepsFile(t *testing.T) {
	a := exportApp(t)
	path := filepath.Join(a.w.Root, "g.csv")
	// The file appears during the export.
	settle(a, a.startExport(testJob(a, false, func() { write(t, path, "other") }), "csv", path, false))
	shows(t, a, "Export failed", "The file exists now")
	if got := file(t, a, "g.csv"); got != "other" {
		t.Errorf("got %q", got)
	}
	// A cancel after the last row.
	s := a.view()
	settle(a, a.startExport(testJob(a, false, func() { s.export.cancel() }), "csv", path, true))
	shows(t, a, "Export cancelled. No file is written.")
	if got := file(t, a, "g.csv"); got != "other" {
		t.Errorf("got %q", got)
	}
	a.temp = nil
	noTemp(t, a)
}

// The file can have private data.
func TestExportMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no file modes")
	}
	a := exportApp(t)
	path := filepath.Join(a.w.Root, "g.csv")
	for _, replace := range []bool{false, true} {
		settle(a, a.startExport(testJob(a, false, nil), "csv", path, replace))
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%v %v", info.Mode(), err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExportEarlierResult(t *testing.T) {
	a := exportApp(t)
	execute(a, "SELECT id FROM big; SELECT 1")
	send(a, "[")
	toPath(a, "csv", "")
	shows(t, a, "1000 rows of the result", "Only the first 1000 rows are available")
	send(a, "enter")
	if got := records(t, a, "result.csv"); len(got) != 1001 {
		t.Errorf("%d records", len(got))
	}
}

func TestExportDates(t *testing.T) {
	a := exportApp(t)
	const text = "Dates have the format of the app, not the stored text."
	execute(a, "CREATE TABLE d (at DATETIME)")
	execute(a, "INSERT INTO d VALUES ('2024-01-02T03:04:05Z')")
	execute(a, "SELECT at FROM d")
	send(a, "x")
	shows(t, a, text)
	send(a, "esc")
	execute(a, "SELECT id FROM big")
	send(a, "x")
	hides(t, a, text)
	send(a, "esc")
	rows(a, "d") // the table view has the stored text
	toPath(a, "csv", "")
	hides(t, a, text)
	send(a, "enter")
	if got := file(t, a, "d.csv"); got != "at\n2024-01-02T03:04:05Z\n" {
		t.Errorf("got %q", got)
	}
}

// alt+x stops one thing for each key.
func TestCancelOneThing(t *testing.T) {
	a := exportApp(t)
	stopped := false
	a.tab().SetText(slow)
	a.focus = editorID
	_, cmd := a.Update(keyMsg("f5"))
	run := background(cmd)
	a.view().export = &activeExport{cancel: func() { stopped = true }}
	send(a, "alt+x")
	if stopped {
		t.Error("alt+x stopped the run and the export")
	}
	finish(t, a, run)
	send(a, "alt+x")
	if !stopped {
		t.Error("the export did not stop")
	}
	shows(t, a, "Stopping the export")
	a.exported(exportedMsg{conn: "local", state: a.view(), err: context.Canceled})
	shows(t, a, "Export cancelled. No file is written.")
	hides(t, a, "Stopping the export")
}

// cancelError is a cancel with a text, as db returns it.
type cancelError string

func (e cancelError) Error() string { return string(e) }
func (e cancelError) Is(target error) bool {
	return target == context.Canceled || target.Error() == string(e)
}

func TestExportCancelText(t *testing.T) {
	a := exportApp(t)
	a.Update(keyMsg("alt+4"))
	for _, c := range []struct{ err, want string }{
		{db.ErrMayHaveChanged.Error(), "No file is written. The statement may have changed data. Check it first."},
		{"Cancelled. Session restarted. Open transaction is lost.", "No file is written. Session restarted. Open transaction is lost."},
	} {
		a.msg = ""
		a.exported(exportedMsg{conn: "local", state: a.view(), err: cancelError(c.err)})
		if want := "Export cancelled. " + c.want; a.msg != want {
			t.Errorf("got %q", a.msg)
		}
	}
}

func TestExportOverDatabase(t *testing.T) {
	a := exportApp(t)
	execute(a, "SELECT 1")
	temp := filepath.Join(t.TempDir(), "temp.db")
	write(t, temp, "temp")
	link := filepath.Join(a.w.Root, "link.csv")
	if err := os.Link(filepath.Join(a.w.Root, "other.db"), link); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"local.db", "other.db", "link.csv", ".dbterm/workspace.toml", temp} {
		toPath(a, "csv", target)
		if target == temp { // the current connection, if it is open
			other := a.w.Connections[0]
			other.Name, other.Path = "temp", temp
			a.temp = &other
		}
		a.msg = ""
		send(a, "enter")
		if a.dialog != nil {
			t.Error("a question for " + target)
			a.dialog = nil
		}
		shows(t, a, "Choose a different file")
	}
	if got, err := os.ReadFile(temp); err != nil || string(got) != "temp" {
		t.Errorf("%q %v", got, err)
	}
	a.temp = nil
	noTemp(t, a)
}

func TestExportDatesCancelMany(t *testing.T) {
	a := exportApp(t)
	execute(a, "CREATE TABLE d (id INTEGER PRIMARY KEY, at DATETIME)")
	execute(a, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 20000) "+
		"INSERT INTO d SELECT i, '2024-01-02T03:04:05Z' FROM n")
	execute(a, "SELECT at, id FROM d ORDER BY at, id")
	for i := range 40 {
		toPath(a, "csv", "d"+strconv.Itoa(i)+".csv")
		_, cmd := a.Update(keyMsg("enter"))
		c := background(cmd)
		time.Sleep(time.Duration(i) * time.Millisecond)
		send(a, "alt+x")
		finish(t, a, c)
		noTemp(t, a)
	}
}
