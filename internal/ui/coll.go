package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/mdb"
	"dbterm/internal/workspace"
)

// The parts of a collection tab.
const (
	partDocs = iota
	partStages
	partSchema
	partIndexes
	partRules
	partCount
)

var partNames = [partCount]string{"Documents", "Aggregations", "Schema", "Indexes", "Validation"}

// The texts of the query bar.
const (
	qFilter = iota
	qProject
	qSort
	qCollation
	qHint
	qSkip
	qLimit
	qTime
	qCount
)

var (
	queryNames = [qCount]string{"Filter", "Project", "Sort", "Collation", "Hint", "Skip", "Limit", "Max time"}
	queryTips  = [qCount]string{`{ field: "value" }`, "{ field: 1 }", "{ field: -1 }", `{ locale: "en" }`, "{ field: 1 }", "0", "0: no limit", "in ms"}
)

// pageDocs is the number of documents on one page.
const pageDocs = 20

// collPane is a tab with one collection.
type collPane struct {
	conn, database, coll, kind string
	// inline is the short form below the editor: only the documents and the
	// filter. typing tells that the cursor is in the filter.
	inline, typing bool
	part           int
	wait           bool // it loads when the connection opens
	stale          bool // it loads when the user looks at it
	ctx            context.Context
	cancel         context.CancelFunc // stops the active read; nil without one
	req            int                // the number of the last read
	busy           string             // what the active read does, or ""
	err            string

	// The query bar, for Documents and Schema.
	inputs [qCount]*tab
	at     int  // the input with the cursor
	more   bool // show all inputs
	q      mdb.Query

	imp      *activeImport // nil without one
	docs     *docView      // nil before the first page
	page     int64
	total    int64 // -1 is unknown
	counting bool

	agg    aggPart
	schema schemaPart

	indexes  []mdb.Index
	indexed  bool // indexes has the answer of the server
	grid     grid
	rules    mdb.Validation
	ruled    bool
	verdict  *docView // the check of the documents
	ruleText list
}

func newCollPane(conn, database, coll, kind string) *collPane {
	p := &collPane{conn: conn, database: database, coll: coll, kind: kind, total: -1}
	for i := range p.inputs {
		p.inputs[i] = newInput("")
	}
	return p
}

// openColl shows the documents of a collection below the editor, as the rows of
// a table.
func (a *App) openColl(conn, database, coll, kind string) tea.Cmd {
	s := a.conns[conn]
	if s == nil {
		return nil
	}
	if s.coll != nil {
		s.coll.close()
	}
	s.coll = newCollPane(conn, database, coll, kind)
	s.coll.inline = true
	if a.pane() != nil {
		a.showText()
	}
	a.focus = resultsID
	return s.coll.load(a)
}

// showText shows a tab with a text.
func (a *App) showText() {
	if i := slices.IndexFunc(a.tabs, func(t *tab) bool { return t.pane == nil }); i >= 0 {
		a.active = i
		a.resize()
		return
	}
	a.newTemp()
}

// openTab shows the collection in its own tab, with all parts.
func (p *collPane) openTab(a *App, part int) tea.Cmd {
	t := newCollPane(p.conn, p.database, p.coll, p.kind)
	for i := range t.inputs {
		t.inputs[i] = newInput(p.inputs[i].Text())
	}
	t.q, t.part = p.q, part
	if !a.openPane(t) {
		if open, ok := a.pane().(*collPane); ok {
			return open.show(a, part)
		}
		return nil
	}
	if part == partStages {
		a.focus = editorID
	}
	return t.load(a)
}

// inlineColl returns the collection below the editor, or nil if something else
// is there.
func (a *App) inlineColl() *collPane {
	if a.pane() != nil {
		return nil
	}
	return a.view().coll
}

// activeColl returns the collection of the visible tab, or the one below the
// editor if it has the focus.
func (a *App) activeColl() *collPane {
	if p, ok := a.pane().(*collPane); ok {
		return p
	}
	if a.focus == resultsID {
		return a.inlineColl()
	}
	return nil
}

// visible tells if the user sees the collection now.
func (p *collPane) visible(a *App) bool { return a.pane() == pane(p) || a.inlineColl() == p }

// toFilter moves the cursor to the filter.
func (p *collPane) toFilter(a *App) {
	if p.at = qFilter; p.inline {
		p.typing, a.focus = true, resultsID
	} else {
		a.focus = editorID
	}
}

// toDocs moves the cursor to the documents.
func (p *collPane) toDocs(a *App) { p.typing, a.focus = false, resultsID }

func (p *collPane) name() string         { return p.coll }
func (p *collPane) of() (string, string) { return p.conn, p.ns() }
func (p *collPane) ns() string           { return p.database + "." + p.coll }

func (p *collPane) close() {
	if p.imp != nil {
		p.imp.cancel()
	}
	p.stopRead()
}

func (p *collPane) stopRead() {
	if p.cancel != nil {
		p.cancel()
	}
}

// stop cancels the active read. It tells if there is one.
func (p *collPane) stop() bool {
	if p.imp != nil {
		p.imp.cancel()
		return true
	}
	if p.busy == "" && !p.counting {
		return false
	}
	p.cancel()
	return true
}

// client returns the open connection. Without one it returns nil, and the
// command that opens it. The pane loads after that.
func (p *collPane) client(a *App) (*mdb.Client, tea.Cmd) {
	if s := a.conns[p.conn]; s != nil && s.mg != nil {
		return s.mg, nil
	}
	p.wait = true
	_, cmd := a.conn(p.conn)
	if cmd == nil && a.conns[p.conn] == nil {
		p.err = "The connection is deleted"
	}
	return nil, cmd
}

