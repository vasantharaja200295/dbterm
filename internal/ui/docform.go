package ui

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/mdb"
)

// docForm edits a document field by field: each row has a name, a type and a
// value.
type docForm struct {
	rows    []docRow
	at      int
	col     int  // the cell with the cursor
	cell    *tab // the text of that cell; nil for the type
	top     int
	note    string
	button  string
	about   string
	changed bool
	save    func(d bson.D) (tea.Cmd, string)
	asText  func(d bson.D)
	pane    *collPane
}

// docRow is one field. The fields in a document or in a list come after it,
// with a larger depth.
type docRow struct {
	depth      int
	name, kind string
	text       string
	fixed      any  // a value that the form cannot show as a text; it stays the same
	item       bool // in a list, so it has no name
}

const (
	cellName = iota
	cellType
	cellValue
	cellCount
)

// docKinds are the types that the user can pick.
var docKinds = []string{"string", "int", "long", "double", "decimal", "bool", "date", "objectId", "object", "array", "null"}

// maxDocRows is the largest document for the form. The others open as a text.
const maxDocRows = 400

// docRows makes the rows of a document. ok is false if there are too many.
func docRows(v any, depth int, rows []docRow) (_ []docRow, ok bool) {
	add := func(name string, value any, item bool) bool {
		r := docRow{depth: depth, name: name, kind: mdb.TypeName(value), item: item}
		switch x := value.(type) {
		case bson.D, bson.A:
			rows = append(rows, r)
			rows, ok = docRows(x, depth+1, rows)
			return ok
		case nil:
		default:
			r.text = mdb.Text(value)
			if again, why := r.value(); why != "" || !sameValue(again, value) || badText(r.text) || len(r.text) > maxCellLine {
				r.fixed = value
			}
		}
		rows = append(rows, r)
		return len(rows) <= maxDocRows
	}
	switch v := v.(type) {
	case bson.D:
		for _, e := range v {
			if badText(e.Key) || !add(e.Key, e.Value, false) {
				return rows, false
			}
		}
	case bson.A:
		for i, e := range v {
			if !add(strconv.Itoa(i), e, true) {
				return rows, false
			}
		}
	}
	return rows, true
}

