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
	"dbterm/internal/mdb"
	"dbterm/internal/workspace"
)

const minWidth, minHeight = 80, 20

// closeLimit is the time of a quit. The tests change it.
var closeLimit = 3 * time.Second

type panelID int

// The order of the panels from the top left. alt+1 is the first one.
const (
	schemaID panelID = iota
	filesID
	editorID
	resultsID
	panelCount
)

// connState is all that the app knows about one connection, also after a failed
// connect. It goes away if the user edits or deletes the connection, or switches
// the workspace.
type connState struct {
	db      *db.DB      // nil if the connection is not open, or if it is MongoDB
	mg      *mdb.Client // nil if the connection is not open, or if it is not MongoDB
	opening bool
	req     int
	input   int   // App.inputs at the last action that needs the connection
	quiet   bool  // the app connects by itself, so it does not ask for a password
	locked  bool  // the connect needs a password
	failed  error // of the last connect, or nil

	schema    schemaPanel
	schemaOld bool // the open transaction changes the schema

	// The Results panel shows the table if table.name is set, or else the run.
	grid  grid
	table tableView
	run   *run         // the last run, or nil
	write *activeWrite // the active write of the row editor, or nil
	ask   *tableAsk    // an edit key that waits for the session, or nil

	export *activeExport // the active export, or nil

	docs *docView  // the documents or the text of a MongoDB run, or nil
	coll *collPane // the collection in place of the run, or nil
}

type connMsg struct {
	name     string
	req      int
	cfg      db.Config
	password string
	typed    bool // the user gave the password for this connect
	db       *db.DB
	mg       *mdb.Client
	err      error
}

// source is what the tree reads.
type source interface {
	Tables(ctx context.Context) ([]db.Table, error)
	Table(ctx context.Context, schema, name string) (db.Table, error)
	Close() error
}

func sourceOf(d *db.DB, mg *mdb.Client) source {
	switch {
	case d != nil:
		return d
	case mg != nil:
		return mg
	}
	return nil
}

// source returns the open connection, or nil.
func (s *connState) source() source { return sourceOf(s.db, s.mg) }

