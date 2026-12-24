package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
	"dbterm/internal/mdb"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

const (
	keepResults = 50
	busyText    = "A query is already running. Press alt+x to cancel it."
)

// runPlan is what runs. It is fixed when the user presses the key. An empty
// Question means that no question is necessary.
type runPlan struct {
	Conn       string
	Statements []sqltext.Statement
	Question   string
}

// planSelection runs all statements of the selected text.
func planSelection(d sqltext.Dialect, text string) (runPlan, error) {
	return planAll(d, text, "No statement in the selection")
}

// planFile runs all statements of the file.
func planFile(d sqltext.Dialect, src string) (runPlan, error) {
	return planAll(d, src, "No statement in the file")
}

func planAll(d sqltext.Dialect, src, none string) (runPlan, error) {
	ss, err := splitText(d, src)
	if err != nil {
		return runPlan{}, err
	}
	if len(ss) == 0 {
		return runPlan{}, errors.New(none)
	}
	return runPlan{Statements: ss}, nil
}

// planStatement runs the full statement at the byte offset.
func planStatement(d sqltext.Dialect, src string, offset int) (runPlan, error) {
	if d == sqltext.Mongo {
		s, err := mdb.At(src, offset)
		return runPlan{Statements: []sqltext.Statement{s}}, err
	}
	s, ok := sqltext.At(d, src, offset)
	if !ok {
		return runPlan{}, errors.New("No statement at the cursor")
	}
	return runPlan{Statements: []sqltext.Statement{s}}, nil
}

// planLine runs the full statements that have a part on the line at the byte
// offset. A comment before a statement is not a part of it.
func planLine(d sqltext.Dialect, src string, offset int) (runPlan, error) {
	if d == sqltext.Mongo {
		ss, err := mdb.OnLine(src, offset)
		return runPlan{Statements: ss}, err
	}
	from := strings.LastIndexByte(src[:offset], '\n') + 1
	line, _, _ := strings.Cut(src[from:], "\n")
	to := from + len(line)
	if strings.TrimSpace(line) == ";" { // the end of the statement above
		return planStatement(d, src, from)
	}
	var p runPlan
	for _, s := range sqltext.Split(d, src) {
		end := s.Start + len(s.Text)
		if code := end - len(sqltext.TrimComments(d, s.Text)); code <= to && end > from {
			p.Statements = append(p.Statements, s)
		}
	}
	if len(p.Statements) == 0 {
		return p, errors.New("No statement on this line")
	}
	return p, nil
}

func splitText(d sqltext.Dialect, src string) ([]sqltext.Statement, error) {
	if d == sqltext.Mongo {
		return mdb.Split(src)
	}
	return sqltext.Split(d, src), nil
}

// wrongFile tells why the file cannot run on the connection, or "".
func wrongFile(c workspace.Connection, path string) string {
	switch mongo := c.Driver == "mongodb"; {
	case mongo && strings.EqualFold(filepath.Ext(path), ".sql"):
		return "An .sql file does not run on MongoDB. Press ctrl+t to pick an SQL connection."
	case !mongo && workspace.IsScript(path):
		return "This file is for MongoDB. Press ctrl+t to pick a MongoDB connection."
	}
	return ""
}

// textDialect is the language of the text in a tab. A file has its own one, also
// if the connection is for the other kind.
func textDialect(c workspace.Connection, t *tab) sqltext.Dialect {
	if wrongFile(c, t.file.Path) == "" {
		return dialectOf(c)
	}
	if workspace.IsScript(t.file.Path) {
		return sqltext.Mongo
	}
	return sqltext.Postgres
}

func dialectOf(c workspace.Connection) sqltext.Dialect {
	switch c.Driver {
	case "mongodb":
		return sqltext.Mongo
	case "postgres":
		return sqltext.Postgres
	case "mysql":
		return sqltext.MySQL
	}
	return sqltext.SQLite
}

