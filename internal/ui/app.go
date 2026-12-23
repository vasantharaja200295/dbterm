// Package ui is the screen of dbterm.
package ui

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"dbterm/internal/db"
	"dbterm/internal/workspace"
)

const (
	minWidth, minHeight = 80, 20

	bold    = "\x1b[1m"
	dim     = "\x1b[2m"
	reverse = "\x1b[7m"
	accent  = "\x1b[36m"
	reset   = "\x1b[m"
)

// closeLimit is the time of a quit. The tests change it.
var closeLimit = 3 * time.Second

type panelID int

const (
	filesID panelID = iota
	schemaID
	editorID
	resultsID
	panelCount
)

// connState is all that the app knows about one connection, also after a failed
// connect. It goes away if the user edits or deletes the connection, or switches
// the workspace.
type connState struct {
	db      *db.DB // nil if the connection is not open
	opening bool
	req     int
	input   int // App.inputs at the last action that needs the connection

	schema    schemaPanel
	schemaOld bool // the open transaction changes the schema

	// The Results panel shows the table if table.name is set, or else the run.
	grid  grid
	table tableView
	run   *run         // the last run, or nil
	write *activeWrite // the active write of the row editor, or nil
	ask   *tableAsk    // an edit key that waits for the session, or nil

	export *activeExport // the active export, or nil
}

type connMsg struct {
	name     string
	req      int
	cfg      db.Config
	password string
	typed    bool // the user gave the password for this connect
	db       *db.DB
	err      error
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
	comp   *completion // the open autocomplete list, or nil

	choices map[string]string // the ctrl+t choice for each file, by choiceKey
	picked  string            // the last ctrl+t choice

	tabs   []*tab
	active int
	open   string // the file argument
	msg    string // a short message; the next key clears it
	inputs int    // counts keys, pastes and opens, to find a late file read

	// The passwords of this session of the app, by secretKey.
	passwords map[string]string
	refused   map[string]bool // the server refused the last password
	stored    chan struct{}   // closed after the last write to the credential store

	store  *workspace.Store // nil: no saved state and no history
	writes sync.WaitGroup   // the writes of the history and of the credential store
	gen    int              // counts workspace switches
}

// New makes the app. openFile and sqlitePath can be "". store can be nil.
func New(w *workspace.Workspace, openFile, sqlitePath string, store *workspace.Store) *App {
	widths = ansi.WcWidth // the start method of the renderer
	a := &App{w: w, conns: map[string]*connState{}, open: openFile, store: store,
		passwords: map[string]string{}, refused: map[string]bool{}, stored: make(chan struct{})}
	close(a.stored)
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
	// The tabs come back before the first key, so a fast quit keeps them.
	// With a database argument there is no saved state.
	saved := store
	if a.temp != nil {
		saved = nil
	}
	a.restore(readSession(saved, w))
	return a
}

// Init reads the file list and the file argument.
func (a *App) Init() tea.Cmd {
	if a.open == "" {
		return a.tag(a.loadFiles())
	}
	return a.tag(tea.Batch(a.loadFiles(), a.readFile(a.open, true)))
}

// wsMsg is a message of a command, with the workspace that started it.
type wsMsg struct {
	gen int
	msg tea.Msg
}

var ownPackage = reflect.TypeOf(App{}).PkgPath()

// tag marks the messages of this package that cmd returns. A message of an old
// workspace must not change the new one. Messages of other packages are for
// Bubble Tea, so they stay as they are.
func (a *App) tag(cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	gen := a.gen
	var mark func(tea.Cmd) tea.Cmd
	mark = func(cmd tea.Cmd) tea.Cmd {
		if cmd == nil {
			return nil
		}
		return func() tea.Msg {
			m := cmd()
			if batch, ok := m.(tea.BatchMsg); ok {
				for i := range batch {
					batch[i] = mark(batch[i])
				}
				return batch
			}
			if t := reflect.TypeOf(m); t != nil && t.PkgPath() == ownPackage {
				return wsMsg{gen, m}
			}
			return m
		}
	}
	return mark(cmd)
}

// session is a workspace with its saved state and the files of its tabs.
type session struct {
	w     *workspace.Workspace
	state workspace.State
	files []*workspace.File // for each of state.OpenFiles; nil if it is gone
}

// readSession reads the saved state of w. store can be nil.
func readSession(store *workspace.Store, w *workspace.Workspace) session {
	s := session{w: w}
	if store == nil {
		return s
	}
	s.state = store.Load(w.Root)
	for _, rel := range s.state.OpenFiles {
		var f *workspace.File
		if path := filepath.FromSlash(rel); filepath.IsLocal(path) {
			f, _ = workspace.ReadFile(filepath.Join(w.Root, path)) // nil after an error
		}
		s.files = append(s.files, f)
	}
	return s
}