// read runs f beside the screen. A new read stops the last one. done runs in
// Update, if no newer read started.
func (p *collPane) read(a *App, what string, f func(ctx context.Context, c *mdb.Client) error, done func() tea.Cmd) tea.Cmd {
	c, cmd := p.client(a)
	if c == nil {
		return cmd
	}
	p.stopRead()
	p.ctx, p.cancel = context.WithCancel(a.ctx)
	p.req++
	p.busy, p.err = what, ""
	ctx, req := p.ctx, p.req
	return work(func() func() tea.Cmd {
		err := f(ctx, c)
		return func() tea.Cmd {
			if req != p.req {
				return nil
			}
			p.busy = ""
			if err != nil {
				if p.err = err.Error(); ctx.Err() != nil {
					p.err = "Cancelled"
				}
				return nil
			}
			return done()
		}
	})
}

// write runs a change. A quit waits for it. It tells the user the result, and
// loads the part again.
func (p *collPane) write(a *App, f func(ctx context.Context, c *mdb.Client) (string, error)) tea.Cmd {
	c, cmd := p.client(a)
	if c == nil {
		return cmd
	}
	ctx := a.ctx
	a.writes.Add(1)
	return work(func() func() tea.Cmd {
		text, err := f(ctx, c)
		a.writes.Done()
		return func() tea.Cmd {
			if err != nil {
				p.fail(a, err)
				if !errors.Is(err, mdb.ErrConflict) {
					return nil
				}
			}
			if text != "" {
				a.note(text)
			}
			return p.load(a)
		}
	})
}

// fail shows an error. A long one gets a dialog.
func (p *collPane) fail(a *App, err error) {
	text := err.Error()
	if a.dialog == nil && (strings.Contains(text, "\n") || widths.StringWidth(text) > a.width*2/3) {
		a.dialog = &dialog{title: "Not done", question: p.ns(), body: &textView{text: text}}
		return
	}
	a.note(oneLine(text))
}

func (p *collPane) connected(a *App) tea.Cmd {
	if p.wait || p.docs == nil && p.part == partDocs {
		p.wait = false
		return p.load(a)
	}
	return nil
}

func (p *collPane) changed(a *App) tea.Cmd {
	p.indexed, p.ruled = false, false
	if !p.visible(a) {
		p.stale = true
		return nil
	}
	return p.load(a)
}

func (p *collPane) moved(conn string) {
	p.stopRead()
	p.req++
	p.conn, p.busy, p.docs, p.agg.docs, p.schema.s, p.indexed, p.ruled, p.wait = conn, "", nil, nil, nil, false, false, true
}

func (p *collPane) look(a *App) tea.Cmd {
	if !p.stale {
		return nil
	}
	p.stale = false
	return p.load(a)
}

// load reads what the active part shows.
func (p *collPane) load(a *App) tea.Cmd {
	switch p.part {
	case partDocs:
		return p.loadDocs(a)
	case partStages:
		return p.preview(a)
	case partIndexes:
		var all []mdb.Index
		return p.read(a, "Loading…", func(ctx context.Context, c *mdb.Client) (err error) {
			all, err = c.Indexes(ctx, p.database, p.coll)
			return err
		}, func() tea.Cmd { p.showIndexes(all); return nil })
	case partRules:
		var v mdb.Validation
		return p.read(a, "Loading…", func(ctx context.Context, c *mdb.Client) (err error) {
			v, err = c.Validation(ctx, p.database, p.coll)
			return err
		}, func() tea.Cmd { p.rules, p.ruled, p.verdict = v, true, nil; return nil })
	}
	return nil
}

// show changes the part.
func (p *collPane) show(a *App, part int) tea.Cmd {
	if p.inline {
		return p.openTab(a, part)
	}
	if (p.kind == "view" || p.kind == "timeseries") && part == partIndexes && p.kind == "view" || p.kind == "view" && part == partRules {
		a.msg = "A view has no indexes and no rules"
		return nil
	}
	p.part, p.err = part, ""
	if !p.hasInput() && part != partStages {
		a.focus = resultsID
	}
	if part == partDocs && p.docs != nil || part == partStages && p.agg.docs != nil || part == partIndexes && p.indexed || part == partRules && p.ruled {
		return nil
	}
	return p.load(a)
}

func (p *collPane) hasInput() bool { return p.part == partDocs || p.part == partSchema }

func (p *collPane) input() *tab {
	if p.hasInput() {
		return p.inputs[p.at]
	}
	return nil
}

// query reads the texts of the query bar.
func (p *collPane) query() (mdb.Query, error) {
	var q mdb.Query
	for i, to := range map[int]*bson.D{qFilter: &q.Filter, qProject: &q.Project, qSort: &q.Sort, qCollation: &q.Collation, qHint: &q.Hint} {
		d, err := mdb.EvalDoc(p.inputs[i].Text())
		if err != nil {
			p.at = i
			return q, fmt.Errorf("%s: %w", queryNames[i], err)
		}
		*to = d
	}
	for i, to := range map[int]*int64{qSkip: &q.Skip, qLimit: &q.Limit, qTime: &q.MaxTimeMS} {
		text := strings.TrimSpace(p.inputs[i].Text())
		if text == "" {
			continue
		}
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil || n < 0 {
			p.at = i
			return q, fmt.Errorf("%s: give a number of 0 or more", queryNames[i])
		}
		*to = n
	}
	return q, nil
}

// find handles enter in the query bar.
func (p *collPane) find(a *App) tea.Cmd {
	q, err := p.query()
	if err != nil {
		p.more = p.more || p.at != qFilter
		p.err = err.Error()
		return nil
	}
	p.q, p.page, p.docs, p.err = q, 0, nil, ""
	p.keepRecent(a, p.savedQuery(""))
	if p.part == partSchema {
		return p.analyze(a)
	}
	return p.loadDocs(a)
}