// runEditor runs the part of the active tab that the key selects.
func (a *App) runEditor(k string) tea.Cmd {
	t := a.tab()
	text := t.Text()
	c, ok := a.target()
	if !ok {
		return nil
	}
	question, err := otherConn(text, c.Name)
	if err != nil {
		a.note(err.Error())
		return nil
	}
	if why := wrongFile(c, t.file.Path); why != "" {
		a.note(why)
		return nil
	}
	d := dialectOf(c)
	var p runPlan
	switch selection := t.Selection(); {
	case k == "f5":
		p, err = planFile(d, text)
	case k == "ctrl+l":
		p, err = planLine(d, text, t.Offset())
	case selection != "":
		p, err = planSelection(d, selection)
		from, _, _ := t.ta.Selection()
		for i := range p.Statements {
			p.Statements[i].Line += from.Row
		}
	default:
		p, err = planStatement(d, text, t.Offset())
	}
	p.Conn, p.Question = c.Name, question
	return a.request(p, err, filepath.Base(t.file.Path), t, text)
}

// diskMsg is the text of a file that the user runs from the Files panel.
type diskMsg struct {
	path, name string
	file       *workspace.File
	input      int // App.inputs at the start of the read
	err        error
}

// readRun reads the file one time: the question counts the text that runs.
func (a *App) readRun(path, name string) tea.Cmd {
	input := a.inputs
	return func() tea.Msg {
		f, err := workspace.ReadFile(path)
		return diskMsg{path, name, f, input, err}
	}
}

func (a *App) runFile(m diskMsg) {
	switch {
	case m.err != nil:
		a.note("Cannot read " + m.name + ": " + reason(m.err))
		return
	// The next key must not answer a question that the user did not see.
	case m.input != a.inputs || a.dialog != nil:
		a.note(m.name + " did not run. Press r again.")
		return
	}
	i := a.findTab(m.path)
	different := i >= 0 && a.tabs[i].Text() != m.file.Text
	c, ok := a.target()
	if !ok {
		return
	}
	other, err := otherConn(m.file.Text, c.Name)
	if err != nil {
		a.note(err.Error())
		return
	}
	if why := wrongFile(c, m.path); why != "" {
		a.note(why)
		return
	}
	p, err := planFile(dialectOf(c), m.file.Text)
	p.Conn = c.Name
	p.Question = fmt.Sprintf("Run %s on %s? It has %s.", m.name, c.Name, count(len(p.Statements), "statement"))
	if other != "" {
		p.Question = other + " It has " + count(len(p.Statements), "statement") + "."
	}
	if different {
		p.Question += " The text in the tab is different and does not run."
	}
	a.request(p, err, m.name, nil, "") // it only asks
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// request runs the plan, or asks first. t is the tab with the text, or nil.
func (a *App) request(p runPlan, err error, file string, t *tab, text string) tea.Cmd {
	if err != nil {
		a.note(err.Error())
		return nil
	}
	r := newRun(p)
	r.file, r.tab, r.text = file, t, text
	s, question := a.conns[p.Conn], p.Question
	if lost := a.lost(p.Conn); lost != "" {
		if question == "" {
			question = "Run " + file + " on " + p.Conn + "?"
		}
		question += " " + lost
	}
	if question == "" || s.running() || s.exporting() || s != nil && s.write != nil {
		return a.startRun(r)
	}
	a.ask(question, func() tea.Cmd { return a.startRun(r) })
	return nil
}

// run is one run of a plan. The goroutine of the run writes the results. The
// UI reads them from the same list, so a run holds no more than keepResults.
type run struct {
	plan   runPlan
	ctx    context.Context // set at the start
	cancel context.CancelFunc

	// Only the UI uses these.
	file    string // the name for messages
	tab     *tab   // the tab of the text, or nil
	text    string // the text of the tab at the key press
	again   bool   // the app runs the SELECT again after a write
	back    place  // the cursor after that run
	started bool
	done    bool // the UI has the end of the run
	at      int  // the result on the screen, -1 before the first one

	ready chan struct{} // has a value if there is news

	mu      sync.Mutex
	results []db.Result // the last results
	times   []time.Time // the end of each of them
	total   int
	ended   bool
	err     error
	logErr  error // the history was not written
}

// runMsg tells that the run has news.
type runMsg struct{ r *run }

func newRun(p runPlan) *run {
	return &run{plan: p, at: -1, ready: make(chan struct{}, 1)}
}

// put adds a result. It does not wait for the UI, which can be gone.
func (r *run) put(_ int, res db.Result) {
	r.mu.Lock()
	r.results = append(r.results, res)
	r.times = append(r.times, time.Now())
	r.total++
	if len(r.results) > keepResults {
		r.results = slices.Delete(r.results, 0, 1)
		r.times = slices.Delete(r.times, 0, 1)
	}
	r.mu.Unlock()
	r.tell()
}

func (r *run) end(err error) {
	r.mu.Lock()
	r.ended, r.err = true, err
	r.mu.Unlock()
	r.tell()
}

func (r *run) tell() {
	select {
	case r.ready <- struct{}{}:
	default: // the UI did not read the last news yet
	}
}

func (r *run) wait() tea.Msg {
	<-r.ready
	return runMsg{r}
}

// bounds returns the number of the first result that is kept, and the number
// of all results.
func (r *run) bounds() (first, total int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.total - len(r.results), r.total
}

// result returns result i, or the nearest one that is kept. There must be one.
func (r *run) result(i int) (int, db.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	first := r.total - len(r.results)
	i = max(min(i, r.total-1), first)
	return i, r.results[i-first]
}

func (r *run) historyError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.logErr
}

