package ui

import (
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/mdb"
)

// sheet is a form with named rows, for example for a new collection.
type sheet struct {
	rows    func() []*sheetRow // the visible rows; a choice can show more of them
	at      *sheetRow          // the row with the cursor
	top     int
	note    string
	button  string // the name of the action
	submit  func() (cmd tea.Cmd, why string)
	asText  func() // shows the same as a text; can be nil
	pane    *collPane
	changed bool
}

// sheetRow is a text, a choice or a switch.
type sheetRow struct {
	name, hint string
	in         *tab     // the text; nil for the others
	choices    []string // the choice
	pick       int
	check, on  bool // the switch
}

func textRow(name, value, hint string) *sheetRow {
	r := &sheetRow{name: name, hint: hint, in: newInput(value)}
	r.in.code = false
	return r
}

func choiceRow(name string, choices ...string) *sheetRow {
	return &sheetRow{name: name, choices: choices}
}
func checkRow(name, hint string) *sheetRow { return &sheetRow{name: name, hint: hint, check: true} }

// text returns the typed text, or the picked choice.
func (r *sheetRow) text() string {
	if r.choices != nil {
		return r.choices[r.pick]
	}
	return strings.TrimSpace(r.in.Text())
}

// typed gives a key to the text of the row.
func (r *sheetRow) typed(m tea.KeyPressMsg) tea.Cmd {
	cmd, _ := r.in.key(m)
	return cmd
}

// number reads a row that can be empty. ok is false for a text that is not a
// whole number of 1 or more.
func (r *sheetRow) number() (n int64, ok bool) {
	if r.text() == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(r.text(), " ", ""), 10, 64)
	return n, err == nil && n > 0
}

func (a *App) openSheet(title string, s *sheet) {
	s.at = s.rows()[0]
	a.dialog = &dialog{title: title, sheet: s}
}

// refuse shows the reason, and moves the cursor to the row.
func (s *sheet) refuse(r *sheetRow, why string) (tea.Cmd, string) {
	s.at = r
	return nil, why
}

func (s *sheet) move(by int) {
	rows := s.rows()
	i := max(slices.Index(rows, s.at), 0)
	s.at = rows[(i+by+len(rows))%len(rows)]
}

func (r *sheetRow) change(by int) {
	if r.check {
		r.on = !r.on
	} else {
		r.pick = (r.pick + by + len(r.choices)) % len(r.choices)
	}
}

func (a *App) sheetKey(s *sheet, m tea.KeyPressMsg) tea.Cmd {
	k, r := m.String(), s.at
	switch {
	case k == "esc" || k == "ctrl+q":
		a.leaveForm(s.changed)
		return nil
	case k == "enter" || k == "ctrl+s":
		d := a.dialog
		cmd, why := s.submit()
		if s.note = why; why == "" && a.dialog == d {
			a.dialog = nil
		}
		return cmd
	case k == "ctrl+t" && s.asText != nil:
		s.asText()
		return nil
	case k == "tab" || k == "down":
		s.move(1)
		return nil
	case k == "shift+tab" || k == "up":
		s.move(-1)
		return nil
	case k == "ctrl+space" && r.in != nil:
		return a.openComplete()
	}
	s.note = ""
	if r.in == nil {
		switch k {
		case "space", "right":
			r.change(1)
			s.changed = true
		case "left":
			r.change(-1)
			s.changed = true
		}
		return nil
	}
	old := r.in.Text()
	cmd, note := r.in.key(m)
	s.note = note
	s.changed = s.changed || r.in.Text() != old
	return tea.Batch(cmd, a.autoComplete(m))
}

// leaveForm closes a form. It asks first if the user typed something.
func (a *App) leaveForm(changed bool) {
	d := a.dialog
	a.dialog = nil
	if changed {
		a.ask("Close without a save? The values will be lost.", func() tea.Cmd { return nil })
		a.dialog.back = d
	}
}

const (
	sheetNameW = 20
	sheetNote  = 3
)

