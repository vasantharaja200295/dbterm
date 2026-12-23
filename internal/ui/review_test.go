package ui

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"dbterm/internal/db"
)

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

func TestRolledBackText(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "BEGIN; INSERT INTO log " + sqliteSlowRows}, "q.sql")
	send(a, "alt+2", "enter", "alt+3")
	_, cmd := a.Update(keyMsg("f5"))
	run := background(cmd)
	time.Sleep(200 * time.Millisecond)
	send(a, "alt+x")
	finish(t, a, run)
	shows(t, a, "2/2", "Cancelled. The open transaction is rolled back.")
}