func (r *run) state() (ended bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended, r.err
}

// running tells if the last run is active. It includes the connect before it.
func (s *connState) running() bool { return s != nil && s.run != nil && !s.run.done }

// startRun starts the run, or opens its connection first.
func (a *App) startRun(r *run) tea.Cmd {
	if a.quitting {
		return nil
	}
	if a.conns[r.plan.Conn].running() {
		a.note(busyText)
		return nil
	}
	if s := a.conns[r.plan.Conn]; s != nil {
		switch {
		case s.write != nil:
			a.note(writingText)
			return nil
		case s.exporting():
			a.note(busyText)
			return nil
		case s.ask != nil: // the session is busy for a moment
			a.note("The app reads the definition of the table. Run again.")
			return nil
		}
	}
	d, cmd := a.conn(r.plan.Conn)
	s := a.conns[r.plan.Conn]
	if s == nil {
		a.note(fmt.Sprintf("Unknown connection %q", r.plan.Conn))
		return nil
	}
	s.input = a.inputs
	// The run takes the place of the table and of the old results.
	if s.table.cancel != nil {
		s.table.cancel()
	}
	s.table = tableView{}
	if s.coll != nil {
		s.coll.close()
		s.coll = nil
	}
	s.grid.SetResult(db.Result{})
	s.run = r
	r.ctx, r.cancel = context.WithCancel(a.ctx)
	if d != nil {
		return a.start(r, s)
	}
	return cmd // connected starts the run
}

// start runs r on the open connection s.
func (a *App) start(r *run, s *connState) tea.Cmd {
	r.started = true
	maxRows, store, root, runAll := a.w.MaxRows, a.store, a.w.Root, s.db.RunAll
	if s.mg != nil {
		runAll = s.mg.RunAll
	}
	a.writes.Add(1)
	work := func() {
		defer a.writes.Done()
		defer func() { // a panic here would stop the app
			if p := recover(); p != nil {
				r.end(fmt.Errorf("The run stopped with an internal error: %v", p))
			}
		}()
		err := runAll(r.ctx, r.plan.Statements, maxRows, r.put)
		if store != nil && !r.again {
			r.log(store, root)
		}
		r.end(err)
	}
	return func() tea.Msg {
		go work()
		return r.wait()
	}
}

