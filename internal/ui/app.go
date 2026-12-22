// Package ui is the screen of dbterm.
package ui

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"dbterm/internal/db"
	"dbterm/internal/workspace"
)

const (
	minWidth, minHeight = 80, 20
	closeLimit          = 3 * time.Second

	bold    = "\x1b[1m"
	dim     = "\x1b[2m"
	reverse = "\x1b[7m"
	accent  = "\x1b[36m"
	reset   = "\x1b[m"
)

type panelID int

const (
	filesID panelID = iota
	schemaID
	editorID
	resultsID
	panelCount
)

// connState is all that the app knows about one connection. It stays until
// the end of the app, also after a failed connect.
type connState struct {
	db      *db.DB // nil if the connection is not open
	opening bool
	req     int

	schema    schemaPanel
	schemaOld bool // the open transaction changes the schema

	// The Results panel shows the table if table.name is set, or else the run.
	grid  grid
	table tableView
	run   *run // the last run, or nil
}

type connMsg struct {
	name string
	req  int
	db   *db.DB
	err  error
}

// App is the root model.
type App struct {
	w    *workspace.Workspace
	temp *workspace.Connection // the SQLite argument; never saved
	ctx  context.Context       // ends at quit
	stop context.CancelFunc

	width, height int
	focus         panelID
	conns         map[string]*connState
	req           int // the last request number
	quitting      bool

	files  filesPanel
	dialog *dialog

	choices map[string]string // the ctrl+t choice for each file, by choiceKey
	picked  string            // the last ctrl+t choice

	tabs   []*tab
	active int
	open   string // the file argument
	msg    string // a short message; the next key clears it
	inputs int    // counts keys, pastes and opens, to find a late file read
}

// New makes the app. openFile and sqlitePath can be "".
func New(w *workspace.Workspace, openFile, sqlitePath string) *App {
	widths = ansi.WcWidth // the start method of the renderer
	a := &App{w: w, conns: map[string]*connState{}, open: openFile}
	a.ctx, a.stop = context.WithCancel(context.Background())
	if openFile != "" {
		if rel, err := filepath.Rel(w.Root, openFile); err == nil {
			a.files.want = filepath.ToSlash(rel)
		}
	}
	if sqlitePath != "" {
		base := filepath.Base(sqlitePath)
		name := base
		for i := 2; ; i++ {
			if _, used := w.Find(name); !used {
				break
			}
			name = base + " (" + strconv.Itoa(i) + ")"
		}
		a.temp = &workspace.Connection{Name: name, Driver: "sqlite", Path: sqlitePath}
	}
	return a
}

// Init reads the file list and the file argument.
func (a *App) Init() tea.Cmd {
	if a.open == "" {
		return a.loadFiles()
	}
	return tea.Batch(a.loadFiles(), a.readFile(a.open, false))
}

func (a *App) next() int {
	a.req++
	return a.req
}

// current returns the name of the current connection, or "".
func (a *App) current() string {
	name, _ := a.connFor(a.tab())
	return name
}

// view returns the state of the current connection. The state is empty before
// the first use of the connection.
func (a *App) view() *connState { return a.shown().state }

const noteGap = " │ "

// note shows a message that can come at any time. A message that the user did
// not see yet stays after it.
func (a *App) note(s string) {
	if a.msg != "" {
		s += noteGap + a.msg
	}
	a.msg = s
}

// shownConn is the current connection in one draw. It has no name if there is
// no connection, or with an error.
type shownConn struct {
	workspace.Connection
	state *connState
	err   error
}

// shown reads the current connection. This builds the full text of the tab, so
// a draw does it one time.
func (a *App) shown() shownConn {
	name, err := a.connFor(a.tab())
	c, _ := a.lookup(name)
	s := a.conns[name]
	if s == nil {
		s = &connState{}
	}
	return shownConn{c, s, err}
}

func (a *App) lookup(name string) (workspace.Connection, bool) {
	if a.temp != nil && a.temp.Name == name {
		return *a.temp, true
	}
	return a.w.Find(name)
}

// conn returns the open database. On first use it returns nil and the command
// that opens it. It returns nil, nil while the connection opens.
func (a *App) conn(name string) (*db.DB, tea.Cmd) {
	s := a.conns[name]
	if s != nil && (s.db != nil || s.opening) {
		return s.db, nil
	}
	c, ok := a.lookup(name)
	if !ok {
		return nil, nil
	}
	if s == nil {
		s = &connState{}
		a.conns[name] = s
	}
	cfg := db.Config{Driver: c.Driver, Host: c.Host, Port: c.Port, User: c.User,
		Database: c.Database, Path: c.Path, TLS: c.TLS, ReadOnly: c.ReadOnly}
	if c.Driver == "sqlite" && c.Path != "" && !filepath.IsAbs(c.Path) {
		cfg.Path = filepath.Join(a.w.Root, filepath.FromSlash(c.Path))
	}
	req, ctx := a.next(), a.ctx
	s.req, s.opening = req, true
	s.schema.loading, s.schema.err = true, ""
	return nil, func() tea.Msg {
		d, err := db.Open(ctx, cfg, "")
		if err == nil && ctx.Err() != nil { // the app quits
			d.Close()
			d, err = nil, ctx.Err()
		}
		return connMsg{name, req, d, err}
	}
}

