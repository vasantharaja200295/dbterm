package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/mdb"
)

// schemaSize is the number of documents of an analysis.
const schemaSize = 1000

// schemaPart is the part Schema: the fields at the left, and the values of the
// selected one at the right.
type schemaPart struct {
	list
	s     *mdb.Schema // nil before the first analysis
	open  map[string]bool
	right bool // the cursor is in the values
	bars  list
}

type schemaRow struct {
	f     *mdb.Field
	depth int
}

func (s *schemaPart) rows() []schemaRow {
	var rows []schemaRow
	var add func(fs []*mdb.Field, depth int)
	add = func(fs []*mdb.Field, depth int) {
		for _, f := range fs {
			rows = append(rows, schemaRow{f, depth})
			if s.open[f.Path] {
				add(f.Fields, depth+1)
			}
		}
	}
	if s.s != nil {
		add(s.s.Fields, 0)
	}
	return rows
}

func (s *schemaPart) title() string {
	if s.s == nil {
		return "Schema"
	}
	return "Schema  sample of " + count(s.s.Docs, "document")
}

// analyze reads a sample. A limit in the query bar changes its size.
func (p *collPane) analyze(a *App) tea.Cmd {
	n := schemaSize
	if p.q.Limit > 0 {
		n = int(min(p.q.Limit, 100_000))
	}
	q := p.q
	var s mdb.Schema
	return p.read(a, "Analyzing…", func(ctx context.Context, c *mdb.Client) error {
		docs, err := c.Sample(ctx, p.database, p.coll, q.Filter, n)
		s = mdb.Analyze(docs)
		return err
	}, func() tea.Cmd {
		p.schema.s = &s
		p.schema.bars, p.schema.right = list{}, false
		if a.pane() == pane(p) && p.part == partSchema {
			a.focus = resultsID
		}
		return nil
	})
}

// barValue is one line at the right side.
type barValue struct {
	text  string
	bar   mdb.Bar
	picks bool // the bar has a filter
}

// values makes the lines for the selected field.
func (s *schemaPart) values(f *mdb.Field, w int) []barValue {
	var out []barValue
	add := func(text string) { out = append(out, barValue{text: text}) }
	add(paint(bold, cleanCell(head(f.Path, w))))
	add(paint(th.muted, fmt.Sprintf("In %d of %s", f.Count, count(f.Of, "document"))))
	for _, t := range f.Types {
		add("")
		add(barLine(t.Name, t.Count, f.Of, w, th.accent))
		chart := t
		if t.Items != nil {
			for _, i := range t.Items.Types {
				add("  " + barLine("item: "+i.Name, i.Count, t.Items.Count, w-2, th.muted))
				if len(i.Values) > 0 && chart == t {
					chart = i
				}
			}
		}
		bars, note := chart.Chart()
		if chart != t || len(bars) == 0 {
			_, own := t.Chart()
			if own != "" {
				add("  " + paint(th.muted, own))
			}
		}
		most := 1
		for _, b := range bars {
			most = max(most, b.Count)
		}
		for _, b := range bars {
			nameW := max(min(w/2-4, 34), 8)
			barW := max(w-nameW-12, 1)
			bar := strings.Repeat("█", (b.Count*barW+most-1)/most)
			out = append(out, barValue{bar: b, picks: b.Filter != nil,
				text: "  " + fit(b.Label, nameW) + " " + paint(th.ok, fit(bar, barW)) + " " + paint(th.muted, strconv.Itoa(b.Count))})
		}
		if note != "" && chart == t {
			add("  " + paint(th.muted, note))
		}
	}
	return out
}

// barLine is a name with a part of the whole.
func barLine(name string, n, of, w int, style string) string {
	percent := 0.0
	if of > 0 {
		percent = 100 * float64(n) / float64(of)
	}
	barW := max(min(w-26, 30), 1)
	full := min((n*barW+of/2)/max(of, 1), barW)
	return fit(name, 16) + " " + paint(style, strings.Repeat("■", full)) + paint(th.border, strings.Repeat("■", barW-full)) + fmt.Sprintf(" %.4g %%", percent)
}