func (p *collPane) loadDocs(a *App) tea.Cmd {
	var docs []bson.D
	q, offset := p.q, p.page*pageDocs
	cmd := p.read(a, "Loading…", func(ctx context.Context, c *mdb.Client) (err error) {
		docs, err = c.Find(ctx, p.database, p.coll, q, offset, pageDocs)
		return err
	}, func() tea.Cmd {
		old, mode := p.docs, docList
		if old != nil {
			mode = old.mode
		}
		if len(docs) == 0 && p.page > 0 { // the last page is gone
			p.page--
			return p.loadDocs(a)
		}
		p.docs = newDocView(docs, mode)
		p.docs.first = offset
		if old != nil && old.first == offset { // the same page again
			p.docs.setPlace(old)
		}
		return nil
	})
	if p.busy == "" {
		return cmd
	}
	return tea.Batch(cmd, p.count(a))
}

const countTime = 5000 // ms

// count reads the number of documents beside the page.
func (p *collPane) count(a *App) tea.Cmd {
	c, _ := p.client(a)
	q, ctx, req := p.q, p.ctx, p.req
	if q.MaxTimeMS == 0 {
		q.MaxTimeMS = countTime
	}
	p.counting = true
	return work(func() func() tea.Cmd {
		n, err := c.Count(ctx, p.database, p.coll, q)
		return func() tea.Cmd {
			if req != p.req {
				return nil
			}
			if p.counting, p.total = false, n; err != nil {
				p.total = -1
			}
			return nil
		}
	})
}

// step goes to a different page.
func (p *collPane) step(a *App, by int64) tea.Cmd {
	next := p.page + by
	switch {
	case p.docs == nil || p.busy != "" || next < 0:
		return nil
	case by > 0 && (len(p.docs.docs) < pageDocs || p.total >= 0 && p.total <= next*pageDocs && !p.counting):
		a.msg = "This is the last page"
		return nil
	}
	p.page = next
	return p.loadDocs(a)
}

// editable tells why the documents cannot change, or "".
func (p *collPane) editable(a *App) string {
	c, _ := a.lookup(p.conn)
	switch {
	case c.ReadOnly:
		return "The connection is read-only"
	case p.kind == "view":
		return "A view is read-only"
	case strings.HasPrefix(p.coll, "system."):
		return "The server needs this collection"
	}
	return ""
}

func (p *collPane) top(body int) int {
	gap := 0
	if body >= roomyBody {
		gap = 1
	}
	switch p.part {
	case partDocs, partSchema:
		if !p.more {
			return 2 + gap + p.buttonRows()
		}
		return 7 + gap + p.buttonRows()
	case partStages:
		return min(max(len(p.agg.stages), 3)+2, max(body/2-4, 5)) + gap
	}
	return 1
}

// roomyBody is the height that has room for an empty row below the parts.
const roomyBody = 26

func (p *collPane) drawTop(a *App, r rect, focused bool) []string {
	s := &strip{a: a, x: r.x, y: r.y, w: r.w}
	for i, name := range partNames {
		style := th.tabOff
		if i == p.part {
			style = th.tabOn
		}
		s.add(style, " "+name+" ", func() tea.Cmd { return p.show(a, i) })
		s.add("", " ", nil)
	}
	info := ""
	if p.kind != "collection" && p.kind != "" {
		info = p.kind + "  "
	}
	if p.conn != a.current() { // the tab stays open after a change of the connection
		info += p.conn + "  "
	}
	info += p.ns() + " "
	infoW := widths.StringWidth(cleanCell(info))
	rows := []string{s.end("", func(s *strip) { s.add(th.muted, cleanCell(info), nil) }, infoW)}
	if p.part != partIndexes && p.part != partRules && a.body() >= roomyBody {
		rows = append(rows, strings.Repeat(" ", r.w))
	}
	rest := rect{r.x, r.y + len(rows), r.w, r.h - len(rows)}
	switch p.part {
	case partDocs, partSchema:
		if p.part == partDocs {
			rows = append(rows, p.docButtons(a, rest.x, rest.y, rest.w))
			rest.y, rest.h = rest.y+1, rest.h-1
		}
		return append(rows, p.drawQuery(a, rest, focused)...)
	case partStages:
		return append(rows, p.drawStages(a, rest, focused)...)
	}
	return rows
}

func (p *collPane) drawQuery(a *App, r rect, focused bool) []string {
	const nameW = 11
	input := func(i int, x, y, w int) string {
		return a.drawInput(p.inputs[i], fit(" "+queryNames[i], nameW), queryTips[i], rect{x, y, w, 1}, focused && p.at == i, func() { p.toFilter(a); p.at = i })
	}
	buttons := func(y int) string {
		find, more := " Find ", " Options "
		if p.part == partSchema {
			find = " Analyze "
		}
		if p.more {
			more = " Less "
		}
		s := &strip{a: a, x: r.x + r.w - 30, y: y, w: 30}
		if p.inline {
			more = " More… "
		}
		s.add("", " ", nil)
		s.add(th.selected, find, func() tea.Cmd { return p.find(a) })
		s.add("", " ", nil)
		s.add(th.button, " Reset ", func() tea.Cmd { return p.reset(a) })
		s.add("", " ", nil)
		s.add(th.button, more, func() tea.Cmd {
			if p.inline {
				return p.openTab(a, partDocs)
			}
			p.more, p.at = !p.more, qFilter
			return nil
		})
		return s.end("", nil, 0)
	}
	line := input(qFilter, r.x, r.y, r.w-30)
	rows := []string{line + buttons(r.y)}
	if !p.more {
		return rows
	}
	for i := qProject; i <= qHint; i++ {
		rows = append(rows, input(i, r.x, r.y+i, r.w))
	}
	third := r.w / 3
	return append(rows, input(qSkip, r.x, r.y+5, third)+input(qLimit, r.x+third, r.y+5, third)+input(qTime, r.x+2*third, r.y+5, r.w-2*third))
}