// log adds the kept results to the history. It stops at the first error.
func (r *run) log(store *workspace.Store, root string) {
	// Only this goroutine writes the results, so it can read without the lock.
	for i, res := range r.results {
		e := workspace.HistoryEntry{Time: r.times[i], Conn: r.plan.Conn, SQL: res.SQL, Millis: res.Elapsed.Milliseconds()}
		if res.Err != nil {
			e.Error = res.Err.Error()
		}
		if err := store.AddHistory(root, e); err != nil {
			r.mu.Lock()
			r.logErr = err
			r.mu.Unlock()
			return
		}
	}
}

// endTx runs COMMIT or ROLLBACK on the current connection.
func (a *App) endTx(sql string) tea.Cmd {
	name := a.current()
	if s := a.conns[name]; s == nil || s.db == nil || !s.db.TxOpen() {
		a.msg = "No transaction is open"
		return nil
	}
	return a.request(runPlan{Conn: name, Statements: []sqltext.Statement{{Text: sql, Line: 1}}}, nil, sql, nil, "")
}

// cancelRun stops the work of the current connection. If it has none and others
// is set, it stops the run, the write or the export of a different one. One key
// stops one thing.
func (a *App) cancelRun(others bool) tea.Cmd {
	s, here := a.view(), a.current()
	if p := a.activeColl(); p != nil && p.stop() {
		return nil
	}
	if p := a.inlineColl(); p != nil && p.stop() {
		return nil
	}
	switch {
	case s.write != nil:
		s.write.cancel()
		return nil
	case s.ask != nil:
		s.ask.cancel()
		return nil
	case s.running():
		return a.stopRun(s)
	case s.export != nil: // a session export is the run
		s.export.cancel()
		a.msg = stopExportText
		return nil
	case s.table.loading:
		s.table.cancel() // the answer shows it
		return nil
	}
	a.msg = "No query is running"
	if !others {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(a.conns)) {
		s := a.conns[name]
		switch {
		case name == here:
		case s.write != nil:
			s.write.cancel()
			a.msg = stopText("write", name)
			return nil
		case s.running():
			a.msg = stopText("query", name)
			return a.stopRun(s)
		case s.export != nil:
			s.export.cancel()
			a.msg = stopText("export", name)
			return nil
		}
	}
	return nil
}

// stopText is the message until the work of a different connection ends.
func stopText(what, conn string) string {
	return "Stopping the " + what + " on " + head(conn, 30) + "…"
}

func (a *App) stopRun(s *connState) tea.Cmd {
	s.run.cancel()
	if !s.run.started { // it waits for the connection
		s.run.end(context.Canceled)
		return a.runNews(s.run)
	}
	return nil
}

// runNews shows new results and handles the end of the run.
func (a *App) runNews(r *run) tea.Cmd {
	s := a.conns[r.plan.Conn]
	if s == nil || s.run != r || r.done {
		return nil
	}
	// Read the end first: after it, no result comes.
	ended, err := r.state()
	first, total := r.bounds()
	visible := s.table.name == "" && s.coll == nil // a newer table stays
	if visible && total > 0 && r.at < first {
		s.show(first)
	}
	if !ended {
		return r.wait
	}
	r.done = true
	r.cancel()
	text := count(total, "statement") + " done"
	if err != nil {
		text = runError(total, db.Result{Err: err})
		if total > 0 {
			i, last := r.result(total)
			text = runError(i+1, last)
			if visible {
				s.show(i)
			}
			if !errors.Is(err, context.Canceled) && slices.Contains(a.tabs, r.tab) && r.tab.Text() == r.text {
				r.tab.GoTo(last.Line)
			}
		}
	}
	if s.mg != nil && err == nil && visible && total > 0 { // a script shows its last output
		at := total - 1
		for i := at; i >= first; i-- {
			if _, res := r.result(i); res.HasDocs || res.Text != "" {
				at = i
				break
			}
		}
		s.show(at)
	}
	a.drop(stopText("query", r.plan.Conn))
	if err := r.historyError(); err != nil {
		a.note("Cannot write the history: " + reason(err))
	}
	if (!visible || r.plan.Conn != a.current()) && !(r.again && err == nil) {
		a.note(r.plan.Conn + ": " + text)
	}
	r.tab, r.text = nil, ""
	if s.mg != nil {
		if slices.ContainsFunc(r.plan.Statements, func(st sqltext.Statement) bool { return mongoChange.MatchString(st.Text) }) {
			return tea.Batch(a.loadTables(r.plan.Conn), a.paneChanged(r.plan.Conn))
		}
		return nil
	}
	if s.db == nil {
		return nil
	}
	// The pool of the schema tree does not see the changes of an open
	// transaction, so load again after its end.
	s.schemaOld = s.schemaOld || changesSchema(s.db.Dialect(), r.plan.Statements)
	if !s.schemaOld {
		return nil
	}
	s.schemaOld = s.db.TxOpen()
	return a.loadTables(r.plan.Conn)
}

