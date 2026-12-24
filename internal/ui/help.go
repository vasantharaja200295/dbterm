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
		{"m", "Diagram of the tables and their relations"},
		{"f5", "Load the tree again"},
	}},
	{"Schema with MongoDB", [][2]string{
		{"enter", "Open the collection in a tab"},
		{"right", "Show the fields of a sample, and the indexes"},
		{"n", "New collection, view or database"},
		{"D delete", "Drop the collection or the database, after you type its name"},
		{"R", "Rename the collection"},
		{"i", "Sizes, options and indexes"},
		{"p", "Performance of the server"},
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
		{"enter", "Accept. After a name that is already full: a new line"},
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
	{"Result of the MongoDB shell", [][2]string{
		{"v", "Show documents as a list, as JSON or as a table"},
		{"right left", "Open or close a field"},
		{"o O", "Open or close all fields of the document"},
		{"enter space", "Open or close a field. enter shows the full value"},
		{"y Y", "Copy the value or the document"},
		{"ctrl+home ctrl+end", "First or last row"},
	}},
	{"Collection tab", [][2]string{
		{"1 2 3 4 5", "Documents, Aggregations, Schema, Indexes, Validation"},
		{"f3 shift+f3", "Next or previous part"},
		{"/", "Go to the filter"},
		{"f5", "Load again"},
		{"ctrl+r ctrl+enter", "Find, analyze, or run the pipeline"},
		{"esc", "Stop the active read"},
		{"up down pgup pgdown home end", "Move"},
	}},
	{"Query bar", [][2]string{
		{"enter", "Find, or analyze"},
		{"tab down", "Next field"},
		{"shift+tab up", "Field before"},
		{"f4", "Show or hide Project, Sort, Collation, Hint, Skip, Limit and Max time"},
		{"ctrl+space", "Names of fields and operators"},
		{"alt+h", "Saved and recent queries"},
		{"ctrl+s", "Save the query"},
		{"esc", "Go to the documents"},
	}},
	{"Documents", [][2]string{
		{"[ ]", "Previous or next page"},
		{"v right left o O space", "The same as in a result of the shell"},
		{"e", "Edit the document"},
		{"enter", "Edit the value, or open the field"},
		{"a c", "Add documents, or clone the document"},
		{"d", "Delete the document"},
		{"U D", "Change or delete all documents of the filter"},
		{"f", "Add the value to the filter"},
		{"y Y", "Copy the value or the document"},
		{"p", "Query plan"},
		{"g", "Query as code in a programming language"},
		{"x m", "Export or import"},
		{"s ctrl+s", "Save the query"},
		{"h alt+h", "Saved and recent queries"},
	}},
	{"Aggregations", [][2]string{
		{"a i", "Add a stage after the selected one"},
		{"e enter", "Edit the stage"},
		{"space", "Switch the stage on or off"},
		{"K J shift+up shift+down", "Move the stage"},
		{"c", "Copy the stage below"},
		{"d delete", "Delete the stage"},
		{"t", "Edit the pipeline as text"},
		{"O", "Collation, hint and time limit"},
		{"s ctrl+s", "Save the pipeline"},
		{"o h alt+h", "Saved and recent pipelines"},
		{"w", "Make a view"},
		{"p g x", "Query plan, code, export"},
		{"y Y", "Copy a value or a document of the preview"},
		{"tab", "Go to the documents"},
		{"up down pgup pgdown home end", "Select a stage. The preview shows its output"},
	}},
	{"Schema part", [][2]string{
		{"enter space right left", "Open or close a field, or go to its values"},
		{"tab", "Go to the values, or back"},
		{"f", "Add the value to the filter"},
		{"y", "Copy the name of the field"},
		{"esc", "Go back to the fields"},
	}},
	{"Indexes part", [][2]string{
		{"a", "Create an index"},
		{"d", "Drop the index"},
		{"h", "Hide the index from queries, or show it again"},
		{"enter", "Full definition"},
		{"y", "Copy the definition"},
	}},
	{"Validation part", [][2]string{
		{"e", "Edit the rules"},
		{"g", "Generate rules from a sample"},
		{"t", "Check the documents"},
		{"d", "Remove the rules"},
		{"esc left", "Go back to the rules"},
	}},
	{"Performance tab", [][2]string{
		{"space", "Pause, or go on"},
		{"enter", "Full command of the operation"},
		{"K delete", "Stop the operation"},
		{"f5 ctrl+r", "Start the charts again"},
	}},
	{"Diagram tab", [][2]string{
		{"up down left right", "Select the next table in this direction"},
		{"shift+up shift+down shift+left shift+right", "Scroll"},
		{"pgup pgdown home", "Scroll one page, or to the start"},
		{"drag wheel", "Scroll"},
		{"enter", "Open the collection, or the structure of the table"},
		{"f", "Show all fields, or fewer"},
		{"/", "Find a table"},
		{"a d", "Add or remove a relation, only in the diagram"},
		{"x ctrl+s", "Save the diagram as an SVG file"},
		{"f5 ctrl+r", "Load again"},
	}},
	{"Saved queries", [][2]string{
		{"enter", "Use the query"},
		{"delete", "Delete the query"},
	}},
	{"Cell editor", [][2]string{
		{"enter", "Accept a value of one line; else a new line"},
		{"ctrl+s", "Accept"},
		{"ctrl+space", "Names, in the editor of a document"},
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