func (s *sheet) draw(c *canvas, h int) {
	rows := s.rows()
	at := slices.Index(rows, s.at)
	if at < 0 { // a choice removed the row
		at = 0
		s.at = rows[0]
	}
	room := max(h-sheetNote-4, 3)
	s.top = max(min(s.top, at, len(rows)-room), at-room+1, 0)
	for _, r := range rows[s.top:min(len(rows), s.top+room)] {
		s.drawRow(c, r)
	}
	c.blank()
	style := ""
	for _, line := range pad(wrap(s.note, c.w, sheetNote), c.w, sheetNote) {
		if s.note != "" {
			style = th.bad
		}
		c.add(style + line + reset)
	}
	hs := []hint{{"enter", s.button}}
	if s.asText != nil {
		hs = append(hs, hint{"ctrl+t", "As text"})
	}
	c.buttons(append(hs, hint{"esc", "Cancel"}, hint{"tab", "Next"}, hint{"space", "Change"}))
}

func (s *sheet) drawRow(c *canvas, r *sheetRow) {
	focused := s.at == r
	name, style := "  "+r.name, ""
	if focused {
		name, style = "▸ "+r.name, th.accent+bold
	}
	line := paint(style, fit(name, sheetNameW))
	w := c.w - sheetNameW
	c.zone(0, c.w, 1, func(x, y int) tea.Cmd {
		s.at, s.note = r, ""
		x -= sheetNameW
		switch {
		case r.check:
			r.change(1)
			s.changed = true
		case r.choices != nil:
			for i, choice := range r.choices {
				if cw := widths.StringWidth(choice) + 3; x >= 0 && x < cw {
					r.pick, s.changed = i, true
					break
				} else {
					x -= cw
				}
			}
		case x >= 0:
			at := c.a.click
			c.a.clickText(r.in, x, 0, rect{at.x - x, at.y, w, 1})
		}
		return nil
	}, nil)
	switch {
	case r.check:
		mark := "[ ] "
		if r.on {
			mark = "[x] "
		}
		line += mark + paint(th.muted, r.hint)
	case r.choices != nil:
		for i, choice := range r.choices {
			style := th.muted
			if i == r.pick {
				if style = th.selectedOff; focused {
					style = th.selected
				}
			}
			line += paint(style, " "+choice+" ") + " "
		}
	default:
		if r.in.size != [2]int{w, 1} {
			r.in.resize(w, 1)
		}
		if focused {
			c.text = rect{sheetNameW, len(c.lines), w, 1}
		}
		if r.in.Text() == "" && !focused {
			line += paint(th.lineNo, fit(r.hint, w))
		} else {
			line += r.in.view(w, focused)[0]
		}
	}
	c.add(fitMark(line, c.w))
}

// buttons is keys with a color, for the actions of a form.
func (c *canvas) buttons(hs []hint) {
	x := 0
	var b strings.Builder
	for i, h := range hs {
		text := " " + h.label + " "
		w := widths.StringWidth(text+h.key) + 3
		if x+w > c.w {
			break
		}
		c.zone(x, w-2, 1, func(int, int) tea.Cmd { return c.a.key(keyPress(h.key)) }, nil)
		style := th.button
		if i == 0 {
			style = th.selected
		}
		b.WriteString(paint(style, text) + " " + paint(th.muted, h.key) + "  ")
		x += w
	}
	c.add(b.String() + strings.Repeat(" ", c.w-x))
}