func sameValue(a, b any) bool {
	x, err1 := bson.Marshal(bson.D{{Key: "v", Value: a}})
	y, err2 := bson.Marshal(bson.D{{Key: "v", Value: b}})
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// value reads the text of a row with a simple type.
func (r docRow) value() (any, string) {
	if r.fixed != nil {
		return r.fixed, ""
	}
	text := strings.TrimSpace(r.text)
	make := func(name, what string) (any, string) {
		v, err := mdb.Make(name, []any{text})
		if err != nil || text == "" {
			return nil, what
		}
		return v, ""
	}
	switch r.kind {
	case "string":
		return r.text, ""
	case "null":
		return nil, ""
	case "bool":
		switch strings.ToLower(text) {
		case "true":
			return true, ""
		case "false":
			return false, ""
		}
		return nil, "Give true or false"
	case "int":
		return make("Int32", fmt.Sprintf("Give a whole number from %d to %d. For a larger one, use long", math.MinInt32, math.MaxInt32))
	case "long":
		return make("Long", "Give a whole number")
	case "double":
		return make("Double", "Give a number, for example 1.5")
	case "decimal":
		return make("Decimal128", "Give a number, for example 9.99")
	case "date":
		return make("ISODate", "Give a date, for example 2026-01-05 or 2026-01-05T10:30:00Z")
	case "objectId":
		return make("ObjectId", "An ObjectId has 24 characters: 0 to 9 and a to f")
	}
	return nil, "The form cannot change this type"
}

// end is the place after the row and all fields in it.
func (f *docForm) end(i int) int {
	j := i + 1
	for j < len(f.rows) && f.rows[j].depth > f.rows[i].depth {
		j++
	}
	return j
}

// build makes the document. bad is the row with an error.
func (f *docForm) build() (d bson.D, bad int, why string) {
	f.commit()
	v, _, bad, why := f.read(0, 0, false)
	d, _ = v.(bson.D)
	return d, bad, why
}

func (f *docForm) read(i, depth int, list bool) (v any, next, bad int, why string) {
	d, a := bson.D{}, bson.A{}
	for i < len(f.rows) && f.rows[i].depth == depth {
		r, at := f.rows[i], i
		var value any
		if r.kind == "object" || r.kind == "array" {
			value, i, bad, why = f.read(i+1, depth+1, r.kind == "array")
		} else {
			i++
			value, why = r.value()
			bad = at
		}
		if !list && r.name == "" {
			if r.kind == "string" && r.text == "" { // the empty row for the next field
				why = ""
				continue
			}
			return nil, i, at, "Give a name for the field"
		}
		if why != "" {
			return nil, i, bad, why
		}
		if !list && slices.ContainsFunc(d, func(e bson.E) bool { return e.Key == r.name }) {
			return nil, i, at, "The field " + r.name + " is there two times"
		}
		if list {
			a = append(a, value)
		} else {
			d = append(d, bson.E{Key: r.name, Value: value})
		}
	}
	if list {
		return a, i, 0, ""
	}
	return d, i, 0, ""
}

// commit puts the typed text in its row.
func (f *docForm) commit() {
	if f.cell == nil || f.at >= len(f.rows) {
		return
	}
	r, text := &f.rows[f.at], f.cell.Text()
	switch {
	case f.col == cellName && r.name != text:
		r.name, f.changed = text, true
	case f.col == cellValue && r.text != text:
		r.text, f.changed = text, true
	}
}

// usable tells if the cursor can go to the cell.
func (f *docForm) usable(i, col int) bool {
	r := f.rows[i]
	switch col {
	case cellName:
		return !r.item
	case cellValue:
		return r.fixed == nil && r.kind != "object" && r.kind != "array" && r.kind != "null"
	}
	return true
}

// focus moves the cursor to a cell.
func (f *docForm) focus(i, col int) {
	f.commit()
	f.at = max(min(i, len(f.rows)-1), 0)
	if f.col = col; !f.usable(f.at, col) {
		f.col = cellType
	}
	f.cell = nil
	r := f.rows[f.at]
	switch f.col {
	case cellName:
		f.cell = newInput(r.name)
	case cellValue:
		f.cell = newInput(r.text)
	}
	if f.cell != nil {
		f.cell.code = false
	}
}

// step moves to the next cell, or to the one before. After the last value, it
// adds a field.
func (f *docForm) step(by int) {
	i, col := f.at, f.col
	for {
		if col += by; col == cellCount {
			if i++; i == len(f.rows) {
				f.add(false)
				return
			}
			col = cellName
		} else if col < 0 {
			if i--; i < 0 {
				return
			}
			col = cellCount - 1
		}
		if f.usable(i, col) {
			f.focus(i, col)
			return
		}
	}
}

// add makes an empty field after the current one, or in it.
func (f *docForm) add(inside bool) {
	f.commit()
	if len(f.rows) == 0 {
		f.rows = []docRow{{kind: "string"}}
		f.focus(0, cellName)
		return
	}
	cur := f.rows[f.at]
	r, at := docRow{depth: cur.depth, kind: "string", item: cur.item}, f.end(f.at)
	if inside {
		if cur.kind != "object" && cur.kind != "array" {
			f.note = "Only an object or an array has fields in it. Change the type first."
			return
		}
		r.depth, r.item = cur.depth+1, cur.kind == "array"
	}
	if cur.item && !inside || r.item { // the items of a list often have the same type
		if at > 0 && f.rows[at-1].item && f.rows[at-1].depth == r.depth && f.rows[at-1].fixed == nil {
			r.kind = f.rows[at-1].kind
		}
	}
	if r.kind == "objectId" || r.kind == "date" {
		r.text = freshText(r.kind)
	}
	f.rows, f.changed = slices.Insert(f.rows, at, r), true
	f.renumber()
	col := cellName
	if r.item {
		col = cellValue
	}
	f.cell = nil // the row of the old text can be a different one now
	f.focus(at, col)
}

func (f *docForm) remove() {
	if len(f.rows) == 0 {
		return
	}
	if r := f.rows[f.at]; r.depth == 0 && r.name == "_id" && f.button == "Save" {
		f.note = "The _id of a document cannot change"
		return
	}
	f.cell = nil
	f.rows, f.changed = slices.Delete(f.rows, f.at, f.end(f.at)), true
	f.renumber()
	if len(f.rows) == 0 {
		f.add(false)
		return
	}
	f.focus(f.at, f.col)
}

// renumber gives the items of the lists their numbers.
func (f *docForm) renumber() {
	var next []int
	for i := range f.rows {
		r := &f.rows[i]
		for len(next) <= r.depth {
			next = append(next, 0)
		}
		next = next[:r.depth+1]
		if r.item {
			r.name = strconv.Itoa(next[r.depth])
			next[r.depth]++
		} else {
			next[r.depth] = 0
		}
	}
}

func freshText(kind string) string {
	v, _ := mdb.Make(map[string]string{"objectId": "ObjectId", "date": "ISODate"}[kind], nil)
	return mdb.Text(v)
}

// setKind changes the type of the row, and keeps the text if it fits.
func (f *docForm) setKind(kind string) {
	f.commit()
	r := &f.rows[f.at]
	if r.kind == kind {
		return
	}
	f.changed = true
	if r.kind == "object" || r.kind == "array" {
		f.rows = slices.Delete(f.rows, f.at+1, f.end(f.at))
		r = &f.rows[f.at]
		r.text = ""
	}
	if r.fixed != nil {
		r.text, r.fixed = "", nil
	}
	r.kind = kind
	switch kind {
	case "object", "array":
		r.text = ""
		f.rows = slices.Insert(f.rows, f.at+1, docRow{depth: r.depth + 1, kind: "string", item: kind == "array"})
		f.renumber()
	case "null":
		r.text = ""
	default:
		if _, why := r.value(); why != "" {
			r.text = map[string]string{"int": "0", "long": "0", "double": "0", "decimal": "0", "bool": "false"}[kind]
			if kind == "objectId" || kind == "date" {
				r.text = freshText(kind)
			}
		}
	}
}

func (a *App) docKey(f *docForm, m tea.KeyPressMsg) tea.Cmd {
	k := m.String()
	switch k {
	case "esc", "ctrl+q":
		f.commit()
		a.leaveForm(f.changed)
		return nil
	case "ctrl+s":
		d, bad, why := f.build()
		if f.note = why; why != "" {
			f.showError(bad)
			return nil
		}
		old := a.dialog
		cmd, why := f.save(d)
		if f.note = why; why == "" && a.dialog == old {
			a.dialog = nil
		}
		return cmd
	case "ctrl+t":
		d, bad, why := f.build()
		if f.note = why; why != "" {
			f.showError(bad)
			return nil
		}
		f.asText(d)
		return nil
	case "ctrl+n":
		f.note = ""
		f.add(false)
		return nil
	case "ctrl+o":
		f.note = ""
		f.add(true)
		return nil
	case "ctrl+d":
		f.note = ""
		f.remove()
		return nil
	case "tab", "enter":
		if k == "enter" && f.col == cellType {
			a.pickKind(f)
			return nil
		}
		f.step(1)
		return nil
	case "shift+tab":
		f.step(-1)
		return nil
	case "up", "down", "pgup", "pgdown":
		by := map[string]int{"up": -1, "down": 1, "pgup": -10, "pgdown": 10}[k]
		f.focus(f.at+by, f.col)
		return nil
	}
	f.note = ""
	if f.cell == nil {
		i := slices.Index(docKinds, f.rows[f.at].kind)
		switch k {
		case "space":
			a.pickKind(f)
		case "left":
			f.setKind(docKinds[(max(i, 0)-1+len(docKinds))%len(docKinds)])
		case "right":
			f.setKind(docKinds[(i+1)%len(docKinds)])
		}
		return nil
	}
	cmd, note := f.cell.key(m)
	f.note = note
	return cmd
}

func (f *docForm) showError(row int) {
	f.cell = nil
	col := cellValue
	if row < len(f.rows) && f.rows[row].name == "" {
		col = cellName
	}
	f.focus(row, col)
}

// pickKind shows the list of the types.
func (a *App) pickKind(f *docForm) {
	f.commit()
	form := a.dialog
	name := f.rows[f.at].name
	a.dialog = &dialog{title: "Type of " + cleanCell(head(name, 40)), question: "Pick a type:", items: docKinds, back: form, pick: func(i int) tea.Cmd {
		a.dialog = form
		f.setKind(docKinds[i])
		f.focus(f.at, cellValue)
		return nil
	}}
	a.dialog.cursor = max(slices.Index(docKinds, f.rows[f.at].kind), 0)
}

const docTypeW = 11

func (f *docForm) draw(c *canvas, h int) {
	c.add(paint(th.muted, fit(f.about, c.w)))
	nameW := max(min(c.w*2/5, 44), 16)
	valueW := c.w - nameW - docTypeW - 2
	c.add(paint(bold, fit(" Field", nameW)+" "+fit("Type", docTypeW)+" "+fit("Value", valueW)))
	room := max(h-sheetNote-6, 3)
	f.top = max(min(f.top, f.at, len(f.rows)-room), f.at-room+1, 0)
	end := min(len(f.rows), f.top+room)
	for i := f.top; i < end; i++ {
		r := f.rows[i]
		here := i == f.at
		indent := min(2*r.depth+1, nameW-8)
		c.zone(0, c.w, 1, func(x, _ int) tea.Cmd {
			f.note = ""
			col := cellValue
			if x < nameW {
				col = cellName
			} else if x < nameW+docTypeW+1 {
				col = cellType
			}
			f.focus(i, col)
			if col == cellType {
				c.a.pickKind(f)
			} else if start := map[int]int{cellName: indent, cellValue: nameW + docTypeW + 2}[f.col]; f.cell != nil && x >= start {
				at := c.a.click
				f.cell.resize(c.w-start, 1)
				c.a.clickText(f.cell, x-start, 0, rect{at.x - x + start, at.y, c.w - start, 1})
			}
			return nil
		}, func(by int) tea.Cmd { f.focus(f.at+by, f.col); return nil })
		text := func(col, x, w int, plain, style string) string {
			if !here || f.col != col {
				return paint(style, fit(plain, w))
			}
			if f.cell == nil {
				return paint(th.selected, fit(plain, w))
			}
			if f.cell.size != [2]int{w, 1} {
				f.cell.resize(w, 1)
			}
			c.text = rect{x, len(c.lines), w, 1}
			return th.current + strings.ReplaceAll(f.cell.view(w, true)[0], reset, reset+th.current) + reset
		}
		name, style := r.name, th.syntax[className]
		if r.item {
			style = th.muted
		} else if name == "" {
			name, style = "name", th.lineNo
		}
		value, valueStyle := r.text, ""
		switch {
		case r.fixed != nil:
			value, valueStyle = mdb.Line(r.fixed), th.muted
			if mdb.Encrypted(r.fixed) {
				value = "encrypted"
			}
		case r.kind == "object" || r.kind == "array":
			value, valueStyle = strings.Repeat("·", 3), th.muted
		case r.kind == "string":
			if valueStyle = th.syntax[classString]; value == "" {
				value, valueStyle = "empty text", th.lineNo
			}
		case r.kind == "null":
			value, valueStyle = "null", th.muted
		default:
			valueStyle = th.syntax[classNumber]
		}
		c.add(strings.Repeat(" ", indent) + text(cellName, indent, nameW-indent, name, style) + " " + text(cellType, nameW+1, docTypeW, r.kind, th.syntax[classType]) + " " +
			text(cellValue, nameW+docTypeW+2, valueW, value, valueStyle))
	}
	for range room - (end - f.top) {
		c.blank()
	}
	style := ""
	if f.note != "" {
		style = th.bad
	}
	for _, line := range pad(wrap(f.note, c.w, sheetNote), c.w, sheetNote) {
		c.add(style + line + reset)
	}
	c.buttons([]hint{{"ctrl+s", f.button}, {"ctrl+n", "Add field"}, {"ctrl+o", "Add inside"}, {"ctrl+d", "Delete field"}, {"ctrl+t", "As text"}, {"esc", "Cancel"}})
}

// docEditor edits a document with the form, or as a text if the form cannot
// show it. path is the field for the cursor.
func (a *App) docEditor(title, about, button string, d bson.D, path []string, p *collPane, save func(bson.D) (tea.Cmd, string), saveText func(string) (tea.Cmd, string)) {
	text := func(d bson.D) {
		a.editText(title, about, mdb.Format(d), p, saveText)
		if a.dialog != nil && a.dialog.edit != nil {
			a.dialog.edit.form = func(text string) string {
				d, why := document(text)
				if why != "" {
					return why
				}
				a.docEditor(title, about, button, d, nil, p, save, saveText)
				if a.dialog.doc == nil {
					return "The document is too large for the form"
				}
				a.dialog.doc.changed = true
				return ""
			}
		}
	}
	rows, ok := docRows(d, 0, nil)
	if !ok {
		text(d)
		return
	}
	f := &docForm{rows: rows, button: button, about: about, pane: p, save: save, asText: text}
	if len(rows) == 0 {
		f.rows = []docRow{{kind: "string"}}
	}
	a.dialog = &dialog{title: title, doc: f}
	at, col := 0, cellValue
	if path != nil {
		i, depth := 0, 0
		for _, name := range path {
			for i < len(rows) && (rows[i].depth != depth || rows[i].name != name) {
				i++
			}
			at, i, depth = i, i+1, depth+1
		}
	} else if len(rows) > 1 && rows[0].name == "_id" {
		at = 1
	}
	if at >= len(f.rows) {
		at = 0
	}
	if f.rows[at].name == "" {
		col = cellName
	}
	f.focus(at, col)
	f.changed = false
}

// inputCell is the text with the cursor in a form, or nil.
func (d *dialog) inputCell() *tab {
	switch {
	case d.sheet != nil:
		return d.sheet.at.in
	case d.doc != nil:
		return d.doc.cell
	}
	return nil
}

// touched tells the form that a paste changed it.
func (d *dialog) touched() {
	if d.sheet != nil {
		d.sheet.changed = true
	}
}
