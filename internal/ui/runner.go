package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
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
	ss := sqltext.Split(d, src)
	if len(ss) == 0 {
		return runPlan{}, errors.New(none)
	}
	return runPlan{Statements: ss}, nil
}

// planStatement runs the full statement at the byte offset.
func planStatement(d sqltext.Dialect, src string, offset int) (runPlan, error) {
	s, ok := sqltext.At(d, src, offset)
	if !ok {
		return runPlan{}, errors.New("No statement at the cursor")
	}
	return runPlan{Statements: []sqltext.Statement{s}}, nil
}

// planLine runs only the text of the line at the byte offset. It asks if the
// full text does not have the same statements at the same offsets. Comments
// before a statement are not a difference.
func planLine(d sqltext.Dialect, src string, offset int) (runPlan, error) {
	start := strings.LastIndexByte(src[:offset], '\n') + 1
	line, _, _ := strings.Cut(src[start:], "\n")
	p, err := planAll(d, line, "No statement on this line")
	if err != nil {
		return p, err
	}
	full := sqltext.Split(d, src)
	for i := range p.Statements {
		s := &p.Statements[i]
		s.Start, s.End = s.Start+start, s.End+start
		s.Line += strings.Count(src[:start], "\n")
		if !slices.ContainsFunc(full, func(f sqltext.Statement) bool {
			return f.Start <= s.Start && f.Start+len(f.Text) == s.Start+len(s.Text) &&
				sqltext.TrimComments(d, f.Text) == sqltext.TrimComments(d, s.Text) &&
				!hasHint(d, src[f.Start:s.Start])
		}) {
			p.Question = "This line is part of a longer statement. Run only this line?"
		}
	}
	return p, nil
}

// hasHint tells if the comments can change the run of the statement after them.
func hasHint(d sqltext.Dialect, comments string) bool {
	hint := func(s string) bool { return strings.Contains(comments, s) }
	switch d {
	case sqltext.Postgres:
		return hint("/*+")
	case sqltext.MySQL:
		return hint("/*+") || hint("/*!") || hint("/*M!") // the last one is for MariaDB
	}
	return false
}

func dialectOf(c workspace.Connection) sqltext.Dialect {
	switch c.Driver {
	case "postgres":
		return sqltext.Postgres
	case "mysql":
		return sqltext.MySQL
	}
	return sqltext.SQLite
}

// connFor returns the connection of the tab: the @conn comment, then the
// choice of the user, then the default. t can be nil. The name is "" if there
// is no connection, or with an error.
func (a *App) connFor(t *tab) (string, error) {
	if t == nil {
		return a.known(cmp.Or(a.picked, a.standard()))
	}
	return a.connOf(t.connKey, t.Text())
}

// connOf is connFor for the text of a file. key comes from choiceKey.
func (a *App) connOf(key, text string) (string, error) {
	if name, ok := sqltext.ConnName(text); ok {
		if _, ok := a.lookup(name); !ok {
			return "", fmt.Errorf("@conn names the unknown connection %q", name)
		}
		return name, nil
	}
	return a.known(cmp.Or(a.choices[key], a.standard()))
}

func (a *App) known(name string) (string, error) {
	if _, ok := a.lookup(name); name != "" && !ok {
		return "", fmt.Errorf("Unknown connection %q", name)
	}
	return name, nil
}

// standard returns the connection without a comment and a choice. The SQLite
// argument takes the place of the default.
func (a *App) standard() string {
	if a.temp != nil {
		return a.temp.Name
	}
	return a.w.Default
}

// choiceKey returns the key of the file in a.choices. One file can have two
// paths, for example with a different letter case.
func (a *App) choiceKey(path string) string {
	path = filepath.Clean(path)
	if _, ok := a.choices[path]; ok {
		return path
	}
	if info, err := os.Stat(path); err == nil {
		for key := range a.choices {
			if other, err := os.Stat(key); err == nil && os.SameFile(info, other) {
				return key
			}
		}
	}
	return path
}

// askConn handles ctrl+t: it shows the connection list for the active tab.
func (a *App) askConn() {
	t := a.tab()
	if t == nil {
		a.listConns("")
		return
	}
	if name, ok := sqltext.ConnName(t.Text()); ok {
		a.msg = "This file uses @conn " + name + ". Change the comment to use a different connection."
		return
	}
	a.listConns(t.connKey)
}

// listConns lets the user pick the connection of the file with the key, or of
// the app without a tab if key is "".
func (a *App) listConns(key string) {
	all := a.w.Connections
	if a.temp != nil {
		all = append([]workspace.Connection{*a.temp}, all...)
	}
	if len(all) == 0 {
		a.msg = "The workspace has no connections"
		return
	}
	d := &dialog{title: "Connections", question: "Use this connection:"}
	for i, c := range all {
		text := c.Name + " (" + c.Driver + ")"
		if c.ReadOnly {
			text += " READ-ONLY"
		}
		d.items = append(d.items, text)
		if c.Name == a.current() {
			d.cursor = i
		}
	}
	d.pick = func(i int) tea.Cmd {
		a.picked = all[i].Name
		if key != "" {
			if a.choices == nil {
				a.choices = map[string]string{}
			}
			a.choices[key] = a.picked
		}
		return nil
	}
	a.dialog = d
}

