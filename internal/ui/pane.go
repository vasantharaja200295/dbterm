package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

// pane is a tab that shows something else than a text. It fills the box of the
// editor, with a height of its own, and the box of the results.
type pane interface {
	name() string
	top(body int) int // the rows in the upper box
	drawTop(a *App, r rect, focused bool) []string
	title(a *App) string
	drawMain(a *App, r rect, focused bool) []string
	key(a *App, m tea.KeyPressMsg, main bool) tea.Cmd
	hints(main bool) []hint
	input() *tab              // the text with the cursor in the upper box, or nil
	connected(a *App) tea.Cmd // the connection opened
	changed(a *App) tea.Cmd   // a run in the shell can have changed the data
	look(a *App) tea.Cmd      // runs after each message while the pane is active
	moved(conn string)        // the connection has new settings or a new name
	of() (conn, id string)    // what the pane shows
	close()
}

// thenMsg brings the result of some work back to Update.
type thenMsg struct{ then func() tea.Cmd }

// work runs f beside the screen. f returns what Update does with the result.
func work(f func() func() tea.Cmd) tea.Cmd {
	return func() tea.Msg { return thenMsg{f()} }
}

// pane returns the pane of the active tab, or nil.
func (a *App) pane() pane {
	if t := a.tab(); t != nil {
		return t.pane
	}
	return nil
}

// openPane shows the pane in a tab. If there is a tab for the same thing, that
// one gets the focus, and open is false.
func (a *App) openPane(p pane) (open bool) {
	conn, id := p.of()
	for i, t := range a.tabs {
		if t.pane != nil {
			if c, other := t.pane.of(); c == conn && other == id {
				a.active, a.focus = i, resultsID
				return false
			}
		}
	}
	t := a.tempTab("\x00" + conn + "\x00" + id) // never the name of a file
	t.pane = p
	a.tabs = append(a.tabs, t)
	a.active, a.focus = len(a.tabs)-1, resultsID
	return true
}

// paneTakesTab tells if tab moves in the lower box of the pane.
func (a *App) paneTakesTab() bool {
	if p := a.inlineColl(); p != nil && a.focus == resultsID {
		return p.typing
	}
	p, ok := a.pane().(*collPane)
	return ok && a.focus == resultsID && p.part == partSchema && p.schema.s != nil
}

func (a *App) eachPane(conn string, f func(pane) tea.Cmd) tea.Cmd {
	var cmds []tea.Cmd
	for _, t := range a.tabs {
		if t.pane != nil {
			if c, _ := t.pane.of(); c == conn {
				cmds = append(cmds, f(t.pane))
			}
		}
	}
	if s := a.conns[conn]; s != nil && s.coll != nil {
		cmds = append(cmds, f(s.coll))
	}
	return tea.Batch(cmds...)
}

func (a *App) paneConnected(conn string) tea.Cmd {
	return a.eachPane(conn, func(p pane) tea.Cmd { return p.connected(a) })
}

func (a *App) paneChanged(conn string) tea.Cmd {
	return a.eachPane(conn, func(p pane) tea.Cmd { return p.changed(a) })
}

// paneKey handles a key in the upper box. A text there gets the
// autocomplete list.
func (a *App) paneKey(p pane, m tea.KeyPressMsg) tea.Cmd {
	if m.String() == "ctrl+space" && p.input() != nil {
		return a.openComplete()
	}
	cmd := p.key(a, m, false)
	if a.pane() == p && p.input() != nil {
		cmd = tea.Batch(cmd, a.autoComplete(m))
	}
	return cmd
}

// textConn returns the connection for the names in the text of textTab.
func (a *App) textConn() string {
	if p := a.pane(); p != nil {
		conn, _ := p.of()
		return conn
	}
	return a.current()
}

// textTab returns the text that gets the typed letters, or nil.
func (a *App) textTab() *tab {
	switch {
	case a.dialog != nil:
		if e := a.dialog.edit; e != nil && e.save != nil {
			return e.tab
		}
		if s := a.dialog.sheet; s != nil && s.pane != nil {
			return s.at.in
		}
		return nil
	case a.focus == resultsID && a.inlineColl() != nil && a.inlineColl().typing:
		return a.inlineColl().input()
	case a.focus != editorID:
		return nil
	case a.pane() != nil:
		return a.pane().input()
	}
	return a.tab()
}

// textKey gives a key to the text of textTab.
func (a *App) textKey(m tea.KeyPressMsg) tea.Cmd {
	switch {
	case a.dialog != nil && a.dialog.sheet != nil:
		return a.dialog.sheet.at.typed(m)
	case a.dialog != nil:
		cmd, note := a.dialog.edit.tab.key(m)
		a.dialog.edit.note = note
		return cmd
	case a.focus == resultsID && a.inlineColl() != nil:
		return a.inlineColl().key(a, m, false)
	case a.pane() != nil:
		return a.pane().key(a, m, false)
	}
	return a.editorKey(m)
}

func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' }), " ")
}

// newInput makes a text of one line with the colors of the shell.
func newInput(text string) *tab {
	t := newTab(workspace.NewFile(""))
	t.code, t.bare, t.dialect = true, true, sqltext.Mongo
	t.set(snapshot{text, len(text)})
	return t
}

// setText changes the text of an input. The user can undo it.
func (t *tab) setText(s string) {
	if s != t.Text() {
		t.push(snapshot{t.Text(), t.Offset()})
		t.set(snapshot{s, len(s)})
	}
}

// drawInput draws a line with a name and a text, and makes it clickable.
func (a *App) drawInput(t *tab, name, hint string, r rect, focused bool, click func()) string {
	nameW := widths.StringWidth(name)
	w := r.w - nameW
	if t.size != [2]int{w, 1} {
		t.resize(w, 1)
	}
	at := rect{r.x + nameW, r.y, w, 1}
	a.zone(rect{r.x, r.y, r.w, 1}, func(x, y int) tea.Cmd {
		click()
		if x >= nameW {
			a.clickText(t, x-nameW, y, at)
		}
		return nil
	}, nil)
	style := th.muted
	if focused {
		style, a.textAt = th.accent+bold, at
	}
	if t.Text() == "" && !focused {
		return paint(style, name) + paint(th.lineNo, fit(hint, w))
	}
	return paint(style, name) + t.view(w, focused)[0]
}

// editText opens an editor for a text with more than one line.
func (a *App) editText(title, about, text string, p *collPane, save func(text string) (tea.Cmd, string)) {
	t := newTab(workspace.NewFile(""))
	t.code, t.dialect = true, sqltext.Mongo
	t.set(snapshot{text, 0})
	if t.Text() != text {
		a.note("Not editable: the text is too long, or it has a character that the editor cannot keep")
		return
	}
	e := &cellEdit{tab: t, known: true, save: save, head: about, pane: p}
	e.resize(a.width, a.height)
	a.dialog = &dialog{title: title, edit: e}
}

// askText asks for one line of text.
func (a *App) askText(title, question, value string, done func(value string) tea.Cmd) {
	a.dialog = &dialog{title: title, question: question, value: value, done: func(value string) tea.Cmd { return done(strings.TrimSpace(value)) }}
}

// askTyped asks for the name of a thing before the app deletes it.
func (a *App) askTyped(title, question, name string, act func() tea.Cmd) {
	a.askText(title, question+"\nType the name to confirm: "+cleanCell(name), "", func(value string) tea.Cmd {
		if value != name {
			a.note("The name is different. Nothing is deleted.")
			return nil
		}
		return act()
	})
}
