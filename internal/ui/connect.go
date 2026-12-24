package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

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
	name, err := sqltext.ConnName(text)
	if err != nil {
		return "", err
	}
	if name != "" {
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
	return cmp.Or(a.local, a.w.Default)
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
		a.listConns("", "")
		return
	}
	if t.pane != nil { // the tab belongs to its connection, so a pick makes a new tab
		a.listConns(t.connKey, "")
		pick := a.dialog.pick
		a.dialog.pick = func(i int) tea.Cmd {
			a.newTemp()
			key := t.connKey
			old := a.choices[key]
			cmd := pick(i)
			a.choose(a.tab().connKey, a.choices[key])
			a.choose(key, old)
			return cmd
		}
		return
	}
	fixed := ""
	name, err := sqltext.ConnName(t.Text())
	if err != nil {
		fixed = err.Error()
	} else if name != "" {
		fixed = "This file uses @conn " + name + ". Change the comment to use a different connection."
	}
	// The user can still add and edit connections in the list.
	a.listConns(t.connKey, fixed)
}

// listConns lets the user pick the connection of the file with the key, or of
// the app without a tab if key is "". If fixed is set, a pick shows this text
// and changes nothing.
func (a *App) listConns(key, fixed string) {
	all := a.w.Connections
	if a.temp != nil {
		all = append([]workspace.Connection{*a.temp}, all...)
	}
	question := "Use this connection:"
	switch {
	case len(all) == 0:
		question = "There are no connections yet."
	case fixed != "":
		question = fixed
	}
	d := &dialog{title: "Connections", question: question,
		hints: []hint{{"a", "New"}, {"enter", "Use"}, {"e", "Edit"}, {"d", "Delete"}, {"x", "Disconnect"}, {"esc", "Close"}}}
	for i, c := range all {
		text := c.Name + " (" + c.Driver + ")"
		if c.ReadOnly {
			text += " READ-ONLY"
		}
		if s := a.conns[c.Name]; s != nil && s.source() != nil {
			text += "  ● connected"
		}
		d.items = append(d.items, cleanCell(text))
		if c.Name == a.current() {
			d.cursor = i
		}
	}
	d.pick = func(i int) tea.Cmd {
		if fixed != "" {
			a.note(fixed)
			return nil
		}
		a.picked = all[i].Name
		if key != "" {
			a.choose(key, a.picked)
		}
		if a.Auto && a.current() == a.picked { // the user asked for it, so it can ask for a password
			_, cmd := a.conn(a.picked)
			return cmd
		}
		return nil
	}
	// change calls f with the name, if the user can change connection i.
	change := func(f func(name string) tea.Cmd) func(int) tea.Cmd {
		return func(i int) tea.Cmd {
			if i < 0 {
				return nil
			}
			name, refused := all[i].Name, ""
			if a.temp != nil && i == 0 {
				refused = head(name, 30) + " is from the command line, so the app does not save it"
			} else {
				refused = a.busy(name)
			}
			if refused != "" {
				a.dialog = nil
				a.note(refused)
				return nil
			}
			return f(name)
		}
	}
	d.keys = map[string]func(int) tea.Cmd{
		"a": func(int) tea.Cmd { return a.openForm("") },
		"e": change(func(name string) tea.Cmd { // the save closes the connection
			return a.askLost(name, "Edit the connection "+head(name, 30), func() tea.Cmd { return a.openForm(name) })
		}),
		"d": change(a.askDelete),
		"x": func(i int) tea.Cmd {
			if i < 0 {
				return nil
			}
			a.dialog = nil
			return a.askDisconnect(all[i].Name)
		},
	}
	a.dialog = d
}

// askDisconnect closes a connection. It asks first if the user loses something.
func (a *App) askDisconnect(name string) tea.Cmd {
	s := a.conns[name]
	switch {
	case s == nil || s.source() == nil && !s.opening:
		a.note("The connection is not open")
		return nil
	case s.running() || s.write != nil || s.export != nil:
		a.note(head(name, 30) + " is busy. Press alt+x to stop it first.")
		return nil
	}
	act := func() tea.Cmd {
		c, _ := a.lookup(name)
		if a.conns[name] != s { // it is gone
			return nil
		}
		if a.off == nil {
			a.off = map[string]bool{}
		}
		a.off[name] = true
		a.note("Disconnected from " + head(name, 30))
		return a.replaced(name, c)
	}
	var lost []string
	if s.db != nil && s.db.TxOpen() {
		lost = append(lost, "The open transaction will roll back.")
	}
	if text := a.lost(name); text != "" {
		lost = append(lost, text)
	}
	if len(lost) == 0 {
		return act()
	}
	a.ask("Disconnect from "+head(name, 30)+"? "+strings.Join(lost, " "), act)
	return nil
}