// restore opens the saved tabs and choices, and makes the workspace recent.
func (a *App) restore(s session) {
	if a.store == nil {
		return
	}
	if err := a.store.Visit(a.w.Root); err != nil {
		a.note("Cannot save the state: " + reason(err))
	}
	// An unknown connection stays, because the file must not use the default
	// without a word to the user.
	for rel, name := range s.state.Conns {
		if a.choices == nil {
			a.choices = map[string]string{}
		}
		a.choices[filepath.Join(a.w.Root, filepath.FromSlash(rel))] = name
	}
	for i, f := range s.files {
		if f == nil || a.findTab(f.Path) >= 0 {
			continue
		}
		t, block := editTab(f)
		if block != "" {
			continue
		}
		t.connKey = a.choiceKey(f.Path)
		offset := max(min(s.state.Cursors[s.state.OpenFiles[i]], len(f.Text)), 0)
		for offset > 0 && offset < len(f.Text) && !utf8.RuneStart(f.Text[offset]) {
			offset--
		}
		t.set(snapshot{f.Text, offset})
		a.tabs = append(a.tabs, t)
		if i <= s.state.Active {
			a.active = len(a.tabs) - 1
		}
	}
}

// saveState writes the tabs and the choices. Unsaved text is not part of it.
func (a *App) saveState() error {
	if a.store == nil || a.temp != nil {
		return nil
	}
	s := workspace.State{Cursors: map[string]int{}, Conns: map[string]string{}}
	relative := func(path string) (string, bool) {
		rel, err := filepath.Rel(a.w.Root, path)
		return filepath.ToSlash(rel), err == nil && filepath.IsLocal(rel)
	}
	for i, t := range a.tabs {
		if i == a.active {
			s.Active = len(s.OpenFiles)
		}
		if rel, ok := relative(t.file.Path); ok && !t.file.IsNew() {
			s.OpenFiles = append(s.OpenFiles, rel)
			s.Cursors[rel] = t.Offset()
		}
	}
	s.Active = max(min(s.Active, len(s.OpenFiles)-1), 0)
	for path, name := range a.choices {
		if rel, ok := relative(path); ok {
			s.Conns[rel] = name
		}
	}
	return a.store.Save(a.w.Root, s)
}

// askSwitch handles ctrl+o: it shows the other recent workspaces.
func (a *App) askSwitch() {
	var roots []string
	if a.store != nil {
		for _, root := range a.store.Recent() {
			if info, err := os.Stat(root); err == nil && info.IsDir() && !workspace.SameRoot(root, a.w.Root) {
				roots = append(roots, root)
			}
		}
	}
	if len(roots) == 0 {
		a.msg = "No other workspace. Start dbterm with a folder to add one."
		return
	}
	a.dialog = &dialog{title: "Workspaces", question: "Switch to:"}
	for _, root := range roots { // the end of a long path tells the most
		a.dialog.items = append(a.dialog.items, cutLeft(cleanCell(root), min(a.width-4, 70)))
	}
	a.dialog.pick = func(i int) tea.Cmd { return a.loadWorkspace(roots[i]) }
}

// loadedMsg is the new workspace of a switch.
type loadedMsg struct {
	session session
	input   int // App.inputs at the start of the load
	err     error
}

// loadWorkspace reads the new workspace. The old one stays until this is done.
func (a *App) loadWorkspace(root string) tea.Cmd {
	input, store := a.inputs, a.store
	return func() tea.Msg {
		w, err := workspace.Load(root)
		if err == nil { // Load accepts a folder that is gone
			_, err = os.ReadDir(w.Root)
		}
		if err != nil {
			return loadedMsg{err: err, input: input}
		}
		// The new workspace has no database argument.
		return loadedMsg{session: readSession(store, w), input: input}
	}
}

func (a *App) loaded(m loadedMsg) tea.Cmd {
	switch {
	case m.err != nil:
		a.note("Cannot switch: " + m.err.Error())
		return nil
	// The next key must not answer a question that the user did not see.
	case m.input != a.inputs || a.dialog != nil:
		a.note("The workspace did not switch. Press ctrl+o again.")
		return nil
	}
	reasons := a.quitReasons()
	if len(reasons) == 0 {
		return a.switchTo(m.session)
	}
	name := filepath.Base(m.session.w.Root)
	a.ask("Switch to "+name+"? "+strings.Join(reasons, " "), func() tea.Cmd { return a.switchTo(m.session) })
	return nil
}