// target returns the connection for a run of the text. If there is none, it
// tells the user, or shows the connection list.
func (a *App) target(key, text string) (workspace.Connection, bool) {
	name, err := a.connOf(key, text)
	switch {
	case err != nil:
		a.note(err.Error())
	case name == "":
		a.listConns(key)
	default:
		return a.lookup(name)
	}
	return workspace.Connection{}, false
}

// runEditor runs the part of the active tab that the key selects.
func (a *App) runEditor(k string) tea.Cmd {
	t := a.tab()
	text := t.Text()
	c, ok := a.target(t.connKey, text)
	if !ok {
		return nil
	}
	d := dialectOf(c)
	var p runPlan
	var err error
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
	p.Conn = c.Name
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
	key, different := a.choiceKey(m.path), false
	if i := a.findTab(m.path); i >= 0 {
		key, different = a.tabs[i].connKey, a.tabs[i].Text() != m.file.Text
	}
	c, ok := a.target(key, m.file.Text)
	if !ok {
		return
	}
	p, err := planFile(dialectOf(c), m.file.Text)
	p.Conn = c.Name
	p.Question = fmt.Sprintf("Run %s on %s? It has %s.", m.name, c.Name, count(len(p.Statements), "statement"))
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

type startMsg struct{ r *run }

// request runs the plan, or asks first. t is the tab with the text, or nil.
func (a *App) request(p runPlan, err error, file string, t *tab, text string) tea.Cmd {
	if err != nil {
		a.note(err.Error())
		return nil
	}
	r := newRun(p)
	r.file, r.tab, r.text = file, t, text
	if p.Question == "" || a.conns[p.Conn].running() {
		return a.startRun(r)
	}
	a.ask(p.Question, func() tea.Msg { return startMsg{r} })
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
	notice  string // the message at the start, or ""
	tab     *tab   // the tab of the text, or nil
	text    string // the text of the tab at the key press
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
	d, cmd := a.conn(r.plan.Conn)
	s := a.conns[r.plan.Conn]
	if s == nil {
		a.note(fmt.Sprintf("Unknown connection %q", r.plan.Conn))
		return nil
	}
	// The run takes the place of the table and of the old results.
	if s.table.cancel != nil {
		s.table.cancel()
	}
	s.table = tableView{}
	s.grid.SetResult(db.Result{})
	s.run = r
	r.ctx, r.cancel = context.WithCancel(a.ctx)
	if r.plan.Conn != a.current() { // the panels do not show this run
		r.notice = "Running " + r.file + " on " + r.plan.Conn
		a.note(r.notice)
	}
	if d != nil {
		return a.start(r, d)
	}
	return cmd // connected starts the run
}

// start runs r on d.
func (a *App) start(r *run, d *db.DB) tea.Cmd {
	r.started = true
	maxRows, store, root := a.w.MaxRows, a.store, a.w.Root
	a.writes.Add(1)
	work := func() {
		defer a.writes.Done()
		err := d.RunAll(r.ctx, r.plan.Statements, maxRows, r.put)
		if store != nil {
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

// cancelRun stops the run of the current connection.
func (a *App) cancelRun() tea.Cmd {
	s := a.view()
	if !s.running() {
		a.msg = "No query is running"
		return nil
	}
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
	visible := s.table.name == "" // a newer table stays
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
	a.drop(r.notice)
	if err := r.historyError(); err != nil {
		a.note("Cannot write the history: " + reason(err))
	}
	if !visible || r.plan.Conn != a.current() {
		a.note(r.plan.Conn + ": " + text)
	}
	r.tab, r.text = nil, ""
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
}

// step shows the next result, or the one before.
func (a *App) step(s *connState, by int) {
	if s.table.name != "" || s.run == nil || s.run.at < 0 {
		return
	}
	first, total := s.run.bounds()
	to := s.run.at + by
	if to < first && first > 0 {
		a.msg = fmt.Sprintf("The app keeps only the last %d results", keepResults)
	}
	if to >= first && to < total {
		s.show(to)
	}
}

// runTitle returns the title of the Results panel for a run.
func (s *connState) runTitle() string {
	title := "Results"
	if s.run.at >= 0 {
		_, total := s.run.bounds()
		title += fmt.Sprintf("  %d/%d", s.run.at+1, total)
		switch r := &s.grid.res; {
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
func (s *connState) runView(d sqltext.Dialect, w, h int) []string {
	r := &s.grid.res
	if s.run.at < 0 {
		_, err := s.run.state()
		switch {
		case err != nil:
			return wrap(runError(0, db.Result{Err: err}), w, h)
		case s.db == nil:
			return wrap("Connecting…", w, h)
		}
		return wrap("Running…", w, h)
	}
	sql := strings.Join(strings.Fields(head(sqltext.TrimComments(d, r.SQL), w)), " ")
	out := []string{dim + fit(sql, w) + reset}
	switch {
	case r.Err != nil:
		return append(out, wrap(runError(s.run.at+1, *r), w, h-1)...)
	case r.HasRows:
		return append(out, strings.Split(s.grid.View(w, h-1), "\n")...)
	}
	text := "Done"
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