// askNewCollection shows the form for a collection. A new database starts to
// exist with its first collection, so the same form makes both.
func (a *App) askNewCollection(conn, database string) {
	const normal, series, capped, clustered, view = 0, 1, 2, 3, 4
	base := textRow("Database", database, "a new name makes a new database")
	name := textRow("Collection", "", "the name of the collection")
	kind := choiceRow("Kind", "normal", "time series", "capped", "clustered", "view")
	timeField := textRow("Time field", "", "the field with the date, for example at")
	metaField := textRow("Meta field", "", "not necessary, for example sensor")
	steps := choiceRow("Granularity", "seconds", "minutes", "hours")
	expire := textRow("Delete after", "", "not necessary, in seconds")
	size := textRow("Size", "", "the largest size in bytes, for example 1048576")
	most := textRow("Max documents", "", "not necessary")
	source := textRow("From collection", "", "the collection that the view reads")
	stages := textRow("Pipeline", "[]", "stages, for example [{ $match: { status: \"paid\" } }]")
	collate := checkRow("Own collation", "rules for the order and the comparison of text")
	locale := textRow("Locale", "en", "for example en, de or fr")
	strength := choiceRow("Strength", "default", "1", "2", "3", "4", "5")
	numeric := checkRow("Numbers in order", "\"2\" comes before \"10\"")
	s := &sheet{button: "Create"}
	s.rows = func() []*sheetRow {
		rows := []*sheetRow{base, name, kind}
		switch kind.pick {
		case series:
			rows = append(rows, timeField, metaField, steps, expire)
		case capped:
			rows = append(rows, size, most)
		case clustered:
			rows = append(rows, expire)
		case view:
			rows = append(rows, source, stages)
		}
		if rows = append(rows, collate); collate.on {
			rows = append(rows, locale, strength, numeric)
		}
		return rows
	}
	s.submit = func() (tea.Cmd, string) {
		field := func(d bson.D, key string, v any) bson.D { return append(d, bson.E{Key: key, Value: v}) }
		options := bson.D{}
		seconds, ok := expire.number()
		switch {
		case base.text() == "":
			return s.refuse(base, "Give a name for the database")
		case strings.ContainsAny(base.text(), `/\. "$*<>:|?`):
			return s.refuse(base, "A database name cannot have a space or one of these: / \\ . \" $ * < > : | ?")
		case name.text() == "":
			return s.refuse(name, "Give a name for the collection")
		case strings.Contains(name.text(), "$") || strings.HasPrefix(name.text(), "system."):
			return s.refuse(name, "A collection name cannot have $ or start with system.")
		case !ok && (kind.pick == series || kind.pick == clustered):
			return s.refuse(expire, "Give a number of seconds")
		}
		opened := "collection"
		switch kind.pick {
		case series:
			if timeField.text() == "" {
				return s.refuse(timeField, "A time series needs the field with the date")
			}
			t := bson.D{{Key: "timeField", Value: timeField.text()}}
			if metaField.text() != "" {
				t = field(t, "metaField", metaField.text())
			}
			options = field(options, "timeseries", field(t, "granularity", steps.text()))
			opened = "timeseries"
		case capped:
			n, ok := size.number()
			if !ok || n == 0 {
				return s.refuse(size, "A capped collection needs a size in bytes")
			}
			options = field(field(options, "capped", true), "size", n)
			if n, ok = most.number(); !ok {
				return s.refuse(most, "Give a number of documents")
			} else if n > 0 {
				options = field(options, "max", n)
			}
		case clustered:
			options = field(options, "clusteredIndex", bson.D{{Key: "key", Value: bson.D{{Key: "_id", Value: 1}}}, {Key: "unique", Value: true}})
		case view:
			if source.text() == "" {
				return s.refuse(source, "Give the collection that the view reads")
			}
			p, err := mdb.EvalPipeline(stages.text())
			if err != nil {
				return s.refuse(stages, err.Error())
			}
			options = field(field(options, "viewOn", source.text()), "pipeline", p)
			opened = "view"
		}
		if seconds > 0 && (kind.pick == series || kind.pick == clustered) {
			options = field(options, "expireAfterSeconds", seconds)
		}
		if collate.on {
			if locale.text() == "" {
				return s.refuse(locale, "Give a locale, for example en")
			}
			d := bson.D{{Key: "locale", Value: locale.text()}}
			if strength.pick > 0 {
				d = field(d, "strength", int32(strength.pick))
			}
			if numeric.on {
				d = field(d, "numericOrdering", true)
			}
			options = field(options, "collation", d)
		}
		return a.createCollection(conn, base.text(), name.text(), opened, options)
	}
	title := "Create a collection"
	if database == "" {
		title = "Create a database"
	}
	a.openSheet(title, s)
	if database != "" {
		s.at = name
	}
}