func (p *collPane) reset(a *App) tea.Cmd {
	for _, t := range p.inputs {
		t.setText("")
	}
	p.at = qFilter
	return p.find(a)
}

func (p *collPane) title(a *App) string {
	text := icons.results
	switch p.part {
	case partDocs:
		text += "Documents"
		if d := p.docs; d != nil && len(d.docs) > 0 {
			of := ""
			switch {
			case p.counting:
				of = " of …"
			case p.total >= 0:
				of = " of " + groups(max(p.total, d.first+int64(len(d.docs))))
			}
			text += fmt.Sprintf("  %s–%s%s  %s", groups(d.first+1), groups(d.first+int64(len(d.docs))), of, docModeNames[d.mode])
		}
	case partStages:
		text += p.agg.title(a)
	case partSchema:
		text += p.schema.title()
	case partIndexes:
		text += "Indexes"
		if p.indexed {
			text += "  " + strconv.Itoa(len(p.indexes))
		}
	case partRules:
		text += "Validation"
	}
	if p.busy != "" {
		text += "  " + p.busy
	}
	if p.imp != nil {
		text += "  " + p.imp.progress()
	}
	return text
}

func (p *collPane) drawMain(a *App, r rect, focused bool) []string {
	if s := a.conns[p.conn]; s == nil || s.mg == nil {
		text := "Not connected.\nClick or press enter."
		if s != nil && s.schema.err != "" {
			text = s.schema.err + "\nClick or press enter to try again."
		} else if s != nil && s.opening {
			text = "Connecting…"
		}
		a.zone(r, func(int, int) tea.Cmd { a.focusOn(resultsID); return p.load(a) }, nil)
		return wrap(text, r.w, r.h)
	}
	var rows []string
	if p.err != "" {
		rows = wrap(p.err, r.w, min(r.h, 5))
		for i := range rows {
			rows[i] = paint(th.bad, rows[i])
		}
		r.y, r.h = r.y+len(rows), r.h-len(rows)
	}
	var part []string
	switch p.part {
	case partDocs:
		if p.docs == nil {
			if p.busy != "" {
				part = wrap("Loading…", r.w, r.h)
			}
			break
		}
		if len(p.docs.docs) == 0 {
			text := "No documents yet.\n\nA collection has no fixed fields: each document brings its own.\nPress a to add the first document, or I to import a file."
			if len(p.q.Filter) > 0 {
				text = "No document matches the filter."
			}
			part = wrap(text, r.w, r.h)
			break
		}
		part = p.docs.view(r.w, r.h, focused)
		p.docs.zones(a, r, resultsID)
	case partStages:
		if d := p.agg.docs; d != nil {
			part = d.view(r.w, r.h, focused)
			d.zones(a, r, resultsID)
		} else if p.busy != "" {
			part = wrap("Loading…", r.w, r.h)
		}
	case partSchema:
		part = p.drawSchema(a, r, focused)
	case partIndexes:
		if p.indexed && r.h > 0 {
			part = strings.Split(p.grid.View(r.w, r.h), "\n")
			a.gridZone(&p.grid, r, resultsID, func() tea.Cmd { return a.key(keyPress("enter")) })
		}
	case partRules:
		part = p.drawRules(a, r, focused)
	}
	return append(rows, part...)
}

func (p *collPane) hints(main bool) []hint {
	parts := hint{"f3", "Next part"}
	switch {
	case !main && p.hasInput():
		find := "Find"
		if p.part == partSchema {
			find = "Analyze"
		}
		return []hint{{"enter", find}, {"tab", "Next field"}, {"f4", "Options"}, {"ctrl+space", "Complete"}, {"alt+h", "Recent"}, {"ctrl+s", "Save"}, parts}
	case p.part == partDocs:
		if p.inline {
			parts = hint{"t", "Open in a tab"}
		}
		return []hint{{"a", "Add"}, {"e", "Edit"}, {"d", "Delete"}, {"/", "Filter"}, {"v", "View"}, {"[", "Back"}, {"]", "Next"}, parts, {"n", "New collection"}, {"m", "Diagram"},
			{"c", "Clone"}, {"x", "Export"}, {"I", "Import"}, {"f", "Add to filter"}, {"p", "Plan"}, {"g", "Code"}, {"U", "Update all"}, {"X", "Delete all"}}
	case p.part == partStages && !main:
		return []hint{{"a", "Add stage"}, {"e", "Edit"}, {"space", "On/off"}, {"d", "Delete"}, {"K", "Up"}, {"J", "Down"}, {"ctrl+r", "Run"}, {"t", "Text"}, {"s", "Save"}, {"o", "Open"},
			{"w", "Make view"}, {"p", "Plan"}, {"x", "Export"}, {"g", "Code"}, {"O", "Options"}, parts}
	case p.part == partStages:
		return []hint{{"alt+3", "Stages"}, {"ctrl+r", "Run"}, {"v", "View"}, {"right", "Open"}, {"y", "Copy"}, {"x", "Export"}, parts}
	case p.part == partSchema:
		return []hint{{"enter", "Open"}, {"tab", "Values"}, {"f", "Add to filter"}, {"f5", "Analyze"}, {"/", "Filter"}, parts}
	case p.part == partIndexes:
		return []hint{{"a", "Create"}, {"d", "Drop"}, {"h", "Hide/show"}, {"enter", "Details"}, {"f5", "Refresh"}, parts}
	}
	return []hint{{"e", "Edit"}, {"g", "Generate"}, {"t", "Check documents"}, {"d", "Remove"}, {"f5", "Refresh"}, parts}
}