// target returns the connection for a run of the text. If there is none, it
// tells the user, or shows the connection list.
func (a *App) target(key, text string) (workspace.Connection, bool) {
	name, err := a.connOf(key, text)
	switch {
	case err != nil:
		a.note(err.Error())
	case name == "" && len(a.w.Connections) == 0:
		a.note("There are no connections. Press ctrl+t to add one.")
	case name == "":
		a.listConns(key, "")
	default:
		return a.lookup(name)
	}
	return workspace.Connection{}, false
}

const (
	keepText = "The password store failed. The app keeps the password until it quits."
	loseText = "The password store failed. The app asks for the password again."
	oldText  = "The password store failed. It still has the old password."
)

// secretKey returns the key of the password, or "" if there is no server.
func secretKey(c db.Config) string {
	if c.Driver == "postgres" || c.Driver == "mysql" || c.Driver == "mongodb" && c.User != "" {
		return db.SecretKey(c)
	}
	return ""
}

// refusedError puts the cause first. The text of the driver starts with the
// other tries of the connect, and a small panel shows only the start.
func refusedError(err error) error {
	return fmt.Errorf("The server refused the password.\n%w", err)
}

// storeWrite returns the command for a write to the credential store. The
// writes run one after the other, and a quit waits for them. The system can
// show its own window, so no call of the store runs in Update.
func (a *App) storeWrite(write func() tea.Msg) tea.Cmd {
	before, done := a.stored, make(chan struct{})
	a.stored = done
	a.writes.Add(1)
	return func() tea.Msg {
		defer a.writes.Done()
		defer close(done)
		<-before
		return write()
	}
}

// storeMsg tells that the credential store gave an error. If key is set, the
// app keeps the password. It can come late, also after a workspace switch.
type storeMsg struct{ note, key, password string }

func (a *App) storeNews(m storeMsg) {
	if _, newer := a.passwords[m.key]; m.key != "" && !newer && !a.refused[m.key] {
		a.passwords[m.key] = m.password
	}
	a.drop(m.note) // show it one time
	a.note(m.note)
}

// passwordMsg tells that a connect needs a password from the user.
type passwordMsg struct {
	name string
	req  int
}

func (a *App) askPassword(m passwordMsg) tea.Cmd {
	s := a.conns[m.name]
	if a.quitting || s == nil || s.req != m.req {
		return nil
	}
	if s.quiet && !(s.running() && !s.run.started) {
		s.locked = true
		return a.stopConnect(s)
	}
	// The question must not take keys that the user types for something else.
	// Two runs can have the same number, so a different question can be open.
	if s.input != a.inputs || a.dialog != nil {
		a.note("The password question did not open. Press the key again.")
		return a.stopConnect(s)
	}
	c, _ := a.lookup(m.name)
	msg := connMsg{name: m.name, req: m.req, cfg: a.config(c), typed: true}
	server, _ := serverConfig(msg.cfg) // conn checked it
	question := "Password for this server:"
	if a.refused[secretKey(msg.cfg)] {
		question = "The server refused the last password. Password for this server:"
	}
	// The user must see where the password goes, so no other value can move or
	// copy the line of the host.
	line := func(name, value string) string {
		return "\n" + cut(name+cleanCell(head(value, 70)), min(a.width-4, 70))
	}
	if server.Driver == "mongodb" {
		address, _ := db.ParseAddress(server.URI)
		question += line("User: ", server.User) + line("User database: ", address.AuthDB()) + "\nHost: " + cleanCell(head(address.Hosts, 70))
	} else {
		question += line("User: ", server.User) + line("Database: ", server.Database) +
			"\nPort: " + strconv.Itoa(server.Port) + "\nHost: " + cleanCell(head(server.Host, 70))
	}
	a.dialog = &dialog{title: "Password", question: question, secret: true,
		done: func(password string) tea.Cmd {
			msg.password = password
			return msg.open(a.ctx)
		},
		cancel: func() tea.Cmd { return a.stopConnect(s) }}
	return nil
}

// stopConnect ends a connect without a password. The run that waits for it
// ends too, and sends nothing.
func (a *App) stopConnect(s *connState) tea.Cmd {
	s.opening, s.schema.loading = false, false
	if s.running() && !s.run.started {
		s.run.end(context.Canceled)
		return a.runNews(s.run)
	}
	return nil
}

// withoutLineEnd removes one line end, which often comes with a copy.
func withoutLineEnd(s string) string {
	if short, ok := strings.CutSuffix(s, "\r\n"); ok {
		return short
	}
	if short, ok := strings.CutSuffix(s, "\n"); ok {
		return short
	}
	return strings.TrimSuffix(s, "\r")
}

// busy tells why the app cannot change the connection now, or returns "".
func (a *App) busy(name string) string {
	if s := a.conns[name]; s != nil && s.write != nil {
		return head(name, 30) + " has an active write"
	} else if s != nil && s.export != nil {
		return head(name, 30) + " has an active export"
	} else if s.running() || s != nil && s.db != nil && s.db.TxOpen() {
		return head(name, 30) + " has an active query or an open transaction"
	}
	return ""
}