// switchTo saves and closes the old workspace and shows the new one.
func (a *App) switchTo(s session) tea.Cmd {
	if a.quitting {
		return nil
	}
	saveErr := a.saveState()
	closeOld := a.closeAll()
	a.gen++ // the messages of the old workspace are late now
	a.ctx, a.stop = context.WithCancel(context.Background())
	a.w, a.temp, a.conns = s.w, nil, map[string]*connState{}
	a.files, a.focus, a.dialog = filesPanel{}, filesID, nil
	a.choices, a.picked, a.open, a.msg = nil, "", "", ""
	a.tabs, a.active = nil, 0
	a.restore(s)
	a.resize()
	if saveErr != nil {
		a.note("Cannot save the state: " + reason(saveErr))
	}
	return tea.Batch(func() tea.Msg { closeOld(); return nil }, a.loadFiles())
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

// drop removes a note from the message. The note can be at any position.
func (a *App) drop(s string) {
	all := strings.Replace(noteGap+a.msg+noteGap, noteGap+s+noteGap, noteGap, 1)
	a.msg = strings.TrimSuffix(strings.TrimPrefix(all, noteGap), noteGap)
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

func (a *App) config(c workspace.Connection) db.Config {
	cfg := db.Config{Driver: c.Driver, Host: c.Host, Port: c.Port, User: c.User,
		Database: c.Database, Path: c.Path, TLS: c.TLS, ReadOnly: c.ReadOnly}
	if c.Driver == "sqlite" && c.Path != "" && !filepath.IsAbs(c.Path) {
		cfg.Path = filepath.Join(a.w.Root, filepath.FromSlash(c.Path))
	}
	return cfg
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
	m, ctx := connMsg{name: name, req: a.next(), cfg: a.config(c)}, a.ctx
	s.req, s.opening, s.input = m.req, true, a.inputs
	s.schema.loading, s.schema.err = true, ""
	key := secretKey(m.cfg)
	if key == "" {
		return nil, m.open(ctx)
	}
	if _, m.err = db.ServerConfig(m.cfg); m.err != nil { // do not ask for a password
		return nil, func() tea.Msg { return m }
	}
	known := false
	if m.password, known = a.passwords[key]; known {
		return nil, m.open(ctx)
	}
	refused, stored := a.refused[key], a.stored
	return nil, func() tea.Msg {
		if !refused {
			<-stored
			// After an error the app asks, as without a password.
			if pw, found, err := db.GetPassword(m.cfg); err == nil && found {
				m.password = pw
				return m.open(ctx)()
			}
		}
		return passwordMsg{name, m.req}
	}
}

// open connects with the settings and the password of m.
func (m connMsg) open(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		m.db, m.err = db.Open(ctx, m.cfg, m.password)
		if m.err == nil && ctx.Err() != nil { // the app quits
			m.db.Close()
			m.db, m.err = nil, ctx.Err()
		}
		return m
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
	key := secretKey(m.cfg)
	// The user can give a newer password during the connect. It stays, except
	// if the server accepts a password from the question.
	pw, has := a.passwords[key]
	newer := has && pw != m.password
	if m.err != nil { // the next use tries again
		if db.PasswordRefused(m.err) {
			if !newer {
				delete(a.passwords, key)
				a.refused[key] = true
			}
			m.err = refusedError(m.err)
		}
		s.schema.loading, s.schema.err = false, m.err.Error()
		if waits {
			s.run.end(m.err)
			return a.runNews(s.run)
		}
		return nil
	}
	s.db = m.db
	cmds := []tea.Cmd{a.loadTables(m.name)}
	if waits {
		cmds = []tea.Cmd{a.start(s.run, s.db), cmds[0]}
	}
	if key != "" && (m.typed || !newer) {
		a.passwords[key] = m.password
		delete(a.refused, key)
		if m.typed {
			cmds = append(cmds, a.storeWrite(func() tea.Msg {
				if db.SetPassword(m.cfg, m.password) != nil {
					return storeMsg{note: keepText}
				}
				return nil
			}))
		}
	}
	return tea.Batch(cmds...)
}

// quit closes the databases and then ends the program. A second ctrl+q ends it
// immediately.
func (a *App) quit() tea.Cmd {
	if a.quitting {
		return tea.Quit
	}
	a.quitting = true
	// The save is here, so that a second ctrl+q does not lose it. An error
	// does not stop the quit.
	_ = a.saveState()
	closeDBs := a.closeAll()
	return func() tea.Msg {
		closeDBs(&a.writes)
		return tea.QuitMsg{}
	}
}

// closeAll cancels all work. It returns a function that closes the databases
// and waits for the given writes, for closeLimit at most.
func (a *App) closeAll() func(...*sync.WaitGroup) {
	a.stop()
	var open []*db.DB
	for _, s := range a.conns {
		if s.db != nil {
			open = append(open, s.db)
		}
	}
	return func(writes ...*sync.WaitGroup) {
		closed := make(chan struct{})
		go func() {
			for _, d := range open {
				d.Close()
			}
			for _, w := range writes {
				w.Wait()
			}
			close(closed)
		}()
		select {
		case <-closed:
		case <-time.After(closeLimit):
		}
	}
}

// Update handles one message.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m, ok := msg.(wsMsg); ok {
		if m.gen != a.gen {
			switch m.msg.(type) {
			case connMsg: // connected closes the late database
			case storeMsg: // the user must see it, and the key is not of a workspace
			case appliedMsg: // the user must know if the changes are saved
			default:
				return a, nil
			}
		}
		msg = m.msg
	}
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
		case a.dialog != nil && a.dialog.edit != nil && a.dialog.edit.tab == m.tab:
			a.dialog.edit.note = m.tab.paste(m.text)
		}
	case connMsg:
		cmd = a.connected(m)
	case passwordMsg:
		cmd = a.askPassword(m)
	case storeMsg:
		a.storeNews(m)
	case formSecretMsg:
		m.form.stored = !m.form.changed
	case testMsg:
		m.form.tested(m)
	case diskMsg:
		a.runFile(m)
	case runMsg:
		cmd = a.runNews(m.r)
	case filesMsg:
		a.filesLoaded(m)
	case tablesMsg:
		cmd = a.tablesLoaded(m)
	case detailMsg:
		a.detailLoaded(m)
	case structureMsg:
		a.showStructure(m)
	case exportedMsg:
		a.exported(m)
	case pageMsg:
		a.pageLoaded(m)
	case tableMsg:
		a.tableReady(m)
	case appliedMsg:
		cmd = a.applied(m)
	case historyMsg:
		a.showHistory(m)
	case loadedMsg:
		cmd = a.loaded(m)
	}
	if late := a.checkComplete(msg); late != nil {
		cmd = tea.Batch(cmd, late)
	}
	return a, a.tag(cmd)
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
	if a.comp != nil {
		if cmd, done := a.compKey(m); done {
			return cmd
		}
	}
	if k == "f1" || k == "?" && a.focus != editorID {
		a.showHelp()
		return nil
	}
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
		return a.cancelRun(true)
	case "ctrl+t":
		a.askConn()
	case "ctrl+o":
		a.askSwitch()
	case "alt+h":
		return a.loadHistory()
	case "ctrl+pgup", "ctrl+pgdown":
		if n := len(a.tabs); n > 0 {
			step := 1
			if k == "ctrl+pgup" {
				step = n - 1
			}
			a.active = (a.active + step) % n
		}
	default:
		if a.focus != editorID && (k == "ctrl+r" || k == "ctrl+enter" || k == "ctrl+l" || k == "f5" && a.focus == resultsID) {
			a.msg = "Go to the editor first (alt+3)"
			return nil
		}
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
	case a.dialog != nil && a.dialog.edit != nil:
		a.dialog.edit.note = a.dialog.edit.tab.paste(s)
	case a.dialog != nil && a.dialog.form != nil:
		f := a.dialog.form
		if f.at == fPassword {
			f.insert(withoutLineEnd(s))
		} else {
			f.insert(cleanCell(strings.TrimSpace(s)))
		}
	case a.dialog != nil && a.dialog.secret:
		a.dialog.value += withoutLineEnd(s)
	case a.dialog != nil:
		if a.dialog.done != nil || a.dialog.search != nil {
			a.dialog.value += cleanCell(strings.TrimSpace(s))
			a.dialog.cursor = 0
			a.dialog.filter()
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
	lines := make([]string, len(left), len(left)+1)
	for i := range left {
		lines[i] = left[i] + right[i]
	}
	lines = append(lines, a.status(c))
	if a.comp != nil {
		a.popup(lines)
	}
	return strings.Join(lines, "\n")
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
	const hint, short = "  alt+1-4 panel  f6 next  f1 help  ctrl+q quit ", "  f1 help "
	text, state := "no connection", ""
	if c.err != nil {
		text = c.err.Error()
	} else if c.Name != "" {
		text = head(c.Name, 30) + " (" + c.Driver + ")"
		if c.state.db != nil {
			if place := c.state.db.Moved(); place != "" { // the SQL goes there
				state = " → " + cut(cleanCell(head(place, 30)), 30)
			}
		}
		if c.ReadOnly {
			state += " │ READ-ONLY"
		}
		if c.state.db != nil && c.state.db.TxOpen() {
			state += " │ TX open"
		}
		if c.state.running() || c.state.export != nil {
			state += " │ running"
		}
		if c.state.write != nil {
			state += " │ writing"
		}
		if n := c.state.grid.pending.Count(); n > 0 {
			state += " │ " + count(n, "change")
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
	case free >= len(short):
		text += strings.Repeat(" ", free-len(short)) + short
	}
	return reverse + fit(text, a.width) + reset
}