// place is the database or the search path of the session, if it is not the one
// of the connection.
func (s *connState) place() string {
	switch {
	case s.db != nil:
		return s.db.Moved()
	case s.mg != nil && s.mg.Place() != s.mg.Home():
		return s.mg.Place()
	}
	return ""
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
	// quietWord tells that the user closed the list with esc. It stays closed
	// until the next word.
	quietWord bool
	textAt    rect // the place of the text with the cursor, from the last draw

	// picked is the connection of the app. Only the user changes it, on the home
	// screen or with ctrl+t: a file or a tab never does. "" means the default.
	picked string

	// The sizes of the panels, which the user can change. 0 is the default.
	home   *homeView // the home screen, or nil
	toast  *toast    // the message over the screen, or nil
	layout workspace.Layout
	hidden bool   // the side bar
	zones  []zone // what the mouse can click, from the last draw
	drag   func(x, y int, end bool)
	click  lastClick

	// Auto opens the current connection, and a temporary tab, without a key.
	Auto bool
	auto autoState
	off  map[string]bool // the user closed these connections, so the app does not open them by itself

	tabs   []*tab
	active int
	kept   bool                 // the text of the temporary tabs is not lost
	saved  []workspace.TempFile // the temporary tabs, as the app last read or wrote them
	local  string               // takes the place of the default connection in this workspace
	open   string               // the file argument
	msg    string               // a short message; the next key clears it
	inputs int                  // counts keys, pastes and opens, to find a late file read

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
	a := &App{w: w, conns: map[string]*connState{}, open: openFile, store: store, focus: filesID,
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
	if store != nil {
		a.layout = store.Layout()
		a.loadTemps()
	}
	a.restore(readSession(saved, w))
	return a
}

// Init reads the file list and the file argument, and connects.
func (a *App) Init() tea.Cmd {
	cmds := []tea.Cmd{a.loadFiles()}
	if a.open != "" {
		cmds = append(cmds, a.readFile(a.open, true))
	} else {
		a.firstTab()
	}
	return a.tag(tea.Batch(append(cmds, a.connectAuto())...))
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

// Tell shows a message at the start.
func (a *App) Tell(text string) {
	if text != "" {
		a.note(text)
	}
}

// validOffset returns the offset if it is a place in the text, or the next one
// before it.
func validOffset(text string, offset int) int {
	offset = max(min(offset, len(text)), 0)
	for offset > 0 && offset < len(text) && !utf8.RuneStart(text[offset]) {
		offset--
	}
	return offset
}

// loadTemps opens the saved temporary tabs.
func (a *App) loadTemps() {
	for _, temp := range a.store.Temps() {
		if badText(temp.Text) || strings.Count(temp.Text, "\n") >= maxLines {
			continue // a different program changed it
		}
		t := a.tempTab(a.tempName(filepath.Base(temp.Name)))
		t.id = temp.ID
		t.set(snapshot{temp.Text, validOffset(temp.Text, temp.Cursor)})
		a.tabs, a.saved = append(a.tabs, t), append(a.saved, temp)
	}
}

// saveTemps writes the temporary tabs. The other workspaces and windows also
// have them.
func (a *App) saveTemps() error {
	var tabs []*tab
	var now []workspace.TempFile
	for _, t := range a.tabs {
		if !t.temp || t.Text() == "" {
			continue
		}
		tabs = append(tabs, t)
		now = append(now, workspace.TempFile{ID: t.id, Name: filepath.Base(t.file.Path), Text: t.Text(), Cursor: t.Offset()})
	}
	if err := a.store.SaveTemps(a.saved, now); err != nil {
		return err
	}
	for i, t := range tabs {
		t.id = now[i].ID
	}
	a.saved = now
	return nil
}

// restore opens the saved files, and makes the workspace recent.
// The temporary tabs stay, after the files.
func (a *App) restore(s session) {
	temps := a.tabs
	a.tabs, a.active, a.local = nil, 0, s.state.Default
	if a.store != nil {
		if err := a.store.Visit(a.w.Root); err != nil {
			a.note("Cannot save the state: " + reason(err))
		}
	}
	for i, f := range s.files {
		if f == nil || a.findTab(f.Path) >= 0 {
			continue
		}
		t, block := editTab(f)
		if block != "" {
			continue
		}
		t.set(snapshot{f.Text, validOffset(f.Text, s.state.Cursors[s.state.OpenFiles[i]])})
		a.tabs = append(a.tabs, t)
		if i <= s.state.Active {
			a.active = len(a.tabs) - 1
		}
	}
	files := len(a.tabs)
	a.tabs = append(a.tabs, temps...)
	if i := s.state.Active - len(s.files); i >= 0 && len(temps) > 0 {
		a.active = files + min(i, len(temps)-1)
	}
}

// saveState writes the temporary tabs and the open files.
// The unsaved text of a file is not part of it.
func (a *App) saveState() error {
	if a.store == nil {
		return nil
	}
	if a.layout != (workspace.Layout{}) {
		_ = a.store.SaveLayout(a.layout) // the sizes are not important
	}
	if err := a.saveTemps(); err != nil || a.temp != nil {
		return err
	}
	s := workspace.State{Cursors: map[string]int{}, Default: a.local}
	relative := func(path string) (string, bool) {
		rel, err := filepath.Rel(a.w.Root, path)
		return filepath.ToSlash(rel), err == nil && filepath.IsLocal(rel)
	}
	active := a.tab()
	for _, t := range a.tabs {
		if t == active && !t.temp {
			s.Active = len(s.OpenFiles)
		}
		if rel, ok := relative(t.file.Path); ok && !t.file.IsNew() {
			s.OpenFiles = append(s.OpenFiles, rel)
			s.Cursors[rel] = t.Offset()
		}
	}
	s.Active = max(min(s.Active, len(s.OpenFiles)-1), 0)
	for i, t := range slices.DeleteFunc(slices.Clone(a.tabs), func(t *tab) bool { return !t.temp || t.Text() == "" }) {
		if t == active {
			s.Active = len(s.OpenFiles) + i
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
	question := "Switch to:"
	if len(roots) == 0 {
		question = "No other workspace yet. Press o to open a folder."
	}
	a.dialog = &dialog{title: "Workspaces", question: question,
		hints: []hint{{"enter", "Switch"}, {"o", "Open a folder"}, {"esc", "Close"}},
		keys:  map[string]func(int) tea.Cmd{"o": func(int) tea.Cmd { a.askFolder(""); return nil }}}
	for _, root := range roots { // the end of a long path tells the most
		a.dialog.items = append(a.dialog.items, cutLeft(cleanCell(root), modalWidth(a.width)-4))
	}
	a.dialog.pick = func(i int) tea.Cmd { return a.loadWorkspace(roots[i]) }
}

// askNew shows what the user can make or open.
func (a *App) askNew() {
	c, _ := a.lookup(a.current())
	mongo := c.Driver == "mongodb"
	acts := []func() tea.Cmd{
		func() tea.Cmd { a.newTemp(); return nil },
		func() tea.Cmd { return a.openForm("") },
		func() tea.Cmd { a.askFolder(""); return nil },
	}
	file := "SQL file"
	if mongo {
		file = "MongoDB shell file"
	}
	a.dialog = &dialog{title: "New", question: "What do you want to add?",
		items: []string{icons.file + file, icons.conn + "Connection", icons.workspace + "Workspace: open a folder"},
		pick:  func(i int) tea.Cmd { return acts[i]() }}
	if mongo && a.view().mg != nil {
		for _, x := range [][2]string{{"Collection", "n"}, {"Database", "N"}} {
			a.dialog.items = append(a.dialog.items, icons.table+x[0])
			acts = append(acts, func() tea.Cmd {
				cmd, _ := a.mongoKey(a.current(), "", nil, x[1])
				return cmd
			})
		}
	}
}

// askFolder asks for the folder of a different workspace.
func (a *App) askFolder(value string) {
	a.dialog = &dialog{title: "Open a folder", question: "Folder with your .sql files:", value: value,
		done: func(value string) tea.Cmd {
			path := strings.Trim(strings.TrimSpace(value), `"`)
			if home, err := os.UserHomeDir(); err == nil && (path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`)) {
				path = filepath.Join(home, path[1:])
			}
			if path == "" {
				return nil
			}
			return a.loadWorkspace(path)
		}}
}

// loadedMsg is the new workspace of a switch.
type loadedMsg struct {
	session session
	input   int // App.inputs at the start of the load
	err     error
}

// loadWorkspace reads the new workspace. The old one stays until this is done.
func (a *App) loadWorkspace(root string) tea.Cmd {
	input, store, connections := a.inputs, a.store, a.w.File()
	return func() tea.Msg {
		w, err := workspace.Load(root, connections)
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
	a.kept = true // the new workspace has the same temporary tabs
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
	// The temporary tabs stay open, and the connection stays.
	temps := []*tab{}
	for _, t := range a.tabs {
		if t.pane != nil {
			t.pane.close()
		}
		if !t.temp || t.Text() == "" {
			continue
		}
		temps = append(temps, t)
	}
	a.tabs = temps
	if a.temp != nil { // only this start has it
		a.picked = ""
	}
	a.w, a.temp, a.conns = s.w, nil, map[string]*connState{}
	a.files, a.focus, a.dialog = filesPanel{}, filesID, nil
	a.open, a.msg = "", ""
	a.restore(s)
	a.firstTab()
	a.resize()
	if saveErr != nil {
		a.note("Cannot save the state: " + reason(saveErr))
	}
	return tea.Batch(func() tea.Msg { closeOld(); return nil }, a.loadFiles())
}

// autoState is what the automatic connect depends on. It does not depend on the
// tab or the text, so that the app never connects because of a file.
type autoState struct {
	w      *workspace.Workspace
	picked string
}

// connectAuto opens the current connection if the user opened a tab, a
// workspace or a connection. It never asks for a password by itself.
func (a *App) connectAuto() tea.Cmd {
	now := autoState{a.w, a.picked}
	if !a.Auto || a.quitting || a.home != nil || a.auto == now {
		return nil
	}
	a.auto = now
	name := a.current()
	c, ok := a.lookup(name)
	// Windows sends the login of the user to the server of such a path, and the
	// workspace can come from a different person.
	path := strings.ReplaceAll(c.Path, `\`, "/")
	remote := strings.HasPrefix(path, "//") || strings.HasPrefix(path, "/??")
	if !ok || a.conns[name] != nil || a.off[name] || remote {
		return nil
	}
	_, cmd := a.conn(name)
	a.conns[name].quiet = true
	return cmd
}

func (a *App) next() int {
	a.req++
	return a.req
}

// current returns the name of the current connection, or "".
func (a *App) current() string {
	name, _ := a.connection()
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
	name, err := a.connection()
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
		Database: c.Database, Path: c.Path, TLS: c.TLS, ReadOnly: c.ReadOnly, URI: c.URI, SSH: c.SSH, SSHKey: c.SSHKey, Proxy: c.Proxy}
	if c.Driver == "sqlite" && c.Path != "" && !filepath.IsAbs(c.Path) {
		cfg.Path = filepath.Join(a.w.Root, filepath.FromSlash(c.Path))
	}
	return cfg
}

// conn returns the open connection. On first use it returns nil and the command
// that opens it. It returns nil, nil while the connection opens.
func (a *App) conn(name string) (source, tea.Cmd) {
	s := a.conns[name]
	if s != nil && (s.source() != nil || s.opening) {
		return s.source(), nil
	}
	c, ok := a.lookup(name)
	if !ok {
		return nil, nil
	}
	if s == nil {
		s = &connState{}
		a.conns[name] = s
	}
	delete(a.off, name)
	m, ctx := connMsg{name: name, req: a.next(), cfg: a.config(c)}, a.ctx
	s.req, s.opening, s.input, s.quiet, s.locked = m.req, true, a.inputs, false, false
	s.schema.loading, s.schema.err, s.failed = true, "", nil
	key := secretKey(m.cfg)
	if key == "" {
		return nil, m.open(ctx)
	}
	if _, m.err = serverConfig(m.cfg); m.err != nil { // do not ask for a password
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
		m.db, m.mg, m.err = openConn(ctx, m.cfg, m.password)
		if m.err == nil && ctx.Err() != nil { // the app quits
			sourceOf(m.db, m.mg).Close()
			m.db, m.mg, m.err = nil, nil, ctx.Err()
		}
		return m
	}
}

// openConn opens a connection of each driver. One of the two results is nil.
func openConn(ctx context.Context, cfg db.Config, password string) (*db.DB, *mdb.Client, error) {
	if cfg.Driver == "mongodb" {
		mg, err := mdb.Open(ctx, cfg, password)
		return nil, mg, err
	}
	d, err := db.Open(ctx, cfg, password)
	return d, nil, err
}

func serverConfig(cfg db.Config) (db.Config, error) {
	if cfg.Driver == "mongodb" {
		_, err := db.ParseAddress(cfg.URI)
		return cfg, err
	}
	return db.ServerConfig(cfg)
}

func passwordRefused(err error) bool { return db.PasswordRefused(err) || mdb.PasswordRefused(err) }

func (a *App) connected(m connMsg) tea.Cmd {
	s := a.conns[m.name]
	if a.quitting || s == nil || s.req != m.req {
		late := sourceOf(m.db, m.mg)
		if late == nil {
			return nil
		}
		return func() tea.Msg { late.Close(); return nil }
	}
	s.opening = false
	waits := s.running() && !s.run.started
	key := secretKey(m.cfg)
	// The user can give a newer password during the connect. It stays, except
	// if the server accepts a password from the question.
	pw, has := a.passwords[key]
	newer := has && pw != m.password
	if m.err != nil { // the next use tries again
		if passwordRefused(m.err) {
			if !newer {
				delete(a.passwords, key)
				a.refused[key] = true
			}
		}
		m.err = shortError(m.cfg, m.err)
		s.failed = m.err
		s.schema.loading, s.schema.err = false, m.err.Error()
		if a.home != nil && a.home.want == m.name {
			a.home.want = ""
		}
		tell := a.showToast(m.name, m.err.Error())
		if waits {
			s.run.end(m.err)
			return tea.Batch(tell, a.runNews(s.run))
		}
		return tell
	}
	s.db, s.mg = m.db, m.mg
	cmds := []tea.Cmd{a.loadTables(m.name), a.paneConnected(m.name)}
	if a.home != nil && a.home.want == m.name {
		a.useConn(m.name)
	}
	if waits {
		cmds = append([]tea.Cmd{a.start(s.run, s)}, cmds...)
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
	var open []source
	for _, s := range a.conns {
		if d := s.source(); d != nil {
			open = append(open, d)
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
	case tea.MouseMsg:
		cmd = a.mouse(m)
	case tea.PasteMsg:
		// In a Windows console, the library adds zero characters to a paste.
		a.paste(strings.ReplaceAll(m.Content, "\x00", ""))
	case openedMsg:
		a.opened(m)
	case clipMsg:
		switch {
		case m.err != nil:
			a.note("Cannot read the clipboard: " + m.err.Error())
		case a.pane() != nil && a.pane().input() == m.tab || a.inlineColl() != nil && a.inlineColl().input() == m.tab:
			if refused := m.tab.paste(oneLine(m.text)); refused != "" {
				a.note(refused)
			}
		case slices.Contains(a.tabs, m.tab):
			if refused := m.tab.paste(m.text); refused != "" {
				a.note(refused)
			}
		case a.dialog != nil && a.dialog.edit != nil && a.dialog.edit.tab == m.tab:
			a.dialog.edit.note = m.tab.paste(m.text)
		case a.dialog != nil && a.dialog.inputCell() == m.tab:
			a.note(m.tab.paste(oneLine(m.text)))
			a.dialog.touched()
		}
	case connMsg:
		cmd = a.connected(m)
	case passwordMsg:
		cmd = a.askPassword(m)
	case storeMsg:
		a.storeNews(m)
	case thenMsg:
		if m.then != nil {
			cmd = m.then()
		}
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
	if p := a.inlineColl(); p != nil && !a.quitting {
		if late := p.look(a); late != nil {
			cmd = tea.Batch(cmd, late)
		}
	}
	if p := a.pane(); p != nil && !a.quitting {
		if late := p.look(a); late != nil {
			cmd = tea.Batch(cmd, late)
		}
	}
	if auto := a.connectAuto(); auto != nil {
		cmd = tea.Batch(cmd, auto)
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
	if a.dialog == nil { // it hides the message, so keep that
		a.msg = ""
	}
	if a.comp != nil {
		if cmd, done := a.compKey(m); done {
			return cmd
		}
	}
	if a.dialog != nil {
		return a.dialogKey(m)
	}
	if a.home != nil {
		return a.homeKey(k)
	}
	typing := a.textTab() != nil
	if k == "f1" || k == "?" && a.focus != editorID && !typing {
		a.showHelp()
		return nil
	}
	switch k {
	case "ctrl+q":
		return a.askQuit()
	case "alt+0":
		a.goHome()
	case "alt+m":
		return a.diagramKey()
	case "f6":
		a.focusOn((a.focus + 1) % panelCount)
	case "shift+f6":
		a.focusOn((a.focus + panelCount - 1) % panelCount)
	case "alt+1", "alt+2", "alt+3", "alt+4":
		a.focusOn(panelID(k[len(k)-1] - '1'))
	case "ctrl+b":
		a.hidden = !a.hidden
		if a.hidden && a.focus < editorID {
			a.focus = editorID
		}
		a.resize()
	case "f7", "f8":
		a.grow(map[string]int{"f7": -1, "f8": 1}[k])
	case "ctrl+n":
		a.newTemp()
	case "alt+n":
		a.askNew()
	case "alt+c":
		return a.endTx("COMMIT")
	case "alt+r":
		return a.endTx("ROLLBACK")
	case "f9":
		return a.askDisconnect(a.current())
	case "ctrl+s":
		if p := a.inlineColl(); p != nil && a.focus == resultsID {
			p.askSave(a)
			return nil
		}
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
		if p := a.activeColl(); p != nil && a.focus >= editorID {
			p.showSaved(a)
			return nil
		}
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
		if a.focus != editorID && (k == "tab" || k == "shift+tab") && !a.paneTakesTab() {
			step := map[string]panelID{"tab": 1, "shift+tab": panelCount - 1}[k]
			a.focusOn((a.focus + step) % panelCount)
			return nil
		}
		if a.pane() == nil && a.activeColl() == nil && a.focus != editorID && (k == "ctrl+r" || k == "ctrl+enter" || k == "ctrl+l" || k == "f5" && a.focus == resultsID) {
			a.msg = "Go to the editor first (alt+3)"
			return nil
		}
		switch a.focus {
		case filesID:
			if s := a.view(); s.mg != nil && k != "r" {
				if cmd, done := a.mongoKey(a.current(), "", nil, k); done {
					return cmd
				}
			}
			return a.filesKey(k)
		case schemaID:
			return a.schemaKey(k)
		case editorID:
			if p := a.pane(); p != nil {
				return a.paneKey(p, m)
			}
			return tea.Batch(a.editorKey(m), a.autoComplete(m))
		case resultsID:
			if p := a.pane(); p != nil {
				return p.key(a, m, true)
			}
			if p := a.inlineColl(); p != nil {
				if k == "ctrl+space" && p.typing {
					return a.openComplete()
				}
				cmd := p.key(a, m, true)
				if p.typing && a.inlineColl() == p {
					cmd = tea.Batch(cmd, a.autoComplete(m))
				}
				return cmd
			}
			if s := a.view(); s.mg != nil && s.docs == nil {
				if cmd, done := a.mongoKey(a.current(), "", nil, k); done {
					return cmd
				}
			}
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
	case a.dialog != nil && (a.dialog.sheet != nil || a.dialog.doc != nil):
		if t := a.dialog.inputCell(); t != nil {
			a.note(t.paste(oneLine(s)))
			a.dialog.touched()
		}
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
	case a.home != nil:
	case a.focus == resultsID && a.textTab() != nil:
		a.msg = a.textTab().paste(oneLine(s))
	case a.focus == editorID && a.pane() != nil:
		if t := a.pane().input(); t != nil {
			a.msg = t.paste(oneLine(s))
		}
	case a.focus == editorID && a.tab() != nil:
		a.msg = a.tab().paste(s)
	}
}
