package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/mdb"
)

// docMode is the form of the documents on the screen.
type docMode int

const (
	docList docMode = iota
	docJSON
	docTable
	docModes
)

var docModeNames = [docModes]string{"List", "JSON", "Table"}

// maxFields is the number of fields that a document shows before the user opens
// the rest.
const maxFields = 25

// docView shows documents, and the printed text of the shell above them.
type docView struct {
	list
	docs   []bson.D
	first  int64 // the number of the first document
	mode   docMode
	text   string          // in place of the documents, or above them
	open   map[string]bool // the open nodes, by docLine.key
	lines  []docLine       // nil: make them again
	linesW int
	page   int // the visible rows, from the last draw
	grid   grid
	filled bool // the grid has the documents
}

// docLine is one row of a list or of the JSON text.
type docLine struct {
	doc    int // -1 for the printed text
	path   []string
	key    string // of a node that opens; else ""
	value  any
	depth  int
	text   string // of a row without a field
	rule   bool   // the line between two documents
	opened bool
}

func newDocView(docs []bson.D, mode docMode) *docView {
	v := &docView{docs: docs, mode: mode, open: map[string]bool{}}
	if len(docs) == 1 { // one document is an answer, so show all of it
		for _, e := range docs[0] {
			if hasFields(e.Value) {
				v.open[nodeKeyOf(0, []string{e.Key})] = true
			}
		}
	}
	v.fillGrid()
	return v
}

// setPlace moves to the places of an older view of the same page.
func (v *docView) setPlace(old *docView) {
	v.open, v.cursor, v.top = old.open, old.cursor, old.top
	if v.mode == docTable && len(v.docs) > 0 {
		v.grid.goTo(place{old.grid.row, old.grid.col, old.grid.top, old.grid.left})
	}
}

func hasFields(v any) bool {
	switch v := v.(type) {
	case bson.D:
		return len(v) > 0
	case bson.A:
		return len(v) > 0
	}
	return false
}

func nodeKeyOf(doc int, path []string) string {
	return strconv.Itoa(doc) + "\x00" + strings.Join(path, "\x00")
}

// fillGrid makes the table: one column for each field of the documents.
func (v *docView) fillGrid() {
	if v.filled || v.mode != docTable {
		return
	}
	v.filled = true
	r := db.Result{}
	index := map[string]int{}
	for _, d := range v.docs {
		for _, e := range d {
			if _, ok := index[e.Key]; !ok {
				index[e.Key] = len(r.Columns)
				r.Columns = append(r.Columns, e.Key)
			}
		}
	}
	for _, d := range v.docs {
		row := make([]db.Cell, len(r.Columns))
		for _, e := range d {
			row[index[e.Key]] = db.Cell{Text: mdb.Text(e.Value)}
		}
		r.Rows = append(r.Rows, row)
	}
	v.grid.SetResult(r)
}

func (v *docView) setMode(m docMode) {
	d, _, _ := v.at()
	v.mode, v.lines = m, nil
	if m == docTable {
		v.fillGrid()
		v.grid.row = max(d, 0)
		return
	}
	v.build(max(v.linesW, 20))
	v.cursor = max(slices.IndexFunc(v.lines, func(l docLine) bool { return l.doc == d && !l.rule }), 0)
}

// build makes the lines for the mode.
func (v *docView) build(w int) {
	if v.lines != nil && v.linesW == w {
		return
	}
	v.lines, v.linesW = []docLine{}, w
	if v.text != "" {
		for part := range strings.SplitSeq(v.text, "\n") {
			for line := range strings.SplitSeq(widths.Hardwrap(cleanCell(part), max(w-1, 1), true), "\n") {
				v.lines = append(v.lines, docLine{doc: -1, text: line})
			}
		}
	}
	for i, d := range v.docs {
		if i > 0 || v.text != "" {
			v.lines = append(v.lines, docLine{doc: i, rule: true})
		}
		if v.mode == docJSON {
			for line := range strings.SplitSeq(mdb.JSON(d, false, true), "\n") {
				v.lines = append(v.lines, docLine{doc: i, text: line})
			}
			continue
		}
		if len(d) == 0 {
			v.lines = append(v.lines, docLine{doc: i, text: "{}"})
		}
		v.fields(i, d, nil, 0)
	}
}

