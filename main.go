// dbterm is a database tool for the terminal.
package main

import (
	"fmt"
	"os"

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
	w, err := workspace.Load(root)
	if err != nil {
		return fail(1, err.Error())
	}
	if _, err := tea.NewProgram(ui.New(w, openFile, sqlitePath)).Run(); err != nil {
		return fail(1, err.Error())
	}
	return 0
}