// mongoChange finds the functions that can change the tree. It can find too
// much, and then the app loads the tree one time more.
var mongoChange = regexp.MustCompile(`(?i)create|drop|rename|insert|update|replace|delete|remove|bulk|\$out|\$merge|convert`)

func changesSchema(d sqltext.Dialect, ss []sqltext.Statement) bool {
	return slices.ContainsFunc(ss, func(s sqltext.Statement) bool {
		switch sqltext.FirstKeyword(d, s.Text) {
		case "CREATE", "ALTER", "DROP", "RENAME":
			return true
		}
		return false
	})
}

// runError returns the text for statement n, or for a run without results.
func runError(n int, r db.Result) string {
	switch {
	case db.RefusedByTx(r.Err):
		return fmt.Sprintf("Statement %d, line %d did not run.\nAn earlier statement of the open transaction failed. PostgreSQL accepts nothing more until a rollback.\nClick \"Roll back\" at the top or press alt+r. Then correct the SQL, and run it again from the start.", n, r.Line)
	case errors.Is(r.Err, db.ErrMayHaveChanged), errors.Is(r.Err, db.ErrCancelRolledBack):
		return r.Err.Error()
	case errors.Is(r.Err, context.Canceled) && !errors.Is(r.Err, db.ErrSessionLost):
		return "Cancelled"
	case n == 0 || errors.Is(r.Err, context.Canceled): // the cancel cost a transaction
		return r.Err.Error()
	}
	return fmt.Sprintf("Statement %d, line %d: %v", n, r.Line, r.Err)
}

// show puts result i of the run in the grid.
func (s *connState) show(i int) {
	at, res := s.run.result(i)
	s.run.at = at
	s.grid.SetResult(res)
	s.grid.goTo(s.run.back)
	mode := docList
	if s.docs != nil {
		mode = s.docs.mode
	}
	if s.docs = nil; res.HasDocs || res.Text != "" {
		s.docs = newDocView(res.Docs, mode)
		s.docs.text = res.Text
	}
}

// step shows the next result, or the one before.
func (a *App) step(s *connState, by int) tea.Cmd {
	if s.table.name != "" || s.run == nil || s.run.at < 0 {
		return nil
	}
	first, total := s.run.bounds()
	to := s.run.at + by
	if to < first && first > 0 {
		a.msg = fmt.Sprintf("The app keeps only the last %d results", keepResults)
	}
	if to < first || to >= total {
		return nil
	}
	return a.askLost(a.current(), "Show a different result", func() tea.Cmd { s.show(to); return nil })
}

