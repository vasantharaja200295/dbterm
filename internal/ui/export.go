package ui

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/mdb"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

const (
	exportingText  = "An export is already running. Press alt+x to cancel it."
	stopExportText = "Stopping the export…"
)

// activeExport is an export that did not end yet.
type activeExport struct {
	cancel context.CancelFunc
	// session tells that the export runs a SELECT in the session of the user,
	// so it follows the rules of a run.
	session bool
}

// exporting tells if an export uses the session of the user.
func (s *connState) exporting() bool { return s != nil && s.export != nil && s.export.session }

// exportJob is what an export writes. It is fixed at the key press.
type exportJob struct {
	conn    string
	state   *connState
	name    string   // the suggested file name, without the extension
	info    []string // the connection and what is exported
	session bool
	write   func(ctx context.Context, w io.Writer, format string) (int64, error)

	unit    string         // what the export counts; "" means row
	formats []exportFormat // nil means CSV and JSON
	fields  *exportFields  // the user can pick the fields; can be nil
}

type exportFormat struct{ label, format, ext string }

// exportFields are the names that the user wants. No names means all.
type exportFields struct{ known, names []string }

// exportedMsg is the end of an export.
type exportedMsg struct {
	conn  string
	state *connState
	path  string
	unit  string
	rows  int64
	err   error
}

// exportJob returns what the Results panel shows, or false if it has no result
// with columns.
func (a *App) exportJob(c shownConn) (exportJob, bool) {
	s, res := c.state, c.state.grid.res
	table := s.table.name != ""
	if s.docs != nil && !table && len(s.docs.docs) > 0 && res.Err == nil {
		docs := s.docs.docs
		j := exportJob{conn: c.Name, state: s, name: "result", unit: "document", formats: docFormats, info: []string{"Export: " + count(len(docs), "document") + " of the result"}}
		if res.More {
			j.info = append(j.info, "The result has more documents. Open the collection to export all of them.")
		}
		j.write = func(ctx context.Context, w io.Writer, format string) (int64, error) {
			return mdb.WriteDocs(w, format, nil, func(f func(bson.D) error) error {
				for _, d := range docs {
					if err := errors.Join(ctx.Err(), f(d)); err != nil {
						return err
					}
				}
				return nil
			})
		}
		return j, true
	}
	if len(res.Columns) == 0 || !table && (s.run == nil || s.run.at < 0 || !res.HasRows || res.Err != nil) {
		return exportJob{}, false
	}
	// Each name has its own line, so it cannot hide a different one.
	line := func(name, value string) string {
		return cut(name+cleanCell(head(value, a.width)), min(a.width-4, 70))
	}
	j := exportJob{conn: c.Name, state: s, name: "result",
		info: []string{line("Connection: ", c.Name+" ("+c.Driver+")")}}
	d := s.db
	sql := strings.Join(strings.Fields(head(sqltext.TrimComments(dialectOf(c.Connection), res.SQL), a.width)), " ")
	switch {
	case table:
		t := s.table.t
		j.name = fileName(t.Name)
		j.info = append(j.info, "Export: all rows of the table", line("Table: ", qualified(t)))
		j.write = func(ctx context.Context, w io.Writer, format string) (int64, error) {
			return d.ExportTable(ctx, w, format, t)
		}
	// A later statement can change what a name means, so only the last SELECT
	// runs again.
	case res.More && s.lastResult() && sqltext.FirstKeyword(dialectOf(c.Connection), res.SQL) == "SELECT":
		j.session = true
		j.info = append(j.info, "Export: all rows of the SELECT. The app runs it again.", line("SQL: ", sql))
		j.write = func(ctx context.Context, w io.Writer, format string) (int64, error) {
			return d.Export(ctx, w, format, res.SQL)
		}
	default:
		j.info = append(j.info, "Export: "+count(len(res.Rows), "row")+" of the result", line("SQL: ", sql))
		if res.More {
			j.info = append(j.info, "Only the first "+count(len(res.Rows), "row")+" are available")
		}
		if res.AppDates {
			j.info = append(j.info, "Dates have the format of the app, not the stored text.")
		}
		j.write = func(ctx context.Context, w io.Writer, format string) (n int64, err error) {
			err = db.WriteRows(w, format, res.Columns, func(yield func([]db.Cell) bool) {
				for _, row := range res.Rows {
					if ctx.Err() != nil || !yield(row) {
						return
					}
					n++
				}
			})
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			return n, err
		}
	}
	if s.grid.pending.Count() > 0 {
		j.info = append(j.info, "The changes that are not written are not in the export.")
	}
	return j, true
}

func qualified(t db.Table) string {
	if t.Schema != "" {
		return t.Schema + "." + t.Name
	}
	return t.Name
}

// fileName makes a name that all file systems permit.
func fileName(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, cleanCell(head(s, 60)))
	if strings.Trim(s, ". ") == "" {
		return "result"
	}
	return s
}

// askExport handles x: it asks for the format, and then for the path.
func (a *App) askExport() {
	c := a.shown()
	if c.state.export != nil {
		a.note(exportingText)
		return
	}
	j, ok := a.exportJob(c)
	if !ok {
		a.note("There is nothing to export")
		return
	}
	a.askFormat(j)
}