func (p *collPane) key(a *App, m tea.KeyPressMsg, main bool) tea.Cmd {
	k := m.String()
	switch k {
	case "f3", "shift+f3":
		step := 1
		if k == "shift+f3" {
			step = partCount - 1
		}
		return p.show(a, (p.part+step)%partCount)
	case "ctrl+r", "ctrl+enter":
		if p.part == partStages {
			return p.runStages(a)
		}
		if p.hasInput() {
			return p.find(a)
		}
	case "f5":
		if p.part == partSchema {
			return p.find(a)
		}
		return p.load(a)
	}
	if p.inline && p.typing {
		main = false
	}
	if s := a.conns[p.conn]; main && k == "enter" && (s == nil || s.mg == nil) {
		return p.load(a)
	}
	if !main && p.hasInput() {
		return p.queryKey(a, m)
	}
	if n := strings.Index("12345", k); n >= 0 && len(k) == 1 {
		return p.show(a, n)
	}
	switch k {
	case "/":
		if p.part == partIndexes || p.part == partRules || p.part == partStages {
			p.part = partDocs
		}
		p.toFilter(a)
		if p.docs == nil && p.part == partDocs {
			return p.load(a)
		}
		return nil
	case "esc":
		if p.stop() {
			return nil
		}
	}
	switch p.part {
	case partDocs:
		return p.docsKey(a, k)
	case partStages:
		return p.stagesKey(a, k, main)
	case partSchema:
		return p.schemaKey(a, k)
	case partIndexes:
		return p.indexKey(a, k)
	}
	return p.rulesKey(a, k)
}

// queryKey handles a key in the query bar.
func (p *collPane) queryKey(a *App, m tea.KeyPressMsg) tea.Cmd {
	last := qFilter
	if p.more {
		last = qTime
	}
	switch k := m.String(); k {
	case "enter":
		return p.find(a)
	case "tab", "down":
		if p.at < last {
			p.at++
		} else {
			p.toDocs(a)
		}
	case "shift+tab", "up":
		p.at = max(p.at-1, 0)
	case "f4":
		if p.inline { // the tab has room for them
			cmd := p.openTab(a, partDocs)
			if t, ok := a.pane().(*collPane); ok {
				t.more = true
				t.toFilter(a)
			}
			return cmd
		}
		if p.more = !p.more; !p.more {
			p.at = qFilter
		}
	case "alt+h":
		p.showSaved(a)
	case "ctrl+s":
		if !p.inline { // below the editor, this key saves the file
			p.askSave(a)
		}
	case "esc":
		if !p.stop() {
			p.toDocs(a)
		}
	default:
		cmd, note := p.inputs[p.at].key(m)
		a.msg = note
		return cmd
	}
	return nil
}