// usesKey tells if a saved connection has the key, except the one
// with the name.
func (a *App) usesKey(key, except string) bool {
	return slices.ContainsFunc(a.w.Connections, func(c workspace.Connection) bool {
		return c.Name != except && secretKey(a.config(c)) == key
	})
}

// saveConns writes the connections. On an error nothing changes, and it
// returns the text for the user.
func (a *App) saveConns(standard string, conns []workspace.Connection) string {
	next := *a.w // a command can read the old one
	next.Default, next.Connections = standard, conns
	switch err := next.Save(); {
	case errors.Is(err, workspace.ErrChanged):
		return "The connections changed on disk. Start dbterm again to load them."
	case err != nil:
		return "Cannot save the connections: " + reason(err)
	}
	a.w = &next
	return ""
}

// replaced updates the app after a save. The connection old is now c, or it is
// deleted if c has no name. The app forgets its database, tree and results.
func (a *App) replaced(old string, c workspace.Connection) tea.Cmd {
	for key, name := range a.choices {
		if name == old {
			if a.choices[key] = c.Name; c.Name == "" {
				delete(a.choices, key)
			}
		}
	}
	for _, t := range slices.Clone(a.tabs) {
		if t.pane == nil {
			continue
		}
		if conn, _ := t.pane.of(); conn != old {
			continue
		}
		if t.pane.moved(c.Name); c.Name == "" {
			a.closeTab(t)
		}
	}
	if a.local == old {
		a.local = c.Name
	}
	if a.picked == old {
		a.picked = c.Name
	}
	s := a.conns[old]
	if s == nil {
		return nil
	}
	delete(a.conns, old) // late messages have no state now
	if s.table.cancel != nil {
		s.table.cancel()
	}
	d := s.source()
	if d == nil {
		return nil
	}
	return func() tea.Msg { d.Close(); return nil }
}

// movePassword updates the passwords after a save. The connection old is now c.
// Each of them can be empty. If typed is set, the user changed the password,
// and "" removes it.
func (a *App) movePassword(old, c workspace.Connection, typed bool, password string) tea.Cmd {
	from, to := a.config(old), a.config(c)
	fromKey, toKey := secretKey(from), secretKey(to)
	set := typed && password != "" && toKey != ""
	move := !typed && fromKey != "" && toKey != "" && fromKey != toKey
	drop := fromKey != "" && (typed && password == "" && fromKey == toKey || !a.usesKey(fromKey, ""))
	// A different connection to the same place keeps its password. If it is not
	// in memory, only the store knows if there is one.
	shared := move && a.usesKey(toKey, c.Name)
	if _, has := a.passwords[toKey]; shared && has {
		move, shared = false, false
	}
	if !set && !move && !drop {
		return nil
	}
	known := set
	if move {
		password, known = a.passwords[fromKey]
	}
	if known && !shared {
		a.passwords[toKey] = password
		delete(a.refused, toKey)
	}
	if drop {
		delete(a.passwords, fromKey)
		delete(a.refused, fromKey)
	}
	return a.storeWrite(func() tea.Msg {
		if move && !known {
			var err error
			if password, known, err = db.GetPassword(from); err != nil {
				return storeMsg{note: loseText}
			}
		}
		if shared {
			_, has, err := db.GetPassword(to)
			if err != nil {
				return storeMsg{note: loseText}
			}
			known = known && !has
		}
		if known && db.SetPassword(to, password) != nil {
			return storeMsg{keepText, toKey, password}
		}
		if drop && db.DeletePassword(from) != nil {
			return storeMsg{note: oldText}
		}
		return nil
	})
}

func (a *App) askDelete(name string) tea.Cmd {
	a.ask(strings.TrimSpace("Delete the connection "+cleanCell(head(name, 60))+"? The app also deletes its password, if no other connection uses it. "+a.lost(name)),
		func() tea.Cmd { return a.deleteConn(name) })
	return nil
}

func (a *App) deleteConn(name string) tea.Cmd {
	old, ok := a.w.Find(name)
	if !ok {
		return nil
	}
	if text := a.busy(name); text != "" {
		a.note(text)
		return nil
	}
	standard := a.w.Default
	if standard == name {
		standard = ""
	}
	conns := slices.DeleteFunc(slices.Clone(a.w.Connections), func(c workspace.Connection) bool { return c.Name == name })
	before := a.current()
	if text := a.saveConns(standard, conns); text != "" {
		a.note(text)
		return nil
	}
	cmd := tea.Batch(a.replaced(name, workspace.Connection{}), a.movePassword(old, workspace.Connection{}, false, ""))
	text := "Deleted " + head(name, 30)
	if now := a.current(); now != before {
		if now == "" {
			now = "none"
		}
		text = "Current connection: " + head(now, 30) + ". " + text
	}
	a.note(text)
	return cmd
}
