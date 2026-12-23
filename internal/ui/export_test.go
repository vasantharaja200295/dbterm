package ui

import (
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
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
