package ui

import (
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/workspace"
)

// homeView is the screen at the start. The app connects to nothing before the
// user picks a connection.
type homeView struct {
	list
	want string // the connection that opens now; the app leaves the screen after it
}

// ShowHome shows the home screen. The app has no such screen if the user gave a
// file at the start.
func (a *App) ShowHome() {
	if a.temp != nil || a.open != "" {
		return
	}
	a.goHome()
}

func (a *App) goHome() {
	h := &homeView{}
	h.cursor = max(slices.IndexFunc(a.w.Connections, func(c workspace.Connection) bool { return c.Name == a.current() }), 0)
	a.home, a.comp = h, nil
}

// leaveHome shows the main screen without a new connection.
func (a *App) leaveHome() {
	a.home = nil
	a.auto = autoState{a.w, a.picked} // the app does not connect by itself now
}

// useConn shows the main screen with the connection.
func (a *App) useConn(name string) tea.Cmd {
	a.home, a.picked = nil, name
	cmd := a.showConn(name)
	if a.pane() == nil {
		a.focusOn(schemaID)
	}
	a.resize()
	return cmd
}

// showConn shows what belongs to the kind of the connection: the databases of
// MongoDB, or a text for SQL. The open files stay as they are.
func (a *App) showConn(name string) tea.Cmd {
	c, _ := a.lookup(name)
	t := a.tab()
	if p := a.pane(); p != nil {
		if conn, _ := p.of(); conn == name {
			return nil
		}
	}
	if c.Driver == "mongodb" {
		if t != nil && t.pane == nil && workspace.IsScript(t.file.Path) {
			return nil
		}
		return a.openDatabases(name)
	}
	if t == nil || t.pane == nil {
		return nil
	}
	if i := slices.IndexFunc(a.tabs, func(t *tab) bool { return t.pane == nil }); i >= 0 {
		a.active = i
	} else {
		a.newTemp()
	}
	return nil
}

func (a *App) homeKey(k string) tea.Cmd {
	h, all := a.home, a.w.Connections
	h.key(k, len(all), 10)
	name := ""
	if len(all) > 0 {
		name = all[h.cursor].Name
	}
	switch k {
	case "ctrl+q":
		return a.askQuit()
	case "f1", "?":
		a.showHelp()
	case "ctrl+o", "o":
		a.askSwitch()
	case "a", "alt+n":
		return a.openForm("")
	case "esc":
		a.leaveHome()
	case "enter":
		if name == "" {
			return a.openForm("")
		}
		h.want = name
		d, cmd := a.conn(name)
		if d != nil {
			return a.useConn(name)
		} else if s := a.conns[name]; s != nil && cmd == nil { // it opens already, so it can ask now
			s.quiet, s.input = false, a.inputs
		}
		return cmd
	case "e":
		if name == "" {
			return nil
		}
		if why := a.busy(name); why != "" {
			a.note(why)
			return nil
		}
		return a.askLost(name, "Edit the connection "+head(name, 30), func() tea.Cmd { return a.openForm(name) })
	case "d", "delete":
		if name == "" {
			return nil
		}
		if why := a.busy(name); why != "" {
			a.note(why)
			return nil
		}
		a.askDelete(name)
	case "i":
		a.showDetails(name)
	}
	return nil
}

var homeHints = []hint{{"enter", "Connect"}, {"a", "New connection"}, {"e", "Edit"}, {"d", "Delete"}, {"o", "Open a folder"}, {"esc", "Skip"}, {"f1", "Help"}, {"ctrl+q", "Quit"}}

// homeScreen draws the logo and the saved connections in the middle.
func (a *App) homeScreen() []string {
	h, all := a.home, a.w.Connections
	body := a.height - 2
	w := min(a.width-4, 84)
	left := (a.width - w) / 2
	var rows []string
	center := func(style, text string) {
		line, _ := fitStyled(strings.Repeat(" ", max((w-widths.StringWidth(text))/2, 0))+paint(style, text), w)
		rows = append(rows, line)
	}
	blank := func() { rows = append(rows, strings.Repeat(" ", w)) }
	for _, line := range logo {
		center(th.accent, line)
	}
	blank()
	center(th.muted, icons.workspace+safe(filepath.Base(a.w.Root), 60))
	blank()
	listH := max(min(max(len(all), 3), body-len(rows)-5), 1)
	var items []string
	if len(all) == 0 {
		items = pad(wrap("\n  No connections yet. Press a to add the first one.", w-2, listH), w-2, listH)
	} else {
		items = pad(h.view(len(all), w-2, listH, true, func(i int) string {
			conn := all[i]
			state, style := "", th.muted
			switch s := a.conns[conn.Name]; {
			case s == nil:
			case s.source() != nil:
				state, style = "● connected", th.ok
			case s.opening:
				state, style = "Connecting…", th.warn
			case s.failed != nil:
				state, style = "✕ failed", th.bad
			}
			const driverW, stateW = 10, 13
			nameW := (w - 2 - driverW - stateW - 4) * 45 / 100
			placeW := w - 2 - driverW - stateW - 4 - nameW
			return " " + paint(th.table, icons.conn) + fit(conn.Name, nameW-widths.StringWidth(icons.conn)) + " " + paint(th.view, fit(conn.Driver, driverW)) + " " +
				paint(th.muted, fit(serverPlace(a.config(conn)), placeW)) + " " + paint(style, fit(state, stateW))
		}), w-2, listH)
	}
	listY := len(rows) + 1
	rows = append(rows, frame("Choose a connection", w, listH+2, true, items)...)

	top := max((body-len(rows))/3, 0)
	lines := make([]string, 0, a.height)
	side := strings.Repeat(" ", left)
	for range top {
		lines = append(lines, strings.Repeat(" ", a.width))
	}
	for _, row := range rows {
		lines = append(lines, side+row+strings.Repeat(" ", a.width-left-w))
	}
	lines = pad(lines, a.width, body)
	a.zone(rect{left + 1, top + listY, w - 2, listH}, func(_, y int) tea.Cmd {
		if i := h.top + y; i < len(all) {
			h.cursor, h.free = i, false
			return a.homeKey("enter")
		}
		return nil
	}, func(by int) tea.Cmd { h.scroll(by, len(all), listH); return nil })

	s := &strip{a: a, y: a.height - 2, w: a.width}
	s.add("", " ", nil)
	a.addHints(s, homeHints, 0)
	return append(lines, s.end("", nil, 0), a.status(shownConn{state: &connState{}}))
}