func (p *collPane) docsKey(a *App, k string) tea.Cmd {
	switch k {
	case "[":
		return p.step(a, -1)
	case "]":
		return p.step(a, 1)
	case "a":
		return p.newDocument(a)
	case "U", "X":
		return p.askMany(a, k == "X")
	case "t":
		if p.inline {
			return p.openTab(a, partDocs)
		}
	case "x":
		p.askExportDocs(a)
		return nil
	case "I":
		p.askImport(a)
		return nil
	case "p":
		return p.explain(a, nil)
	case "g":
		p.askCode(a, nil)
		return nil
	case "h", "alt+h":
		p.showSaved(a)
		return nil
	case "s", "ctrl+s":
		p.askSave(a)
		return nil
	}
	if cmd, done := a.mongoKey(p.conn, p.database, &db.Table{Schema: p.database, Name: p.coll, Kind: p.kind, View: p.kind == "view"}, k); done {
		return cmd
	}
	d := p.docs
	if d == nil || len(d.docs) == 0 {
		return nil
	}
	if d.key(k) {
		return nil
	}
	i, path, value := d.at()
	if i < 0 {
		return nil
	}
	doc := d.docs[i]
	switch k {
	case "y", "Y":
		a.msg = "Copied"
		return copyText(d.toCopy(k == "Y"))
	case "f":
		p.addFilter(a, path, value)
		return nil
	case "c":
		clone := slices.DeleteFunc(slices.Clone(doc), func(e bson.E) bool { return e.Key == "_id" })
		if !mdb.Exact(clone) {
			a.msg = "The document has text that is not valid UTF-8. The editor cannot keep it exact."
			return nil
		}
		return p.askInsert(a, append(bson.D{{Key: "_id", Value: bson.NewObjectID()}}, clone...))
	case "e", "enter", "d":
		if why := p.editable(a); why != "" || p.kind == "timeseries" {
			if k == "enter" {
				a.viewValue(path, value)
				return nil
			}
			a.msg = cmpOr(why, "The documents of a time series cannot change")
			return nil
		}
		if !hasID(doc) {
			a.msg = "The documents have no _id. Remove the projection first."
			return nil
		}
		if k == "enter" && (len(path) == 0 || path[0] == "_id" || d.mode == docJSON) {
			a.viewValue(path, value)
			return nil
		}
		if k != "e" && k != "enter" {
			path = nil
		} else if k == "e" {
			path = nil
		}
		return p.fetch(a, doc, func(now bson.D) {
			switch {
			case k == "d":
				a.ask("Delete this document from "+p.ns()+"?\n"+cleanCell(head("_id: "+mdb.Line(mdb.Get(now, "_id")), 70)), func() tea.Cmd {
					return p.write(a, func(ctx context.Context, c *mdb.Client) (string, error) {
						return "Deleted 1 document", c.Delete(ctx, p.database, p.coll, now)
					})
				})
			default:
				p.editDoc(a, now, path)
			}
		})
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func hasID(d bson.D) bool {
	return slices.ContainsFunc(d, func(e bson.E) bool { return e.Key == "_id" })
}

// viewValue shows a full value.
func (a *App) viewValue(path []string, value any) {
	if path == nil {
		return
	}
	text, what := mdb.Format(value), mdb.TypeName(value)
	if s, ok := value.(string); ok {
		text, what = s, "string, "+count(len([]rune(s)), "character")
	}
	a.dialog = &dialog{title: strings.Join(path, "."), question: what, body: &textView{text: text}}
}

// fetch reads the full document again, and then calls f. The page can have only
// a part of it, or an old text.
func (p *collPane) fetch(a *App, doc bson.D, f func(now bson.D)) tea.Cmd {
	c, cmd := p.client(a)
	if c == nil {
		return cmd
	}
	ctx, input := a.ctx, a.inputs
	return work(func() func() tea.Cmd {
		now, err := c.Document(ctx, p.database, p.coll, mdb.Get(doc, "_id"))
		return func() tea.Cmd {
			switch {
			case err != nil:
				p.fail(a, err)
			case input != a.inputs || a.dialog != nil: // the user does something else
				a.note("The document did not open. Press the key again.")
			default:
				f(now)
			}
			return nil
		}
	})
}

// document reads the text of the editor as a document.
func document(text string) (bson.D, string) {
	d, err := mdb.EvalDoc(text)
	if err != nil {
		return nil, err.Error()
	}
	return d, ""
}

// editDoc edits the document. path is the field for the cursor, or nil.
func (p *collPane) editDoc(a *App, old bson.D, path []string) {
	if !mdb.Exact(old) {
		a.note("Not editable: the document has text that is not valid UTF-8. The editor cannot keep it exact.")
		return
	}
	save := func(now bson.D) (tea.Cmd, string) {
		if sameValue(now, old) {
			a.note("The document did not change")
			return nil, ""
		}
		return p.replace(a, old, now), ""
	}
	a.docEditor("Edit document", p.ns()+"  _id: "+mdb.Line(mdb.Get(old, "_id")), "Save", old, path, p, save, func(text string) (tea.Cmd, string) {
		now, why := document(text)
		if why != "" {
			return nil, why
		}
		return save(now)
	})
}

func (p *collPane) replace(a *App, old, now bson.D) tea.Cmd {
	return p.write(a, func(ctx context.Context, c *mdb.Client) (string, error) {
		return "Changed 1 document", c.Replace(ctx, p.database, p.coll, old, now)
	})
}

func valueAt(v any, path []string) (any, bool) {
	if len(path) == 0 {
		return v, true
	}
	switch v := v.(type) {
	case bson.D:
		for _, e := range v {
			if e.Key == path[0] {
				return valueAt(e.Value, path[1:])
			}
		}
	case bson.A:
		if i, err := strconv.Atoi(path[0]); err == nil && i < len(v) {
			return valueAt(v[i], path[1:])
		}
	}
	return nil, false
}

// askInsert opens the form for a new document that starts with d.
func (p *collPane) askInsert(a *App, d bson.D) tea.Cmd {
	if why := p.editable(a); why != "" {
		a.msg = why
		return nil
	}
	insert := func(docs []bson.D) tea.Cmd {
		return p.write(a, func(ctx context.Context, c *mdb.Client) (string, error) {
			n, err := c.Insert(ctx, p.database, p.coll, docs, true)
			if err != nil && n > 0 {
				err = fmt.Errorf("%w\nThe first %s are added.", err, count(int(n), "document"))
			}
			return "Added " + count(int(n), "document"), err
		})
	}
	a.docEditor("Add a document to "+p.coll, "As text, you can also add more than one document: [ { … }, { … } ]", "Add", d, nil, p,
		func(d bson.D) (tea.Cmd, string) { return insert([]bson.D{d}), "" },
		func(text string) (tea.Cmd, string) {
			v, err := mdb.Eval(text)
			if err != nil {
				return nil, err.Error()
			}
			var docs []bson.D
			switch v := v.(type) {
			case bson.D:
				docs = []bson.D{v}
			case bson.A:
				for i, e := range v {
					d, ok := e.(bson.D)
					if !ok {
						return nil, fmt.Sprintf("Item %d is not a document", i+1)
					}
					docs = append(docs, d)
				}
			}
			if len(docs) == 0 {
				return nil, "Give a document"
			}
			return insert(docs), ""
		})
	return nil
}

// askMany changes or deletes all documents of the filter.
func (p *collPane) askMany(a *App, remove bool) tea.Cmd {
	if why := p.editable(a); why != "" {
		a.msg = why
		return nil
	}
	if p.q.Skip > 0 || p.q.Limit > 0 {
		a.msg = "This works on all documents of the filter. Remove Skip and Limit first."
		return nil
	}
	q := p.q
	filter := "Filter: " + mdb.Line(orEmptyDoc(q.Filter))
	if len(q.Filter) == 0 {
		filter = "There is no filter, so these are ALL documents."
	}
	// The user must see the number before the change.
	confirm := func(verb string, act func(ctx context.Context, c *mdb.Client) (string, error)) tea.Cmd {
		c, cmd := p.client(a)
		if c == nil {
			return cmd
		}
		ctx, input := a.ctx, a.inputs
		return work(func() func() tea.Cmd {
			n, err := c.Count(ctx, p.database, p.coll, mdb.Query{Filter: q.Filter, Collation: q.Collation, MaxTimeMS: 30_000})
			return func() tea.Cmd {
				number := groups(n) + " documents"
				if err != nil {
					number = "an unknown number of documents (" + oneLine(err.Error()) + ")"
				}
				if input != a.inputs || a.dialog != nil {
					a.note("Nothing changed. Press the key again.")
					return nil
				}
				a.ask(verb+" "+number+" in "+p.ns()+"? You cannot undo this.\n"+cleanCell(head(filter, 200)), func() tea.Cmd { return p.write(a, act) })
				return nil
			}
		})
	}
	if remove {
		return confirm("Delete", func(ctx context.Context, c *mdb.Client) (string, error) {
			n, err := c.DeleteMany(ctx, p.database, p.coll, q.Filter, q)
			return "Deleted " + count(int(n), "document"), err
		})
	}
	a.editText("Update documents in "+p.coll, filter, "{\n  $set: {\n    \n  }\n}", p, func(text string) (tea.Cmd, string) {
		u, err := mdb.Eval(text)
		if err != nil {
			return nil, err.Error()
		}
		if d, ok := u.(bson.D); ok && (len(d) == 0 || d[0].Key[0:min(1, len(d[0].Key))] != "$") {
			return nil, "The update needs an operator such as $set"
		}
		a.dialog = nil // for the question
		return confirm("Change", func(ctx context.Context, c *mdb.Client) (string, error) {
			n, m, err := c.UpdateMany(ctx, p.database, p.coll, q.Filter, u, q)
			return fmt.Sprintf("Matched %s, changed %s", groups(n), groups(m)), err
		}), ""
	})
	return nil
}

func orEmptyDoc(d bson.D) bson.D {
	if d == nil {
		return bson.D{}
	}
	return d
}

// addFilter adds the field at the cursor to the filter.
func (p *collPane) addFilter(a *App, path []string, value any) {
	if len(path) == 0 {
		a.msg = "Select a field first"
		return
	}
	filter, err := mdb.EvalDoc(p.inputs[qFilter].Text())
	if err != nil {
		a.msg = "Filter: " + err.Error()
		return
	}
	// A place in an array is not a part of the name: { items: { … } } finds it.
	var names []string
	for i, part := range path {
		if parent, _ := valueAt(p.docs.docs[max(p.docAt(), 0)], path[:i]); parent != nil {
			if _, inArray := parent.(bson.A); inArray {
				continue
			}
		}
		names = append(names, part)
	}
	p.setFilter(filter, strings.Join(names, "."), value)
	p.toFilter(a)
	a.msg = "Press enter to find"
}

func (p *collPane) docAt() int { i, _, _ := p.docs.at(); return i }

func (p *collPane) setFilter(filter bson.D, name string, value any) {
	filter = append(slices.DeleteFunc(filter, func(e bson.E) bool { return e.Key == name }), bson.E{Key: name, Value: value})
	p.inputs[qFilter].setText(mdb.Line(filter))
	p.at = qFilter
}

// source is the query for an export or for the code.
func (p *collPane) source(stages bson.A) mdb.Source {
	s := mdb.Source{Database: p.database, Coll: p.coll, Query: p.q, Stages: stages}
	if stages != nil {
		s.Query = p.agg.options
	}
	return s
}

// explain shows the plan of the query, or of the pipeline.
func (p *collPane) explain(a *App, stages bson.A) tea.Cmd {
	s := p.source(stages)
	var d bson.D
	input := a.inputs
	return p.read(a, "Reading the plan…", func(ctx context.Context, c *mdb.Client) (err error) {
		d, err = c.Explain(ctx, p.database, p.coll, stages, s.Query)
		return err
	}, func() tea.Cmd {
		if input != a.inputs || a.dialog != nil {
			a.note("The plan did not open. Press p again.")
			return nil
		}
		a.dialog = &dialog{title: "Query plan", question: p.ns(), body: &textView{text: planText(mdb.ReadPlan(d)) + "\n\nFull answer\n\n" + mdb.Format(d)}}
		return nil
	})
}

func planText(p mdb.Plan) string {
	yes := map[bool]string{true: "yes", false: "no"}
	index := "no index is used"
	if len(p.Indexes) > 0 {
		index = strings.Join(p.Indexes, ", ")
	}
	text := fmt.Sprintf("Documents returned   %s\nDocuments read       %s\nIndex keys read      %s\nTime                 %s ms\nIndex                %s\nSort in memory       %s\n",
		groups(p.Returned), groups(p.Docs), groups(p.Keys), groups(p.Millis), index, yes[p.MemorySort])
	switch {
	case p.Scan:
		text += "\nThe server read the full collection. An index on the fields of the filter can help.\n"
	case p.Docs > 10*max(p.Returned, 1):
		text += "\nThe server read many more documents than it returned. A better index can help.\n"
	}
	return text + "\nSteps, the last one first\n\n" + strings.Join(p.Tree, "\n")
}

// askCode shows the query as a program.
func (p *collPane) askCode(a *App, stages bson.A) {
	c, _ := a.lookup(p.conn)
	names := mdb.Languages()
	a.dialog = &dialog{title: "Code", question: "Write the query in this language:", items: names, pick: func(i int) tea.Cmd {
		text := mdb.Code(names[i], c.URI, p.source(stages))
		a.dialog = &dialog{title: names[i] + " (copied)", question: "The code has no password.", body: &textView{text: strings.TrimSuffix(text, "\n")}}
		return copyText(text)
	}}
}

// savedQuery makes the entry for the store. name is "" for a recent query.
func (p *collPane) savedQuery(name string) workspace.SavedQuery {
	q := workspace.SavedQuery{Name: name, Connection: p.conn, Collection: p.ns(), Time: time.Now()}
	if p.part == partStages {
		for _, s := range p.agg.stages {
			q.Stages = append(q.Stages, workspace.SavedStage{Operator: s.op, Body: s.body, Off: s.off})
		}
		return q
	}
	q.Fields = map[string]string{}
	for i, t := range p.inputs {
		if text := strings.TrimSpace(t.Text()); text != "" {
			q.Fields[queryNames[i]] = text
		}
	}
	return q
}

// keepRecent saves a query that ran. An error is not important.
func (p *collPane) keepRecent(a *App, q workspace.SavedQuery) {
	if a.store != nil && len(q.Fields)+len(q.Stages) > 0 {
		_ = a.store.SaveQuery(q)
	}
}

func (p *collPane) askSave(a *App) {
	q := p.savedQuery("")
	switch {
	case a.store == nil:
		a.note("There is no config folder, so the app cannot save the query")
		return
	case len(q.Fields)+len(q.Stages) == 0:
		a.note("There is nothing to save")
		return
	}
	a.askText("Save", "Name of the query:", "", func(value string) tea.Cmd {
		if value == "" {
			return nil
		}
		q.Name = value
		if err := a.store.SaveQuery(q); err != nil {
			a.note("Cannot save the query: " + reason(err))
			return nil
		}
		a.note("Saved " + head(value, 30))
		return nil
	})
}

// showSaved lists the saved and the recent queries, or the pipelines.
func (p *collPane) showSaved(a *App) {
	if a.store == nil {
		return
	}
	all, err := a.store.Queries()
	if err != nil {
		a.note("Cannot read the queries: " + reason(err))
		return
	}
	pipelines := p.part == partStages
	all = slices.DeleteFunc(all, func(q workspace.SavedQuery) bool {
		mine := q.Connection == p.conn && q.Collection == p.ns()
		return (len(q.Stages) > 0) != pipelines || !mine && q.Name == ""
	})
	slices.SortStableFunc(all, func(x, y workspace.SavedQuery) int { // the ones with a name first
		return map[bool]int{true: 1}[x.Name == ""] - map[bool]int{true: 1}[y.Name == ""]
	})
	if len(all) == 0 {
		a.note("There are no saved queries yet")
		return
	}
	d := &dialog{title: "Saved and recent", question: "Type to filter:"}
	for _, q := range all {
		text := ""
		for _, name := range queryNames {
			if v := q.Fields[name]; v != "" {
				text += name + " " + oneLine(v) + "  "
			}
		}
		for _, s := range q.Stages {
			text += s.Operator + " "
		}
		name := q.Name
		if name == "" {
			name = q.Time.Format("01-02 15:04")
		} else if name = "★ " + name; q.Collection != p.ns() {
			name += " (" + q.Collection + ")"
		}
		d.items = append(d.items, name+"  "+text)
		d.search = append(d.search, strings.ToLower(name+" "+text))
	}
	d.hints = []hint{{"enter", "Use"}, {"delete", "Delete"}, {"esc", "Close"}}
	d.keys = map[string]func(int) tea.Cmd{"delete": func(int) tea.Cmd {
		if len(d.shown) == 0 {
			return nil
		}
		if err := a.store.DeleteQuery(all[d.shown[d.cursor]].ID); err != nil {
			a.note("Cannot delete the query: " + reason(err))
		}
		a.dialog = nil
		p.showSaved(a)
		return nil
	}}
	d.pick = func(i int) tea.Cmd {
		q := all[i]
		if pipelines {
			p.agg.stages = nil
			for _, s := range q.Stages {
				p.agg.stages = append(p.agg.stages, stage{op: s.Operator, body: s.Body, off: s.Off})
			}
			p.agg.cursor = max(len(p.agg.stages)-1, 0)
			return p.preview(a)
		}
		for i, name := range queryNames {
			p.inputs[i].setText(q.Fields[name])
			p.more = p.more || i > 0 && q.Fields[name] != ""
		}
		return p.find(a)
	}
	d.filter()
	a.dialog = d
}

// newDocument opens the form for a new document.
func (p *collPane) newDocument(a *App) tea.Cmd {
	return p.askInsert(a, bson.D{{Key: "_id", Value: bson.NewObjectID()}, {Key: "", Value: ""}})
}

func (p *collPane) buttonRows() int {
	if p.part == partDocs {
		return 1
	}
	return 0
}

// docButtons is a line with the main actions for documents.
func (p *collPane) docButtons(a *App, x, y, w int) string {
	s := &strip{a: a, x: x, y: y, w: w}
	s.add("", " ", nil)
	buttons := [][2]string{{"+ Add document", "a"}, {"Import", "I"}}
	if p.docs != nil && len(p.docs.docs) > 0 {
		buttons = [][2]string{{"+ Add document", "a"}, {"Edit", "e"}, {"Delete", "d"}, {"Import", "I"}, {"Export", "x"}}
	}
	for i, b := range buttons {
		style := th.button
		if i == 0 {
			style = th.selected
		}
		s.add(style, " "+b[0]+" ", func() tea.Cmd { p.toDocs(a); return p.key(a, keyPress(b[1]), true) })
		s.add("", " ", nil)
	}
	return s.end("", nil, 0)
}

// drawInline draws the filter, the buttons and the documents below the editor.
func (p *collPane) drawInline(a *App, r rect, focused bool) []string {
	if r.h <= 5 { // a low panel shows only the documents
		return p.drawMain(a, r, focused)
	}
	rows := append(p.drawQuery(a, rect{r.x, r.y, r.w, 1}, focused && p.typing), p.docButtons(a, r.x, r.y+1, r.w))
	if r.h >= 12 {
		rows = append(rows, strings.Repeat(" ", r.w))
	}
	n := len(rows)
	return append(rows, p.drawMain(a, rect{r.x, r.y + n, r.w, r.h - n}, focused && !p.typing)...)
}