func (p *collPane) drawSchema(a *App, r rect, focused bool) []string {
	s := &p.schema
	if s.s == nil {
		if p.busy != "" {
			return wrap("Analyzing…", r.w, r.h)
		}
		a.zone(r, func(int, int) tea.Cmd { a.focusOn(resultsID); return p.find(a) }, nil)
		return wrap("Click here, or press f5, to read a sample of the documents.\nThe filter above also works here. Limit changes the size of the sample.", r.w, r.h)
	}
	rows := s.rows()
	if len(rows) == 0 {
		return wrap("No documents", r.w, r.h)
	}
	left := r.w * 45 / 100
	out := s.list.view(len(rows), left, r.h, focused && !s.right, func(i int) string {
		f := rows[i].f
		mark := "  "
		if len(f.Fields) > 0 {
			mark = marker(s.open[f.Path])
		}
		name := strings.Repeat("  ", rows[i].depth) + mark + paint(th.syntax[className], cleanCell(head(f.Name, left)))
		kind := " " + f.TypeText()
		if f.Count < f.Of {
			kind += fmt.Sprintf(" %.3g %%", 100*float64(f.Count)/float64(max(f.Of, 1)))
		}
		return " " + name + paint(th.muted, cleanCell(head(kind, left)))
	})
	out = pad(out, left, r.h)
	a.zone(rect{r.x, r.y, left, r.h}, func(x, y int) tea.Cmd {
		a.focusOn(resultsID)
		if i := s.top + y; i < len(rows) {
			s.cursor, s.free, s.right, s.bars = i, false, false, list{}
			if len(rows[i].f.Fields) > 0 && (x < 2*rows[i].depth+3 || a.click.double) {
				return p.schemaKey(a, "enter")
			}
		}
		return nil
	}, func(by int) tea.Cmd { s.list.scroll(by, len(rows), r.h); return nil })

	w := r.w - left - 2
	s.cursor = max(min(s.cursor, len(rows)-1), 0)
	values := s.values(rows[s.cursor].f, w)
	var right []string
	if s.right {
		right = s.bars.view(len(values), w, r.h, focused, func(i int) string { return values[i].text })
	} else {
		s.bars.top = max(min(s.bars.top, len(values)-r.h), 0)
		for i := s.bars.top; i < min(len(values), s.bars.top+r.h); i++ {
			right = append(right, fitMark(values[i].text, w))
		}
	}
	right = pad(right, w, r.h)
	a.zone(rect{r.x + left + 2, r.y, w, r.h}, func(_, y int) tea.Cmd {
		a.focusOn(resultsID)
		if i := s.bars.top + y; i < len(values) {
			s.right, s.bars.cursor = true, i
			if a.click.double {
				return p.schemaKey(a, "f")
			}
		}
		return nil
	}, func(by int) tea.Cmd { s.bars.scroll(by, len(values), r.h); return nil })
	for i := range out {
		out[i] += paint(th.border, "│") + " " + right[i]
	}
	return out
}

func (p *collPane) schemaKey(a *App, k string) tea.Cmd {
	s := &p.schema
	rows := s.rows()
	if len(rows) == 0 {
		if k == "enter" {
			return p.find(a)
		}
		return nil
	}
	s.cursor = max(min(s.cursor, len(rows)-1), 0)
	f := rows[s.cursor].f
	if k == "tab" {
		s.right = !s.right
		return nil
	}
	if s.right {
		values := s.values(f, 80)
		switch k {
		case "left", "esc":
			s.right = false
		case "f", "enter", "space":
			if v := values[max(min(s.bars.cursor, len(values)-1), 0)]; v.picks {
				filter, err := mdb.EvalDoc(p.inputs[qFilter].Text())
				if err != nil {
					a.msg = "Filter: " + err.Error()
					return nil
				}
				p.setFilter(filter, f.Path, v.bar.Filter)
				a.msg = "Added to the filter. Press f5 to analyze, or 1 to see the documents."
			}
		default:
			s.bars.key(k, len(values), 10)
		}
		return nil
	}
	switch k {
	case "enter", "space", "right", "left":
		if len(f.Fields) > 0 && (k == "enter" || k == "space" || s.open[f.Path] == (k == "left")) {
			if s.open == nil {
				s.open = map[string]bool{}
			}
			s.open[f.Path] = !s.open[f.Path]
		} else if k == "right" || k == "enter" {
			s.right = true
		}
	case "f":
		s.right = true
		a.msg = "Select a value, and press f again"
	case "y":
		return copyText(f.Path)
	default:
		s.bars = list{}
		s.key(k, len(rows), 10)
	}
	return nil
}

// showIndexes puts the indexes in the grid.
func (p *collPane) showIndexes(all []mdb.Index) {
	p.indexes, p.indexed = all, true
	r := db.Result{Columns: []string{"Name", "Fields", "Type", "Size", "Uses", "Properties"}}
	for _, x := range all {
		size, uses := "unknown", "unknown"
		if x.Size >= 0 {
			size = bytesText(x.Size)
		}
		if x.Uses >= 0 {
			uses = groups(x.Uses) + " since " + x.Since.Local().Format("2006-01-02")
		}
		r.Rows = append(r.Rows, []db.Cell{{Text: x.Name}, {Text: mdb.Line(x.Keys)}, {Text: x.Type}, {Text: size}, {Text: uses}, {Text: strings.Join(x.Props, ", ")}})
	}
	row := p.grid.row
	p.grid.SetResult(r)
	p.grid.row = max(min(row, len(all)-1), 0)
}

