// dbterm is a database tool for the terminal.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/ui"
	"dbterm/internal/workspace"
)

func main() { os.Exit(run(os.Args[1:])) }

// run returns the exit code: 2 for a bad argument, 1 for other errors.
func run(args []string) int {
	fail := func(code int, message string) int {
		fmt.Fprintln(os.Stderr, "dbterm: "+ui.Clean(message))
		return code
	}
	if len(args) > 1 {
		return fail(2, "use: dbterm [folder | file.sql | database file]")
	}
	arg := ""
	if len(args) == 1 {
		arg = args[0]
	}
	root, openFile, sqlitePath, err := workspace.ResolveArg(arg)
	if err != nil {
		return fail(2, err.Error())
	}
	// Without a config folder there are no connections, no saved state and no
	// history.
	var store *workspace.Store
	connections, note := "", ""
	if dir, err := os.UserConfigDir(); err == nil {
		store = workspace.OpenStore(filepath.Join(dir, "dbterm"))
		connections = store.ConnectionsFile()
		if note, err = store.ImportConnections(root); err != nil {
			note = "Cannot copy the connections of the workspace: " + err.Error()
		}
	}
	w, err := workspace.Load(root, connections)
	if err != nil {
		return fail(1, err.Error())
	}
	app := ui.New(w, openFile, sqlitePath, store)
	app.Tell(note)
	app.Auto = true
	app.ShowHome()
	if _, err := tea.NewProgram(app, tea.WithFilter(filter)).Run(); err != nil {
		return fail(1, err.Error())
	}
	return 0
}