func (v *docView) fields(doc int, value any, path []string, depth int) {
	type item struct {
		name  string
		value any
	}
	var items []item
	switch value := value.(type) {
	case bson.D:
		for _, e := range value {
			items = append(items, item{e.Key, e.Value})
		}
	case bson.A:
		for i, e := range value {
			items = append(items, item{strconv.Itoa(i), e})
		}
	}
	for i, it := range items {
		at := append(slices.Clip(path), it.name)
		more := nodeKeyOf(doc, append(slices.Clip(path), "\x01more"))
		if i == maxFields && len(items) > maxFields+1 && !v.open[more] {
			v.lines = append(v.lines, docLine{doc: doc, path: path, key: more, depth: depth, text: fmt.Sprintf("… %d more", len(items)-i)})
			return
		}
		l := docLine{doc: doc, path: at, value: it.value, depth: depth}
		if hasFields(it.value) {
			l.key = nodeKeyOf(doc, at)
			l.opened = v.open[l.key]
		}
		v.lines = append(v.lines, l)
		if l.opened {
			v.fields(doc, it.value, at, depth+1)
		}
	}
}

// at returns the document and the field at the cursor. doc is -1 without one.
func (v *docView) at() (doc int, path []string, value any) {
	if v.mode == docTable {
		if v.grid.empty() {
			return -1, nil, nil
		}
		name := v.grid.res.Columns[v.grid.col]
		for _, e := range v.docs[v.grid.row] {
			if e.Key == name {
				return v.grid.row, []string{name}, e.Value
			}
		}
		return v.grid.row, nil, nil
	}
	if v.cursor >= len(v.lines) {
		return -1, nil, nil
	}
	l := v.lines[v.cursor]
	return l.doc, l.path, l.value
}

// key handles the keys that move and open. It tells if the key is done.
func (v *docView) key(k string) bool {
	if k == "v" && len(v.docs) > 0 {
		v.setMode((v.mode + 1) % docModes)
		return true
	}
	if v.mode == docTable && len(v.docs) > 0 {
		switch k {
		case "up", "down", "left", "right", "pgup", "pgdown", "home", "end", "ctrl+home", "ctrl+end":
			v.grid.key(k, max(v.grid.page, 1))
			return true
		case "-", "+", "=":
			by := 2
			if k == "-" {
				by = -2
			}
			if !v.grid.empty() {
				v.grid.setW(v.grid.col, v.grid.colW(v.grid.col)+by)
			}
			return true
		}
		return false
	}
	v.build(max(v.linesW, 20))
	n := len(v.lines)
	old := v.cursor
	switch k {
	case "up", "down", "pgup", "pgdown", "home", "end", "ctrl+home", "ctrl+end":
		v.list.key(strings.TrimPrefix(k, "ctrl+"), n, max(v.page, 1))
		// The cursor does not stay on the line between two documents.
		for v.cursor > 0 && v.cursor < n-1 && v.lines[v.cursor].rule {
			if v.cursor > old {
				v.cursor++
			} else {
				v.cursor--
			}
		}
		return true
	case "right", "left":
		if v.cursor >= n {
			return true
		}
		l := v.lines[v.cursor]
		switch {
		case l.key != "" && l.opened != (k == "right"):
			v.toggle()
		case k == "left": // go to the parent
			for i := v.cursor - 1; i >= 0 && v.lines[i].doc == l.doc; i-- {
				if v.lines[i].depth < l.depth {
					v.cursor = i
					break
				}
			}
		}
		return true
	case "enter", "space":
		if v.cursor < n && v.lines[v.cursor].key != "" {
			v.toggle()
			return true
		}
	case "o", "O": // open or close all nodes of the document
		if doc, _, _ := v.at(); doc >= 0 && v.mode == docList {
			var walk func(value any, path []string)
			walk = func(value any, path []string) {
				if len(path) > 0 && hasFields(value) {
					v.open[nodeKeyOf(doc, path)] = k == "o"
				}
				switch value := value.(type) {
				case bson.D:
					for _, e := range value {
						walk(e.Value, append(slices.Clip(path), e.Key))
					}
				case bson.A:
					for i, e := range value {
						walk(e, append(slices.Clip(path), strconv.Itoa(i)))
					}
				}
			}
			walk(v.docs[doc], nil)
			v.lines = nil
			v.build(max(v.linesW, 20))
			v.cursor = max(slices.IndexFunc(v.lines, func(l docLine) bool { return l.doc == doc && !l.rule }), 0)
			return true
		}
	}
	return false
}

func (v *docView) toggle() {
	l := v.lines[v.cursor]
	v.open[l.key] = !v.open[l.key]
	v.lines = nil
	v.build(max(v.linesW, 20))
}

// toCopy returns the value at the cursor, or the full document.
func (v *docView) toCopy(all bool) string {
	doc, _, value := v.at()
	switch {
	case doc < 0 && v.text != "":
		return v.text
	case doc < 0:
		return ""
	case all || v.mode == docJSON:
		if v.mode == docJSON {
			return mdb.JSON(v.docs[doc], false, true)
		}
		return mdb.Format(v.docs[doc])
	}
	if s, ok := value.(string); ok {
		return s
	}
	if _, path, _ := v.at(); path == nil {
		return mdb.Format(v.docs[doc])
	}
	return mdb.Format(value)
}