func (p *collPane) indexKey(a *App, k string) tea.Cmd {
	if !p.indexed {
		return nil
	}
	change := func() bool {
		why := p.editable(a)
		if a.msg = why; why == "" && p.kind == "timeseries" && k == "h" {
			a.msg = "An index of a time series cannot be hidden"
		}
		return a.msg == ""
	}
	if k == "a" {
		if change() {
			p.askIndex(a)
		}
		return nil
	}
	if len(p.indexes) == 0 {
		return nil
	}
	x := p.indexes[p.grid.row]
	switch k {
	case "enter":
		a.dialog = &dialog{title: x.Name, question: p.ns(), body: &textView{text: mdb.Format(x.Spec)}}
	case "y":
		a.msg = "Copied"
		return copyText(mdb.Format(x.Spec))
	case "d", "h":
		if !change() {
			return nil
		}
		if x.Name == "_id_" {
			a.msg = "The server needs the index of _id"
			return nil
		}
		if k == "h" {
			return p.write(a, func(ctx context.Context, c *mdb.Client) (string, error) {
				if x.Hidden {
					return "The server uses " + x.Name + " again", c.HideIndex(ctx, p.database, p.coll, x.Name, false)
				}
				return "Queries do not use " + x.Name + " now", c.HideIndex(ctx, p.database, p.coll, x.Name, true)
			})
		}
		a.ask("Drop the index "+cleanCell(head(x.Name, 60))+" of "+p.ns()+"? Queries that use it can get slow.\nTip: hide it first with h, and see the effect.", func() tea.Cmd {
			return p.write(a, func(ctx context.Context, c *mdb.Client) (string, error) {
				return "Dropped " + x.Name, c.DropIndex(ctx, p.database, p.coll, x.Name)
			})
		})
	default:
		p.grid.key(k, max(p.grid.page, 1))
	}
	return nil
}

// indexText is the form of an index as a text. An empty text gets examples.
func (p *collPane) indexText(a *App, text string) {
	const example = `{
  key: { field: 1 },  // 1, -1, "text", "2dsphere", "hashed"; "$**" for all fields
  // unique: true,
  // sparse: true,
  // hidden: true,
  // expireAfterSeconds: 3600,
  // partialFilterExpression: { field: { $gt: 0 } },
  // collation: { locale: "en" },
  // name: "my_index",
}`
	if text == "" {
		text = example
	}
	a.editText("Create an index on "+p.coll, "Remove // to use an option.", text, p, func(text string) (tea.Cmd, string) {
		d, why := document(text)
		if why != "" {
			return nil, why
		}
		keys, _ := mdb.Get(d, "key").(bson.D)
		if len(keys) == 0 {
			return nil, "Give the fields in key, for example { status: 1 }"
		}
		options := bson.D{}
		for _, e := range d {
			if e.Key != "key" {
				options = append(options, e)
			}
		}
		return p.createIndex(a, keys, options), ""
	})
}

func (p *collPane) createIndex(a *App, keys, options bson.D) tea.Cmd {
	a.note("The server makes the index…")
	return p.write(a, func(ctx context.Context, c *mdb.Client) (string, error) {
		start := time.Now()
		err := c.CreateIndex(ctx, p.database, p.coll, keys, options)
		return fmt.Sprintf("Made the index in %.1f s", time.Since(start).Seconds()), err
	})
}

func (p *collPane) drawRules(a *App, r rect, focused bool) []string {
	if !p.ruled {
		return nil
	}
	if p.verdict != nil {
		out := p.verdict.view(r.w, r.h, focused)
		p.verdict.zones(a, r, resultsID)
		return out
	}
	if len(p.rules.Rules) == 0 {
		return wrap("The collection has no rules.\nPress e to write rules, or g to generate them from a sample of the documents.", r.w, r.h)
	}
	lines := strings.Split(mdb.Format(p.rules.Rules), "\n")
	about := map[string]string{"strict": "for all inserts and updates", "moderate": "for inserts, and for updates of documents that pass", "off": "for no document", "constraint": "always, also for the documents that exist"}[p.rules.Level]
	action := map[string]string{"error": "refuses the write", "warn": "writes, and adds a line to its log", "errorAndLog": "refuses the write, and adds a line to its log"}[p.rules.Action]
	head := []string{fitMark(paint(th.muted, " Level  ")+paint(bold, p.rules.Level)+paint(th.muted, "  "+about), r.w), fitMark(paint(th.muted, " Action ")+paint(bold, p.rules.Action)+paint(th.muted, "  "+action), r.w), strings.Repeat(" ", r.w)}
	h := max(r.h-len(head), 1)
	a.zone(r, func(int, int) tea.Cmd { a.focusOn(resultsID); return nil }, func(by int) tea.Cmd { p.ruleText.scroll(by, len(lines), h); return nil })
	return append(head, p.ruleText.view(len(lines), r.w, h, focused, func(i int) string { return colored(" "+lines[i], r.w) })...)
}

