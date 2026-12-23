package ui

import (
	"fmt"
	"strings"
)

type helpGroup struct {
	group string
	keys  [][2]string
}

// helpKeys is the one list of the keys for the help. Each entry has the keys and
// what they do.
var helpKeys = []helpGroup{
	{"Mouse", [][2]string{
		{"click", "Open a file, a table or a tab, press a button, or move the cursor"},
		{"double click", "Show the full value of a cell, select a word, or fit a column at its line"},
		{"drag", "Select text, or move the line between two panels or two columns"},
		{"wheel", "Scroll"},
		{"shift+drag", "Select text of the terminal, if the terminal has this function"},
	}},
	{"All panels", [][2]string{
		{"alt+1 alt+2 alt+3 alt+4", "Go to Schema, Files, Editor or Results"},
		{"f6 shift+f6", "Go to the next panel, or the one before"},
		{"tab shift+tab", "The same as f6 and shift+f6, outside the editor"},
		{"f7 f8", "Make the panel smaller or larger"},
		{"ctrl+b", "Hide or show the side bar"},
		{"ctrl+s", "Save the file"},
		{"alt+n", "New file, connection or folder"},
		{"ctrl+n", "New SQL tab. It needs no file name until you save it"},
		{"ctrl+pgup ctrl+pgdown", "Previous or next tab"},
		{"alt+w", "Close the tab"},
		{"ctrl+t", "Connection list"},
		{"f9", "Disconnect from the current database"},
		{"alt+c alt+r", "Commit or roll back the open transaction"},
		{"ctrl+o", "Switch the workspace, or open a folder"},
		{"alt+h", "History"},
		{"alt+x", "Cancel the active query, write, export or table load, here or else on a different connection"},
		{"f1", "Help"},
		{"?", "Help, outside the editor"},
		{"ctrl+q", "Quit"},
	}},
	{"Files", [][2]string{
		{"up down pgup pgdown home end", "Move"},
		{"enter", "Open the file or the folder, or try again"},
		{"r", "Run the file from disk, after a question"},
		{"f5", "Load the file list again"},
	}},
	{"Schema", [][2]string{
		{"up down pgup pgdown home end", "Move"},
		{"enter", "Connect, open a group, or show the rows of a table"},
		{"right left", "Open or close a node, or go to the parent"},
		{"i", "Structure of the table"},
		{"f5", "Load the tree again"},
	}},
	{"Editor", [][2]string{
		{"ctrl+r", "Run the selection, or the statement at the cursor"},
		{"ctrl+enter", "The same as ctrl+r, if the terminal sends it"},
		{"ctrl+l", "Run the full statements on the line of the cursor"},
		{"f5", "Run the file"},
		{"ctrl+space", "Open the autocomplete list. It also opens while you type"},
		{"ctrl+z ctrl+y", "Undo, redo"},
		{"ctrl+c ctrl+x ctrl+v", "Copy, cut, paste. Without a selection: the line"},
		{"ctrl+shift+c ctrl+shift+v", "The same as ctrl+c and ctrl+v, if the terminal sends them"},
		{"up down left right", "Move"},
		{"ctrl+p ctrl+f", "The same as up and right"},
		{"home end", "Go to the start or the end of the line"},
		{"ctrl+e", "The same as end"},
		{"pgup pgdown", "Move one page"},
		{"ctrl+home ctrl+end", "Go to the start or the end of the text"},
		{"alt+< alt+>", "The same as ctrl+home and ctrl+end"},
		{"ctrl+left ctrl+right", "Move one word"},
		{"alt+left alt+right alt+b alt+f", "Move one word"},
		{"shift+left shift+right", "Select characters"},
		{"shift+up shift+down", "Select lines"},
		{"ctrl+shift+left alt+shift+left", "Select the word before"},
		{"ctrl+shift+right alt+shift+right", "Select the next word"},
		{"alt+shift+b alt+shift+f", "Select one word"},
		{"ctrl+a ctrl+g", "Select all"},
		{"backspace shift+backspace ctrl+h", "Delete the character before"},
		{"delete", "Delete the next character"},
		{"ctrl+backspace alt+backspace", "Delete the word before"},
		{"ctrl+w", "Delete the word before"},
		{"ctrl+delete alt+delete alt+d", "Delete the next word"},
		{"tab", "Insert a tab"},
		{"enter ctrl+m", "New line"},
	}},
	{"Autocomplete list", [][2]string{
		{"up down", "Move"},
		{"tab", "Accept"},
		{"enter", "Accept, if you opened the list or used the arrows; else a new line"},
		{"esc", "Close, until the next word"},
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
		{"- + =", "Make the column narrower or wider"},
		{"[ ]", "Previous or next result"},
		{"esc", "Cancel the active query, write, export or table load"},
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
		{"esc ctrl+q", "Cancel"},
	}},
	{"Dialogs", [][2]string{
		{"y n", "Answer yes or no"},
		{"left right tab", "Change the answer"},
		{"enter", "Accept"},
		{"esc ctrl+q", "Close"},
		{"up down pgup pgdown home end", "Scroll"},
		{"backspace", "Delete the last character of a typed text"},
	}},
	{"Connection list", [][2]string{
		{"enter", "Use the connection"},
		{"a e d", "Add, edit or delete a connection"},
		{"x", "Disconnect"},
		{"esc ctrl+t ctrl+q", "Close"},
	}},
	{"Workspace list", [][2]string{
		{"enter", "Switch to the workspace"},
		{"o", "Open a different folder"},
		{"esc ctrl+t ctrl+q", "Close"},
	}},
	{"Connection form", [][2]string{
		{"tab shift+tab up down", "Move to a field"},
		{"left right space", "Change a choice"},
		{"ctrl+t", "Test the connection"},
		{"enter", "Save"},
		{"backspace", "Delete the last character"},
		{"esc ctrl+q", "Close"},
	}},
}

func helpText() string {
	var b strings.Builder
	for _, g := range helpKeys {
		b.WriteString(g.group + "\n")
		for _, k := range g.keys {
			fmt.Fprintf(&b, "  %-32s %s\n", k[0], k[1])
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (a *App) showHelp() {
	a.dialog = &dialog{title: "Help", question: "Keys and mouse, by panel", body: &textView{text: helpText()}}
}
