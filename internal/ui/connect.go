package ui

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"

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
