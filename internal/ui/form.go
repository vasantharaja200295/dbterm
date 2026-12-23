package ui

import (
	"context"
	"errors"
	"fmt"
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
		if f.values[at] == "" { // an unknown value stays, so that the user sees it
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
	if strings.Contains(v[fHost], "://") || strings.Contains(v[fHost], "@") {
		f.refuse(fHost, "Give only the name or the address of the host. The password has its own field.")
		return c, false
	}
	if !slices.Contains(fieldChoices[fTLS], v[fTLS]) {
		f.refuse(fTLS, "The TLS value is unknown. Pick a TLS value with left or right.")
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
	if c.Driver == "sqlite" {
		c.Path = a.config(c).Path // the full path, because all workspaces have it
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
		old = conns[i]
		// Keep the settings that the form does not show.
		switch wasFile, isFile := old.Driver == "sqlite", c.Driver == "sqlite"; {
		case wasFile && isFile:
			c.Host, c.Port, c.User, c.Database, c.TLS = old.Host, old.Port, old.User, old.Database, old.TLS
		case !wasFile && !isFile:
			c.Path = old.Path
		}
		conns[i] = c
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
	// The store can have a password also before the form knows it.
	lookup := !f.changed && secretKey(cfg) != "" && secretKey(oldCfg) != ""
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

// draw puts the fields, the message and the keys in the dialog: 17 lines at
// most.
func (f *form) draw(c *canvas) {
	const nameW = 13
	for _, at := range f.fields() {
		c.zone(0, c.w, 1, func(x, _ int) tea.Cmd {
			f.at = at
			// The choices are next to each other. A click picks one.
			x -= nameW
			for _, choice := range fieldChoices[at] {
				if w := len(choice) + 3; x < 0 || x >= w {
					x -= w
				} else if choice != f.values[at] {
					f.touched()
					f.values[at] = choice
					break
				}
			}
			return nil
		}, nil)
		c.add(f.fieldView(at, nameW, c.w-nameW))
	}
	c.blank()
	c.add(pad(wrap(f.note, c.w, formNoteRows), c.w, formNoteRows)...)
	c.keys([]hint{{"enter", "Save"}, {"ctrl+t", "Test"}, {"tab", "Next"}, {"right", "Change"}, {"esc", "Close"}})
}

func (f *form) fieldView(at field, nameW, w int) string {
	focused, v := f.at == at, f.values[at]
	name, cursor := fit("  "+fieldNames[at], nameW), ""
	if focused {
		name, cursor = th.accent+bold+fit("▸ "+fieldNames[at], nameW)+reset, reverse+" "+reset
	}
	if choices := fieldChoices[at]; choices != nil {
		if !slices.Contains(choices, v) { // an unknown value from the file
			choices = append(slices.Clip(choices), safe(v, w/2))
			v = choices[len(choices)-1]
		}
		line := name
		for _, choice := range choices {
			style := th.muted
			if choice == v {
				style = th.selectedOff
				if focused {
					style = th.selected
				}
			}
			line += paint(style, " "+choice+" ") + " "
		}
		return fitMark(line, nameW+w)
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