// valueText draws a value with the color of its type.
func valueText(v any, w int) string {
	switch x := v.(type) {
	case bson.D:
		return paint(th.muted, "Object "+count(len(x), "field"))
	case bson.A:
		return paint(th.muted, "Array ("+strconv.Itoa(len(x))+")")
	case string:
		return paint(th.syntax[classString], mdb.Quote(head(x, w)))
	case bson.ObjectID:
		return paint(th.syntax[classType], "ObjectId(") + paint(th.syntax[classString], "'"+x.Hex()+"'") + paint(th.syntax[classType], ")")
	case bson.DateTime:
		return paint(th.syntax[classType], mdb.Text(x))
	case int32, int64, float64, bson.Decimal128:
		return paint(th.syntax[classNumber], mdb.Text(x))
	case bool, nil:
		return paint(th.syntax[classKeyword], mdb.Text(x))
	}
	if mdb.Encrypted(v) {
		return paint(th.warn, "encrypted")
	}
	return paint(th.syntax[classFunction], cleanCell(head(mdb.Text(v), w)))
}

// view draws the visible rows.
func (v *docView) view(w, h int, focused bool) []string {
	if len(v.docs) == 0 && v.text == "" {
		return wrap("No documents", w, h)
	}
	if v.mode == docTable && len(v.docs) > 0 {
		v.page = h
		return strings.Split(v.grid.View(w, h), "\n")
	}
	v.build(w)
	v.page = h
	return v.list.view(len(v.lines), w, h, focused, func(i int) string {
		l := v.lines[i]
		switch {
		case l.rule:
			name := " " + strconv.FormatInt(v.first+int64(l.doc)+1, 10) + " "
			return paint(th.border, "──"+name+strings.Repeat("─", max(w-2-len(name), 0)))
		case l.doc < 0:
			return l.text
		case l.path == nil || l.key != "" && l.text != "":
			if v.mode == docJSON {
				return colored(l.text, w)
			}
			return strings.Repeat("  ", l.depth) + "  " + paint(th.muted, l.text)
		}
		mark := "  "
		if l.key != "" {
			mark = marker(l.opened)
		}
		name := l.path[len(l.path)-1]
		return " " + strings.Repeat("  ", l.depth) + mark + paint(th.syntax[className], cleanCell(head(name, w))) + ": " + valueText(l.value, w)
	})
}

// zones makes the rows clickable. A click on a mark opens a node, and a double
// click does the same as enter.
func (v *docView) zones(a *App, r rect, id panelID) {
	if v.mode == docTable {
		a.gridZone(&v.grid, r, id, func() tea.Cmd { return a.key(keyPress("enter")) })
		return
	}
	a.zone(r, func(x, y int) tea.Cmd {
		a.focusOn(id)
		i := v.top + y
		if i >= len(v.lines) {
			return nil
		}
		v.cursor, v.free = i, false
		if l := v.lines[i]; l.key != "" && x < 2*l.depth+3 {
			v.toggle()
		} else if a.click.double {
			return a.key(keyPress("enter"))
		}
		return nil
	}, func(by int) tea.Cmd { v.scroll(by, len(v.lines), r.h); return nil })
}

// gridZone makes a grid clickable: the cells, and the lines of the columns.
func (a *App) gridZone(g *grid, r rect, id panelID, double func() tea.Cmd) {
	a.zone(r, func(x, y int) tea.Cmd {
		a.focusOn(id)
		row, col, cell := g.cellAt(x, y)
		if i := g.edgeAt(x, y < g.headH); i >= 0 && (y < g.headH || cell) {
			if a.click.double {
				g.fitW(i)
				return nil
			}
			start, from := g.colW(i), a.click.x
			a.drag = func(x, _ int, _ bool) {
				if i < len(g.widths) {
					g.setW(i, start+x-from)
				}
			}
			return nil
		}
		if cell {
			g.row, g.col, g.free = row, col, false
			if a.click.double {
				return double()
			}
		}
		return nil
	}, func(by int) tea.Cmd { g.scroll(by); return nil })
}

// docHints are the keys for the documents of a shell run.
var docHints = []hint{{"v", "List/JSON/Table"}, {"right", "Open"}, {"o", "Open all"}, {"y", "Copy"}, {"Y", "Copy document"}, {"x", "Export"}, {"[", "Back"}, {"]", "Next"}}