func (p *collPane) rulesKey(a *App, k string) tea.Cmd {
	if !p.ruled {
		return nil
	}
	if p.verdict != nil {
		if k == "esc" || k == "left" && p.verdict.cursor == 0 {
			p.verdict = nil
			return nil
		}
		if p.verdict.key(k) {
			return nil
		}
	}
	change := func() bool {
		a.msg = p.editable(a)
		return a.msg == ""
	}
	switch k {
	case "e":
		if change() {
			rules := p.rules
			if len(rules.Rules) == 0 {
				rules.Rules = bson.D{{Key: "$jsonSchema", Value: bson.D{{Key: "bsonType", Value: "object"}, {Key: "required", Value: bson.A{"field"}},
					{Key: "properties", Value: bson.D{{Key: "field", Value: bson.D{{Key: "bsonType", Value: "string"}, {Key: "description", Value: "must be a string"}}}}}}}}
			}
			p.editRules(a, rules)
		}
	case "g":
		if !change() {
			return nil
		}
		var s mdb.Schema
		input := a.inputs
		return p.read(a, "Reading a sample…", func(ctx context.Context, c *mdb.Client) error {
			docs, err := c.Sample(ctx, p.database, p.coll, nil, schemaSize)
			s = mdb.Analyze(docs)
			return err
		}, func() tea.Cmd {
			switch {
			case input != a.inputs || a.dialog != nil:
			case s.Docs == 0:
				a.note("The collection has no documents")
			default:
				p.editRules(a, mdb.Validation{Rules: s.Rules(), Level: p.rules.Level, Action: p.rules.Action})
			}
			return nil
		})
	case "t":
		if len(p.rules.Rules) == 0 {
			a.msg = "There are no rules"
			return nil
		}
		var v *docView
		return p.read(a, "Checking the documents…", func(ctx context.Context, c *mdb.Client) error {
			good, bad, n, err := c.CheckRules(ctx, p.database, p.coll, p.rules.Rules)
			if err != nil {
				return err
			}
			var docs []bson.D
			text := "All documents pass. Press esc to go back."
			if bad != nil {
				docs = append(docs, bad)
				text = groups(n) + " documents fail. The first document below fails. Press esc to go back."
			}
			if good != nil {
				docs = append(docs, good)
				if bad != nil {
					text += "\nThe second one passes."
				}
			}
			v = newDocView(docs, docList)
			v.text = text
			return nil
		}, func() tea.Cmd { p.verdict = v; return nil })
	case "d":
		if len(p.rules.Rules) > 0 && change() {
			a.ask("Remove the rules of "+p.ns()+"? The server then accepts all documents.", func() tea.Cmd {
				return p.write(a, func(ctx context.Context, c *mdb.Client) (string, error) {
					return "Removed the rules", c.SetValidation(ctx, p.database, p.coll, mdb.Validation{Level: p.rules.Level, Action: p.rules.Action})
				})
			})
		}
	default:
		p.ruleText.key(k, strings.Count(mdb.Format(p.rules.Rules), "\n")+1, 10)
	}
	return nil
}

func (p *collPane) editRules(a *App, v mdb.Validation) {
	text := "{\n  level: " + mdb.Quote(v.Level) + ",   // strict, moderate or off\n  action: " + mdb.Quote(v.Action) + ",  // error or warn\n  rules: " + strings.ReplaceAll(mdb.Format(v.Rules), "\n", "\n  ") + "\n}"
	a.editText("Rules of "+p.coll, "The server checks each document that you write.", text, p, func(text string) (tea.Cmd, string) {
		d, why := document(text)
		if why != "" {
			return nil, why
		}
		var v mdb.Validation
		v.Rules, _ = mdb.Get(d, "rules").(bson.D)
		v.Level, _ = mdb.Get(d, "level").(string)
		v.Action, _ = mdb.Get(d, "action").(string)
		if v.Rules == nil || v.Level == "" || v.Action == "" {
			return nil, "The text needs level, action and rules"
		}
		return p.write(a, func(ctx context.Context, c *mdb.Client) (string, error) {
			return "Saved the rules. Press t to check the documents.", c.SetValidation(ctx, p.database, p.coll, v)
		}), ""
	})
}