// askIndex shows the form for an index.
func (p *collPane) askIndex(a *App) {
	kinds := []string{"1 (up)", "-1 (down)", "text", "2dsphere", "hashed"}
	values := []any{int32(1), int32(-1), "text", "2dsphere", "hashed"}
	var fields, types []*sheetRow
	more := func() {
		n := strconv.Itoa(len(fields) + 1)
		fields = append(fields, textRow("Field "+n, "", "the name; $** means all fields"))
		types = append(types, choiceRow("  order or type", kinds...))
	}
	more()
	name := textRow("Name", "", "empty: the app makes a name from the fields")
	unique := checkRow("Unique", "two documents cannot have the same value")
	sparse := checkRow("Sparse", "leave out documents without the field")
	hidden := checkRow("Hidden", "queries do not use it yet")
	ttl := checkRow("TTL", "delete documents some time after the date in the field")
	seconds := textRow("  Seconds", "", "for example 3600")
	partial := checkRow("Partial", "only the documents of a filter")
	filter := textRow("  Filter", "", "{ status: \"open\" }")
	filter.in.code = true
	s := &sheet{button: "Create index", pane: p}
	s.rows = func() []*sheetRow {
		if fields[len(fields)-1].text() != "" { // there is always an empty one
			more()
		}
		var rows []*sheetRow
		for i, f := range fields {
			if rows = append(rows, f); f.text() != "" {
				rows = append(rows, types[i])
			}
		}
		rows = append(rows, name, unique, sparse, hidden, ttl)
		if ttl.on {
			rows = append(rows, seconds)
		}
		if rows = append(rows, partial); partial.on {
			rows = append(rows, filter)
		}
		return rows
	}
	read := func() (keys, options bson.D, r *sheetRow, why string) {
		options = bson.D{}
		for i, f := range fields {
			n := strings.Trim(f.text(), `"'`)
			if n == "" {
				continue
			}
			if slices.ContainsFunc(keys, func(e bson.E) bool { return e.Key == n }) {
				return nil, nil, f, "The field is there two times"
			}
			keys = append(keys, bson.E{Key: n, Value: values[types[i].pick]})
		}
		if len(keys) == 0 {
			return nil, nil, fields[0], "Give the name of a field"
		}
		if name.text() != "" {
			options = append(options, bson.E{Key: "name", Value: name.text()})
		}
		for _, o := range []struct {
			row *sheetRow
			key string
		}{{unique, "unique"}, {sparse, "sparse"}, {hidden, "hidden"}} {
			if o.row.on {
				options = append(options, bson.E{Key: o.key, Value: true})
			}
		}
		if ttl.on {
			n, ok := seconds.number()
			if !ok || n == 0 {
				return nil, nil, seconds, "Give a number of seconds"
			}
			options = append(options, bson.E{Key: "expireAfterSeconds", Value: n})
		}
		if partial.on {
			d, err := mdb.EvalDoc(filter.text())
			if err != nil || len(d) == 0 {
				return nil, nil, filter, "Give a filter, for example { status: \"open\" }"
			}
			options = append(options, bson.E{Key: "partialFilterExpression", Value: d})
		}
		return keys, options, nil, ""
	}
	s.submit = func() (tea.Cmd, string) {
		keys, options, r, why := read()
		if why != "" {
			return s.refuse(r, why)
		}
		return p.createIndex(a, keys, options), ""
	}
	s.asText = func() {
		keys, options, _, why := read()
		text := "" // the text with the examples
		if why == "" {
			text = mdb.Format(append(bson.D{{Key: "key", Value: keys}}, options...))
		}
		p.indexText(a, text)
	}
	a.openSheet("Create an index on "+p.coll, s)
}