// askFormat asks for the format of an export, then for the fields if the user
// can pick them, and then for the path.
func (a *App) askFormat(j exportJob) {
	if j.state.export != nil {
		a.note(exportingText)
		return
	}
	formats := j.formats
	if formats == nil {
		formats = []exportFormat{{"CSV", "csv", "csv"}, {"JSON", "json", "json"}}
	}
	d := &dialog{title: "Export", question: strings.Join(j.info, "\n") + "\nFormat:"}
	for _, f := range formats {
		d.items = append(d.items, f.label)
	}
	d.pick = func(i int) tea.Cmd {
		f := formats[i]
		path := func() { a.askPath(j, f.format, j.name+"."+f.ext) }
		if j.fields == nil {
			path()
			return nil
		}
		a.dialog = &dialog{title: "Export", question: "Fields:", items: []string{"All fields", "Pick the fields"}, pick: func(i int) tea.Cmd {
			if i == 0 {
				path()
				return nil
			}
			a.askText("Export", "Fields, with a comma between them. A field in a document is a.b", strings.Join(j.fields.known, ", "), func(value string) tea.Cmd {
				for name := range strings.SplitSeq(value, ",") {
					if name = strings.TrimSpace(name); name != "" {
						j.fields.names = append(j.fields.names, name)
					}
				}
				path()
				return nil
			})
			return nil
		}}
		return nil
	}
	a.dialog = d
}

func (a *App) askPath(j exportJob, format, path string) {
	question := strings.Join(j.info, "\n") + "\nPath, from the workspace folder:"
	a.dialog = &dialog{title: "Export", question: question, value: path,
		done: func(value string) tea.Cmd { return a.exportTo(j, format, strings.TrimSpace(value)) }}
}

// exportTo checks the path, and asks before it replaces a file.
func (a *App) exportTo(j exportJob, format, value string) tea.Cmd {
	if value == "" {
		a.note("The export needs a path")
		return nil
	}
	path := filepath.FromSlash(value)
	// A path with a drive or a leading separator is not in the workspace.
	if !filepath.IsAbs(path) && filepath.VolumeName(path) == "" && !strings.HasPrefix(path, string(filepath.Separator)) {
		path = filepath.Join(a.w.Root, path)
	}
	info, err := os.Stat(path)
	if err == nil && info.IsDir() {
		a.note(cutLeft(cleanCell(path), max(a.width-30, 20)) + " is a folder")
		return nil
	}
	if a.ownFile(path, info) {
		a.note("The app uses this file. Choose a different file.")
		return nil
	}
	if _, err := os.Lstat(path); err != nil {
		return a.startExport(j, format, path, false)
	}
	a.ask("The file exists. Replace it?\n"+cutLeft(cleanCell(path), min(a.width-4, 70)),
		func() tea.Cmd { return a.startExport(j, format, path, true) })
	return nil
}

// ownFile tells if path is a database of a SQLite connection, or the file
// with the connections. info is the file at path, or nil.
func (a *App) ownFile(path string, info os.FileInfo) bool {
	own := []string{a.w.File(), workspace.OldFile(a.w.Root)}
	connections := a.w.Connections
	if a.temp != nil {
		connections = append(slices.Clip(connections), *a.temp)
	}
	for _, c := range connections {
		if c.Driver == "sqlite" {
			own = append(own, a.config(c).Path)
		}
	}
	return slices.ContainsFunc(own, func(file string) bool {
		if filepath.Clean(file) == filepath.Clean(path) {
			return true
		}
		other, err := os.Stat(file)
		return err == nil && info != nil && os.SameFile(info, other)
	})
}

func (a *App) startExport(j exportJob, format, path string, replace bool) tea.Cmd {
	s := j.state
	switch {
	case a.quitting:
		return nil
	case a.conns[j.conn] != s:
		a.note("The connection is gone. No file is written.")
		return nil
	case s.export != nil:
		a.note(exportingText)
		return nil
	case j.session && s.running():
		a.note(busyText)
		return nil
	case j.session && s.write != nil:
		a.note(writingText)
		return nil
	case j.session && s.ask != nil:
		a.note("The app reads the definition of the table. Export again.")
		return nil
	}
	ctx, cancel := context.WithCancel(a.ctx)
	s.export = &activeExport{cancel, j.session}
	a.writes.Add(1) // a quit waits until the temporary file is gone
	return func() tea.Msg {
		defer a.writes.Done()
		defer cancel()
		m := exportedMsg{conn: j.conn, state: s, path: path, unit: cmp.Or(j.unit, "row")}
		// The file can have private data, so only the user can read it.
		m.err = workspace.Replace(path, 0o600, func(w io.Writer) (err error) {
			if m.rows, err = j.write(ctx, w, format); err != nil {
				return err
			}
			if _, err := os.Lstat(path); err == nil && !replace {
				return errors.New("The file exists now. Export again to replace it")
			}
			return ctx.Err() // a late cancel keeps the old file
		})
		return m
	}
}

func (a *App) exported(m exportedMsg) {
	m.state.export = nil
	a.drop(stopExportText)
	a.drop(stopText("export", m.conn))
	where := ""
	if a.conns[m.conn] != m.state || m.conn != a.current() {
		where = m.conn + ": "
	}
	var onPath *fs.PathError
	var onLink *os.LinkError
	switch {
	case m.err == nil:
		a.note(where + "Exported " + count(int(m.rows), m.unit) + " to " + cutLeft(cleanCell(m.path), max(a.width-40, 20)))
	case errors.Is(m.err, context.Canceled):
		text := "Export cancelled. No file is written."
		// The rest tells about a lost session or about changed data.
		if rest, ok := strings.CutPrefix(m.err.Error(), "Cancelled. "); ok {
			text += " " + rest
		}
		a.note(where + text)
	case errors.As(m.err, &onPath) || errors.As(m.err, &onLink): // without the temporary name
		a.note(where + "Export failed: " + reason(m.err))
	default:
		a.note(where + "Export failed: " + m.err.Error())
	}
}
