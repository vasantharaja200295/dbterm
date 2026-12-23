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
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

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
	question := "Use this connection:"
	if len(all) == 0 {
		question = "The workspace has no connections."
	}
	d := &dialog{title: "Connections", question: question + "\nenter use   a add   e edit   d delete   esc close"}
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
	// change calls f with the name, if the user can change connection i.
	change := func(f func(name string) tea.Cmd) func(int) tea.Cmd {
		return func(i int) tea.Cmd {
			if i < 0 {
				return nil
			}
			name, refused := all[i].Name, ""
			if a.temp != nil && i == 0 {
				refused = head(name, 30) + " is from the command line, not from the workspace"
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
		"e": change(a.openForm),
		"d": change(a.askDelete),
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
	case name == "" && len(a.w.Connections) == 0:
		a.note("The workspace has no connections. Press ctrl+t to add one.")
	case name == "":
		a.listConns(key)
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
	if c.Driver == "postgres" || c.Driver == "mysql" {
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
// app keeps the password.
type storeMsg struct{ note, key, password string }

func (a *App) storeNews(m storeMsg) {
	if m.key != "" {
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
	// The question must not take keys that the user types for something else.
	if s.input != a.inputs || a.dialog != nil {
		a.note("The password question did not open. Press the key again.")
		return a.stopConnect(s)
	}
	c, _ := a.lookup(m.name)
	msg := connMsg{name: m.name, req: m.req, cfg: a.config(c), typed: true}
	server, _ := db.ServerConfig(msg.cfg) // conn checked it
	question := "Password for this server:"
	if a.refused[secretKey(msg.cfg)] {
		question = "The server refused the last password. Password for this server:"
	}
	// The user must see where the password goes, so no other value can move or
	// copy the line of the host.
	line := func(name, value string) string {
		return "\n" + cut(name+cleanCell(head(value, 70)), min(a.width-4, 70))
	}
	question += line("User: ", server.User) + line("Database: ", server.Database) +
		"\nPort: " + strconv.Itoa(server.Port) + "\nHost: " + cleanCell(head(server.Host, 70))
	a.dialog = &dialog{title: "Password", question: question, secret: true,
		done: func(password string) tea.Cmd {
			if a.conns[m.name] != s {
				return nil
			}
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
	if s := a.conns[name]; s.running() || s != nil && s.db != nil && s.db.TxOpen() {
		return head(name, 30) + " has an active query or an open transaction"
	}
	return ""
}

// usesKey tells if a connection of the workspace has the key, except the one
// with the name.
func (a *App) usesKey(key, except string) bool {
	return slices.ContainsFunc(a.w.Connections, func(c workspace.Connection) bool {
		return c.Name != except && secretKey(a.config(c)) == key
	})
}

// saveConns writes the workspace file. On an error nothing changes, and it
// returns the text for the user.
func (a *App) saveConns(standard string, conns []workspace.Connection) string {
	next := *a.w // a command can read the old one
	next.Default, next.Connections = standard, conns
	switch err := next.Save(); {
	case errors.Is(err, workspace.ErrChanged):
		return "workspace.toml changed on disk. Start dbterm again to load it."
	case err != nil:
		return "Cannot save workspace.toml: " + reason(err)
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
	if s.db == nil {
		return nil
	}
	return func() tea.Msg { s.db.Close(); return nil }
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
	if !set && !move && !drop {
		return nil
	}
	// A different connection to the same place keeps its password.
	keep := move && a.usesKey(toKey, c.Name)
	known := set
	if move {
		password, known = a.passwords[fromKey]
	}
	if _, has := a.passwords[toKey]; known && !(keep && has) {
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
		if keep {
			if _, has, _ := db.GetPassword(to); has {
				known = false
			}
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

type deleteMsg struct{ name string }

func (a *App) askDelete(name string) tea.Cmd {
	a.ask("Delete the connection "+cleanCell(head(name, 60))+"? The app also deletes its password, if no other connection of the workspace uses it.",
		func() tea.Msg { return deleteMsg{name} })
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

// testLimit is the time of "Test connection". The tests change it.
var testLimit = 10 * time.Second

type field int

const (
	fName field = iota
	fDriver
	fPath
	fHost
	fPort
	fUser
	fDatabase
	fPassword
	fTLS
	fReadOnly
	fieldCount
)

const maxField = 4096 // characters

var (
	fieldNames   = [fieldCount]string{"Name", "Driver", "Path", "Host", "Port", "User", "Database", "Password", "TLS", "Read-only"}
	serverFields = []field{fName, fDriver, fHost, fPort, fUser, fDatabase, fPassword, fTLS, fReadOnly}
	sqliteFields = []field{fName, fDriver, fPath, fReadOnly}
	// The first value is the default.
	fieldChoices = map[field][]string{
		fDriver:   {"postgres", "mysql", "sqlite"},
		fTLS:      {"prefer", "require", "disable"},
		fReadOnly: {"no", "yes"},
	}
)

// form adds or edits a connection.
type form struct {
	old     string // the name of the connection, or "" for a new one
	at      field
	values  [fieldCount]string
	changed bool // the user changed the password
	stored  bool // the password is known, and the user did not change it
	note    string
	test    int // the number of the last test; a change of a value also counts
	cancel  context.CancelFunc
}

// formSecretMsg tells that the credential store has the password of the form.
type formSecretMsg struct{ form *form }

type testMsg struct {
	form *form
	test int
	err  error
}

// openForm shows the form for the connection, or for a new one if name is "".
func (a *App) openForm(name string) tea.Cmd {
	c, _ := a.w.Find(name)
	f := &form{old: name, cancel: func() {}}
	f.values = [fieldCount]string{fName: c.Name, fDriver: c.Driver, fPath: c.Path, fHost: c.Host,
		fUser: c.User, fDatabase: c.Database, fTLS: c.TLS}
	if c.Port != 0 {
		f.values[fPort] = strconv.Itoa(c.Port)
	}
	if c.ReadOnly {
		f.values[fReadOnly] = "yes"
	}
	for at, choices := range fieldChoices {
		if !slices.Contains(choices, f.values[at]) {
			f.values[at] = choices[0]
		}
	}
	a.dialog = &dialog{form: f}
	cfg := a.config(c)
	key := secretKey(cfg)
	if key == "" {
		return nil
	}
	if _, f.stored = a.passwords[key]; f.stored {
		return nil
	}
	stored := a.stored
	return func() tea.Msg {
		<-stored
		if _, found, err := db.GetPassword(cfg); err != nil || !found {
			return nil
		}
		return formSecretMsg{f}
	}
}

func (f *form) fields() []field {
	if f.values[fDriver] == "sqlite" {
		return sqliteFields
	}
	return serverFields
}

// touched forgets the last message and the last test, because a value is new.
func (f *form) touched() {
	f.test++
	f.cancel()
	f.note = ""
}

// insert adds text to the field with the cursor.
func (f *form) insert(s string) {
	if s == "" || fieldChoices[f.at] != nil {
		return
	}
	f.touched()
	if f.at == fPassword {
		f.changed, f.stored = true, false
	}
	if utf8.RuneCountInString(f.values[f.at])+utf8.RuneCountInString(s) > maxField {
		f.note = "The text is too long."
		return
	}
	f.values[f.at] += s
}

func (a *App) formKey(f *form, m tea.KeyPressMsg) tea.Cmd {
	fields, k := f.fields(), m.String()
	move := func(by int) {
		f.at = fields[(slices.Index(fields, f.at)+by+len(fields))%len(fields)]
	}
	choices := fieldChoices[f.at]
	switch {
	case k == "esc" || k == "ctrl+q":
		f.cancel()
		a.dialog = nil
	case k == "tab" || k == "down":
		move(1)
	case k == "shift+tab" || k == "up":
		move(-1)
	case k == "enter":
		return a.saveForm(f)
	case k == "ctrl+t":
		return a.testForm(f)
	case choices != nil:
		by := map[string]int{"right": 1, "space": 1, "left": len(choices) - 1}[k]
		if by != 0 {
			f.touched()
			f.values[f.at] = choices[(slices.Index(choices, f.values[f.at])+by)%len(choices)]
		}
	case k == "backspace":
		f.touched()
		if f.at == fPassword {
			f.changed, f.stored = true, false
		}
		v := f.values[f.at]
		_, size := utf8.DecodeLastRuneInString(v)
		f.values[f.at] = v[:len(v)-size]
	default:
		f.insert(m.Text)
	}
	return nil
}

// refuse shows the text at the form and moves the cursor to the field.
func (f *form) refuse(at field, text string) { f.at, f.note = at, text }

// connection checks the values, except the name. ok is false after a message.
func (f *form) connection() (c workspace.Connection, ok bool) {
	v := f.values
	blank := func(at field) bool { return strings.TrimSpace(v[at]) == "" }
	c = workspace.Connection{Name: strings.TrimSpace(v[fName]), Driver: v[fDriver], ReadOnly: v[fReadOnly] == "yes"}
	if c.Driver == "sqlite" {
		if blank(fPath) {
			f.refuse(fPath, "Give a path of a SQLite file.")
			return c, false
		}
		c.Path = v[fPath]
		return c, true
	}
	if !blank(fPort) {
		port, err := strconv.ParseUint(strings.TrimSpace(v[fPort]), 10, 16)
		if err != nil || port == 0 {
			f.refuse(fPort, "The port must be empty or 1 to 65535.")
			return c, false
		}
		c.Port = int(port)
	}
	switch {
	case blank(fUser):
		f.refuse(fUser, "Give a user name.")
		return c, false
	case blank(fDatabase):
		f.refuse(fDatabase, "Give a database name.")
		return c, false
	}
	c.Host, c.User, c.Database, c.TLS = strings.TrimSpace(v[fHost]), v[fUser], v[fDatabase], v[fTLS]
	return c, true
}

func (a *App) saveForm(f *form) tea.Cmd {
	f.touched()
	name := strings.TrimSpace(f.values[fName])
	_, used := a.lookup(name)
	inComment, _ := sqltext.ConnName("-- @conn " + name)
	switch {
	case name == "":
		f.refuse(fName, "Give a name.")
		return nil
	case used && name != f.old:
		f.refuse(fName, "The name is used. Give a different name.")
		return nil
	case inComment != name:
		f.refuse(fName, "The name does not work in a \"-- @conn\" comment. Give a different name.")
		return nil
	}
	c, ok := f.connection()
	if !ok {
		return nil
	}
	conns, standard := slices.Clone(a.w.Connections), a.w.Default
	var old workspace.Connection
	if f.old == "" {
		if len(conns) == 0 {
			standard = c.Name
		}
		conns = append(conns, c)
	} else {
		i := slices.IndexFunc(conns, func(c workspace.Connection) bool { return c.Name == f.old })
		if i < 0 { // a late answer deleted it
			f.note = "The connection is deleted."
			return nil
		}
		if f.note = a.busy(f.old); f.note != "" {
			return nil
		}
		old, conns[i] = conns[i], c
		if standard == f.old {
			standard = c.Name
		}
	}
	if f.note = a.saveConns(standard, conns); f.note != "" {
		return nil
	}
	a.dialog = nil
	a.note("Saved " + head(c.Name, 30))
	var closeOld tea.Cmd
	if f.old != "" {
		closeOld = a.replaced(f.old, c)
	}
	return tea.Batch(closeOld, a.movePassword(old, c, f.changed, f.values[fPassword]))
}

// testForm connects with the values of the form and closes the connection. It
// saves nothing.
func (a *App) testForm(f *form) tea.Cmd {
	f.touched()
	c, ok := f.connection()
	if !ok {
		return nil
	}
	f.note = "Testing…"
	old, _ := a.w.Find(f.old)
	cfg, oldCfg, password := a.config(c), a.config(old), f.values[fPassword]
	lookup := f.stored && secretKey(cfg) != ""
	if pw, known := a.passwords[secretKey(oldCfg)]; lookup && known {
		password, lookup = pw, false
	}
	m, stored := testMsg{form: f, test: f.test}, a.stored
	ctx, cancel := context.WithCancel(a.ctx)
	f.cancel = cancel
	return func() tea.Msg {
		if lookup {
			<-stored
			if password, _, m.err = db.GetPassword(oldCfg); m.err != nil {
				m.err = errors.New("The password store failed. Type the password.")
				return m
			}
		}
		ctx, stop := context.WithTimeout(ctx, testLimit)
		defer stop()
		d, err := db.Open(ctx, cfg, password)
		if err == nil {
			d.Close()
		} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("The server did not answer in %v", testLimit)
		} else if db.PasswordRefused(err) {
			err = refusedError(err)
		}
		m.err = err
		return m
	}
}

func (f *form) tested(m testMsg) {
	switch {
	case m.test != f.test: // the values changed
	case m.err != nil:
		f.note = m.err.Error()
	default:
		f.note = "Connected"
	}
}

func (f *form) title() string {
	if f.old == "" {
		return "New connection"
	}
	return "Edit " + f.old
}

const formNoteRows = 5

// view draws 18 lines of w columns at most.
func (f *form) view(w int) []string {
	const nameW = 13
	var lines []string
	for _, at := range f.fields() {
		lines = append(lines, f.fieldView(at, nameW, w-nameW))
	}
	lines = append(lines, fit("", w))
	note := wrap(f.note, w, formNoteRows)
	for len(note) < formNoteRows {
		note = append(note, fit("", w))
	}
	return append(append(lines, note...),
		fit("tab, shift+tab, up, down: move   left, right: change a choice", w),
		fit("enter: save   ctrl+t: test connection   esc: close", w))
}

func (f *form) fieldView(at field, nameW, w int) string {
	focused, v := f.at == at, f.values[at]
	name, cursor := fit("  "+fieldNames[at], nameW), ""
	if focused {
		name, cursor = accent+bold+fit("▸ "+fieldNames[at], nameW)+reset, reverse+" "+reset
	}
	if fieldChoices[at] != nil {
		if focused {
			return name + reverse + "< " + v + " >" + reset + fit("", w-len(v)-4)
		}
		return name + fit("  "+v, w)
	}
	name, w = name+"  ", w-2 // below the choices
	switch {
	case at != fPassword:
		v = cleanCell(v)
	case f.stored:
		v = strings.Repeat("•", 8) // not the true length
	default:
		v = dots(v, w)
	}
	v = cutLeft(v, w-1)
	w -= widths.StringWidth(v + ansi.Strip(cursor))
	hint := ""
	if v == "" {
		switch at {
		case fPath:
			hint = "from the workspace folder, or a full path"
		case fHost, fPort:
			server, _ := db.ServerConfig(db.Config{Driver: f.values[fDriver]})
			hint = server.Host
			if at == fPort {
				hint = strconv.Itoa(server.Port)
			}
		case fPassword:
			hint = "empty: the app asks at the connect"
		}
	}
	return name + v + cursor + dim + fit(hint, w) + reset
}
