package ui

import (
	"fmt"
	"strings"
)

// helpKeys is the one list of the keys for the help. Each entry has the keys and
// what they do.
var helpKeys = []struct {
	group string
	keys  [][2]string
}{
	{"All panels", [][2]string{
		{"alt+1 alt+2 alt+3 alt+4", "Go to Files, Schema, Editor or Results"},
		{"f6", "Go to the next panel"},
		{"ctrl+s", "Save the file"},
		{"ctrl+n", "New file"},
		{"ctrl+pgup ctrl+pgdown", "Previous or next tab"},
		{"alt+w", "Close the tab"},
		{"ctrl+t", "Connection list"},
		{"ctrl+o", "Switch workspace"},
		{"alt+h", "History"},
		{"alt+x", "Cancel the active query, write or export"},
		{"f1", "Help"},
		{"?", "Help, outside the editor"},
		{"ctrl+q", "Quit"},
	}},
	{"Files", [][2]string{
		{"up down pgup pgdown home end", "Move"},
		{"enter", "Open the file or the folder, or try again"},
		{"r", "Run the file from disk, after a question"},
	}},
	{"Schema", [][2]string{
		{"up down pgup pgdown home end", "Move"},
		{"enter", "Connect, open a group, or show the rows of a table"},
		{"right left", "Open or close a node, or go to the parent"},
		{"i", "Structure of the table"},
	}},
	{"Editor", [][2]string{
		{"ctrl+r", "Run the selection, or the statement at the cursor"},
		{"ctrl+enter", "The same as ctrl+r, if the terminal sends it"},
		{"ctrl+l", "Run the line"},
		{"f5", "Run the file"},
		{"ctrl+space", "Autocomplete"},
		{"ctrl+z ctrl+y", "Undo, redo"},
		{"shift+arrows", "Select"},
		{"ctrl+g", "Select all"},
		{"ctrl+left ctrl+right", "Move one word; with shift, select"},
		{"ctrl+c ctrl+v", "Copy the selection, paste"},
		{"tab", "Insert a tab"},
		{"delete", "Delete the next character"},
	}},
	{"Autocomplete list", [][2]string{
		{"up down", "Move"},
		{"tab enter", "Accept"},
		{"esc", "Close"},
		{"backspace", "Change the typed name"},
	}},
	{"Results", [][2]string{
		{"up down left right", "Move"},
		{"pgup pgdown home end", "Move one page, or to the first or last column"},
		{"ctrl+home ctrl+end", "First or last row"},
		{"enter", "Show the full value, or try again"},
		{"y", "Copy the cell"},
		{"x", "Export to CSV or JSON"},
		{"i", "Structure of the table"},
		{"[ ]", "Previous or next result"},
		{"esc", "Cancel the active query, write or export"},
		{"e", "Edit the cell"},
		{"n", "Set the cell to NULL"},
		{"a d", "Add a row, mark a row for deletion"},
		{"u", "Undo the last change"},
		{"p", "Preview the SQL"},
		{"w", "Show the preview, then write after a confirm"},
	}},
	{"Cell editor", [][2]string{
		{"enter", "Accept a value of one line; else a new line"},
		{"ctrl+s", "Accept"},
		{"esc", "Cancel"},
	}},
	{"Dialogs", [][2]string{
		{"y n", "Answer yes or no"},
		{"left right tab", "Change the answer"},
		{"enter", "Accept"},
		{"esc", "Close"},
		{"up down pgup pgdown", "Scroll"},
	}},
	{"Connection list", [][2]string{
		{"enter", "Use the connection"},
		{"a e d", "Add, edit or delete a connection"},
		{"esc ctrl+t", "Close"},
	}},
	{"Connection form", [][2]string{
		{"tab shift+tab up down", "Move to a field"},
		{"left right space", "Change a choice"},
		{"ctrl+t", "Test the connection"},
		{"enter", "Save"},
		{"esc", "Close"},
	}},
}

func helpText() string {
	var b strings.Builder
	for _, g := range helpKeys {
		b.WriteString(g.group + "\n")
		for _, k := range g.keys {
			fmt.Fprintf(&b, "  %-29s %s\n", k[0], k[1])
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (a *App) showHelp() {
	a.dialog = &dialog{title: "Help", question: "Keys, by panel", body: &textView{text: helpText()}}
}