func (a *App) connected(m connMsg) tea.Cmd {
	s := a.conns[m.name]
	if a.quitting || s == nil || s.req != m.req {
		if m.db == nil {
			return nil
		}
		return func() tea.Msg { m.db.Close(); return nil }
	}
	s.opening = false
	waits := s.running() && !s.run.started
	if m.err != nil { // the next use tries again
		s.schema.loading, s.schema.err = false, m.err.Error()
		if waits {
			s.run.end(m.err)
			return a.runNews(s.run)
		}
		return nil
	}
	s.db = m.db
	if waits {
		return tea.Batch(s.run.start(s.db, a.w.MaxRows), a.loadTables(m.name))
	}
	return a.loadTables(m.name)
}

// quit closes the databases and then ends the program. A second ctrl+q ends it
// immediately.
func (a *App) quit() tea.Cmd {
	if a.quitting {
		return tea.Quit
	}
	a.quitting = true
	a.stop()
	var open []*db.DB
	for _, s := range a.conns {
		if s.db != nil {
			open = append(open, s.db)
		}
	}
	return func() tea.Msg {
		closed := make(chan struct{})
		go func() {
			for _, d := range open {
				d.Close()
			}
			close(closed)
		}()
		select {
		case <-closed:
		case <-time.After(closeLimit):
		}
		return tea.QuitMsg{}
	}
}

// Update handles one message.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		a.width, a.height = m.Width, m.Height
		a.resize()
	case tea.ModeReportMsg:
		a.followRenderer(m.Mode, m.Value)
	case tea.KeyPressMsg:
		cmd = a.key(m)
	case tea.PasteMsg:
		a.paste(m.Content)
	case openedMsg:
		a.opened(m)
	case clipMsg:
		switch {
		case m.err != nil:
			a.note("Cannot read the clipboard: " + m.err.Error())
		case slices.Contains(a.tabs, m.tab):
			if refused := m.tab.paste(m.text); refused != "" {
				a.note(refused)
			}
		}
	case forceSaveMsg:
		cmd = a.save(m.tab, true)
	case closeMsg:
		a.closeTab(m.tab)
	case quitMsg:
		cmd = a.quit()
	case connMsg:
		cmd = a.connected(m)
	case diskMsg:
		a.runFile(m)
	case startMsg:
		cmd = a.startRun(m.r)
	case runMsg:
		cmd = a.runNews(m.r)
	case filesMsg:
		a.filesLoaded(m)
	case tablesMsg:
		cmd = a.tablesLoaded(m)
	case detailMsg:
		a.detailLoaded(m)
	case pageMsg:
		a.pageLoaded(m)
	}
	return a, cmd
}

func (a *App) small() bool { return a.width < minWidth || a.height < minHeight }

// key handles all keys. The order is: dialog, app keys, keys of the panel.
func (a *App) key(m tea.KeyPressMsg) tea.Cmd {
	k := m.String()
	// A small window shows no panel and no dialog, so only quit works.
	if k != "ctrl+q" && (a.quitting || a.width > 0 && a.small()) {
		return nil
	}
	a.inputs++
	if a.dialog != nil { // it hides the message, so keep that
		return a.dialogKey(m)
	}
	a.msg = ""
	switch k {
	case "ctrl+q":
		return a.askQuit()
	case "f6":
		a.focus = (a.focus + 1) % panelCount
	case "alt+1", "alt+2", "alt+3", "alt+4":
		a.focus = panelID(k[len(k)-1] - '1')
	case "ctrl+n":
		a.askName("", "")
	case "ctrl+s":
		if t := a.tab(); t != nil {
			return a.save(t, false)
		}
	case "alt+w":
		a.askClose()
	case "alt+x":
		return a.cancelRun()
	case "ctrl+t":
		a.askConn()
	case "ctrl+pgup", "ctrl+pgdown":
		if n := len(a.tabs); n > 0 {
			step := 1
			if k == "ctrl+pgup" {
				step = n - 1
			}
			a.active = (a.active + step) % n
		}
	default:
		switch a.focus {
		case filesID:
			return a.filesKey(k)
		case schemaID:
			return a.schemaKey(k)
		case editorID:
			return a.editorKey(m)
		case resultsID:
			return a.resultsKey(k)
		}
	}
	return nil
}