// runTitle returns the title of the Results panel for a run.
func (s *connState) runTitle() string {
	title := "Results"
	if s.run.at >= 0 {
		_, total := s.run.bounds()
		title += fmt.Sprintf("  %d/%d", s.run.at+1, total)
		switch r := &s.grid.res; {
		case r.HasDocs && r.More:
			title += "  first " + count(len(r.Docs), "document")
		case r.HasDocs:
			title += "  " + count(len(r.Docs), "document")
		case r.Err != nil || !r.HasRows:
		case r.More:
			title += "  first " + count(len(r.Rows), "row")
		default:
			title += "  " + count(len(r.Rows), "row")
		}
		title += fmt.Sprintf("  %d ms", s.grid.res.Elapsed.Milliseconds())
	}
	if s.running() {
		title += "  running…"
	}
	return title
}

// runView shows the SQL of the result, and then its rows or a message.
func (s *connState) runView(d sqltext.Dialect, w, h int, focused bool) []string {
	r := &s.grid.res
	if s.run.at < 0 {
		_, err := s.run.state()
		switch {
		case err != nil:
			return wrap(runError(0, db.Result{Err: err}), w, h)
		case s.source() == nil:
			return wrap("Connecting…", w, h)
		}
		return wrap("Running…", w, h)
	}
	text := r.SQL
	if d != sqltext.Mongo {
		text = sqltext.TrimComments(d, text)
	}
	sql := strings.Join(strings.Fields(head(text, w)), " ")
	out := []string{dim + fit(sql, w) + reset}
	switch {
	case r.Err != nil:
		if r.Text != "" { // what the script printed before the error
			return append(out, wrap(r.Text+"\n"+runError(s.run.at+1, *r), w, h-1)...)
		}
		return append(out, wrap(runError(s.run.at+1, *r), w, h-1)...)
	case s.docs != nil:
		return append(out, s.docs.view(w, h-1, focused)...)
	case r.HasRows:
		var problem []string
		if s.grid.problem != "" {
			problem = wrap(s.grid.problem, w, min(h-1, 4))
		}
		if h -= len(problem) + 1; h > 0 {
			out = append(out, strings.Split(s.grid.View(w, h), "\n")...)
		}
		return append(out, problem...)
	}
	text = "Done"
	if d == sqltext.Mongo {
		return append(out, wrap(text, w, h-1)...)
	}
	switch sqltext.FirstKeyword(d, r.SQL) {
	case "INSERT", "UPDATE", "DELETE", "REPLACE", "WITH": // db counts only these
		text = count(int(r.Affected), "row") + " changed"
	}
	return append(out, wrap(text, w, h-1)...)
}

const historyLimit = 500

type historyMsg struct {
	entries []workspace.HistoryEntry
	input   int // App.inputs at the start of the read
	err     error
}

// loadHistory handles alt+h.
func (a *App) loadHistory() tea.Cmd {
	store, root, input := a.store, a.w.Root, a.inputs
	return func() tea.Msg {
		if store == nil {
			return historyMsg{input: input}
		}
		entries, err := store.History(root, historyLimit)
		return historyMsg{entries, input, err}
	}
}

// showHistory shows the list. A pick puts the SQL in the editor and never runs
// it.
func (a *App) showHistory(m historyMsg) {
	switch {
	case m.err != nil:
		a.note("Cannot read the history: " + reason(m.err))
		return
	case m.input != a.inputs || a.dialog != nil:
		a.note("The history did not open. Press alt+h again.")
		return
	case len(m.entries) == 0:
		a.note("No history")
		return
	}
	d := &dialog{title: "History", question: "Type to filter:"}
	for _, e := range m.entries {
		// The list cuts the line, and cleans it.
		d.items = append(d.items, e.Conn+"  "+strings.Join(strings.Fields(head(e.SQL, 200)), " "))
		d.search = append(d.search, strings.ToLower(e.Conn+" "+strings.Join(strings.Fields(e.SQL), " ")))
	}
	d.pick = func(i int) tea.Cmd {
		t := a.tab()
		if t == nil {
			a.note("Open a file first")
			return nil
		}
		a.focus = editorID
		if refused := t.paste(m.entries[i].SQL); refused != "" {
			a.note(refused)
		}
		return nil
	}
	d.filter()
	a.dialog = d
}