// paste handles a paste from the terminal.
func (a *App) paste(s string) {
	a.inputs++
	switch {
	case a.quitting || a.width > 0 && a.small():
	case a.dialog != nil:
		if a.dialog.done != nil {
			a.dialog.value += cleanCell(strings.TrimSpace(s))
		}
	case a.focus == editorID && a.tab() != nil:
		a.msg = a.tab().paste(s)
	}
}

// layout returns the outer sizes of the panels.
func (a *App) layout() (leftW, filesH, schemaH, rightW, editorH, resultsH int) {
	body := a.height - 1 // the status bar
	leftW = min(max(a.width/4, 24), 40)
	filesH = body / 2
	editorH = body * 2 / 5
	return leftW, filesH, body - filesH, a.width - leftW, editorH, body - editorH
}

// View draws the screen.
func (a *App) View() tea.View {
	v := tea.NewView(a.render())
	v.AltScreen = true
	return v
}

func (a *App) render() string {
	switch {
	case a.width == 0:
		return ""
	case a.small():
		if reasons := a.quitReasons(); len(reasons) > 0 {
			return fit("Make the window larger (80 x 20 or more). "+reasons[0], a.width)
		}
		return fit("Make the window larger (80 x 20 or more). ctrl+q quits.", a.width)
	case a.dialog != nil:
		return a.dialog.view(a.width, a.height)
	}
	leftW, filesH, schemaH, rightW, editorH, resultsH := a.layout()
	c := a.shown()
	box := func(id panelID, title string, w, h int, lines []string) []string {
		return frame(title, w, h, a.focus == id, lines)
	}
	left := append(
		box(filesID, "Files", leftW, filesH, a.filesView(leftW-2, filesH-2)),
		box(schemaID, c.schemaTitle(), leftW, schemaH, c.schemaView(leftW-2, schemaH-2, a.focus == schemaID))...)
	right := append(
		box(editorID, a.editorTitle(rightW-4), rightW, editorH, a.editorView(rightW-2, editorH-2)),
		box(resultsID, c.resultsTitle(), rightW, resultsH, c.resultsView(rightW-2, resultsH-2))...)
	var b strings.Builder
	for i := range left {
		b.WriteString(left[i])
		b.WriteString(right[i])
		b.WriteByte('\n')
	}
	b.WriteString(a.status(c))
	return b.String()
}

// frame draws a border around the lines. Each line must have the width w-2.
// It adds empty lines, or removes lines, to get the height h.
func frame(title string, w, h int, focused bool, lines []string) []string {
	color, titleStyle := "", ""
	if focused {
		color, titleStyle = accent, accent+bold+reverse
	}
	title = cut(cleanCell(head(title, w)), w-4)
	out := make([]string, 0, h)
	out = append(out, color+"┌ "+reset+titleStyle+title+reset+color+" "+
		strings.Repeat("─", max(w-4-widths.StringWidth(title), 0))+"┐"+reset)
	side := color + "│" + reset
	for i := range h - 2 {
		line := strings.Repeat(" ", w-2)
		if i < len(lines) {
			line = lines[i]
		}
		out = append(out, side+line+side)
	}
	return append(out, color+"└"+strings.Repeat("─", w-2)+"┘"+reset)
}

func (a *App) status(c shownConn) string {
	const hint = "  alt+1-4 panel  f6 next  ctrl+q quit "
	text, state := "no connection", ""
	if c.err != nil {
		text = c.err.Error()
	} else if c.Name != "" {
		text = head(c.Name, 30) + " (" + c.Driver + ")"
		if c.ReadOnly {
			state += " │ READ-ONLY"
		}
		if c.state.db != nil && c.state.db.TxOpen() {
			state += " │ TX open"
		}
		if c.state.running() {
			state += " │ running"
		}
	}
	// The state is always visible. The names and the message can be cut.
	root := cut(cleanCell(head(filepath.Base(a.w.Root), 20)), 20)
	text = cut(cleanCell(" "+root+" │ "+text), a.width-widths.StringWidth(state)) + state
	free := a.width - widths.StringWidth(text)
	switch {
	case a.msg != "": // the message takes the place of the key hints
		msg := " │ " + a.msg
		if widths.StringWidth(cleanCell(msg)) > free { // and of the names
			text = strings.TrimPrefix(state, " │")
			msg = strings.TrimPrefix(msg, " │")
			if state != "" {
				msg = " │" + msg
			}
		}
		text += msg
	case free >= len(hint):
		text += strings.Repeat(" ", free-len(hint)) + hint
	}
	return reverse + fit(text, a.width) + reset
}
