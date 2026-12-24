package ui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/mdb"
)

// stage is one step of a pipeline. body is the text after the operator.
type stage struct {
	op, body string
	off      bool
}

// aggPart is the part Aggregations.
type aggPart struct {
	list
	stages  []stage
	docs    *docView // the preview, or the result
	result  bool     // docs is the result of a full run
	more    bool     // the result has more documents
	upTo    int      // the preview shows the documents after this stage
	options mdb.Query
	optText string
}

// stageKind is a stage that the user can add. For the body, the text has an
// example.
type stageKind struct{ name, about, body string }

var stageKinds = []stageKind{
	{"$match", "Keep the documents that match a filter", "{\n  field: \"value\"\n}"},
	{"$group", "Group documents, and compute sums and counts", "{\n  _id: \"$field\",\n  count: { $sum: 1 }\n}"},
	{"$project", "Choose or compute fields", "{\n  field: 1\n}"},
	{"$sort", "Sort the documents", "{\n  field: -1\n}"},
	{"$lookup", "Join documents of a different collection", "{\n  from: \"collection\",\n  localField: \"field\",\n  foreignField: \"_id\",\n  as: \"result\"\n}"},
	{"$unwind", "Make one document for each item of an array", "{\n  path: \"$field\",\n  preserveNullAndEmptyArrays: false\n}"},
	{"$limit", "Keep the first documents", "10"},
	{"$skip", "Leave out the first documents", "10"},
	{"$addFields", "Add computed fields", "{\n  field: { $sum: [\"$a\", \"$b\"] }\n}"},
	{"$set", "The same as $addFields", "{\n  field: \"value\"\n}"},
	{"$unset", "Remove fields", "[\"field\"]"},
	{"$count", "Count the documents", "\"count\""},
	{"$sortByCount", "Count each value, the most frequent first", "\"$field\""},
	{"$bucket", "Group into ranges that you give", "{\n  groupBy: \"$field\",\n  boundaries: [0, 10, 100],\n  default: \"other\"\n}"},
	{"$bucketAuto", "Group into a number of ranges", "{\n  groupBy: \"$field\",\n  buckets: 5\n}"},
	{"$facet", "Run more than one pipeline on the same documents", "{\n  first: [{ $count: \"n\" }],\n  second: [{ $limit: 5 }]\n}"},
	{"$replaceRoot", "Replace the document with one of its fields", "{\n  newRoot: \"$field\"\n}"},
	{"$replaceWith", "The same as $replaceRoot", "\"$field\""},
	{"$sample", "Take random documents", "{\n  size: 10\n}"},
	{"$graphLookup", "Follow a chain of references", "{\n  from: \"collection\",\n  startWith: \"$field\",\n  connectFromField: \"field\",\n  connectToField: \"_id\",\n  as: \"result\"\n}"},
	{"$setWindowFields", "Compute over a window of documents, for example a running sum", "{\n  partitionBy: \"$field\",\n  sortBy: { date: 1 },\n  output: {\n    total: { $sum: \"$amount\", window: { documents: [\"unbounded\", \"current\"] } }\n  }\n}"},
	{"$densify", "Fill gaps in a series of dates or numbers", "{\n  field: \"date\",\n  range: { step: 1, unit: \"day\", bounds: \"full\" }\n}"},
	{"$fill", "Fill missing values", "{\n  output: { field: { value: 0 } }\n}"},
	{"$unionWith", "Add the documents of a different collection", "{\n  coll: \"collection\",\n  pipeline: []\n}"},
	{"$geoNear", "Sort by the distance from a point. It must be the first stage", "{\n  near: { type: \"Point\", coordinates: [0, 0] },\n  distanceField: \"distance\"\n}"},
	{"$redact", "Remove parts of the documents by a condition", "{\n  $cond: { if: true, then: \"$$KEEP\", else: \"$$PRUNE\" }\n}"},
	{"$indexStats", "The use of each index. It must be the first stage", "{}"},
	{"$collStats", "Numbers of the collection. It must be the first stage", "{\n  storageStats: {}\n}"},
	{"$merge", "Write the result into a collection", "{\n  into: \"collection\",\n  on: \"_id\",\n  whenMatched: \"merge\",\n  whenNotMatched: \"insert\"\n}"},
	{"$out", "Replace a collection with the result", "\"collection\""},
}

// pipeline reads the texts of the stages up to a number, without the ones that
// are off.
func (g *aggPart) pipeline(upTo int) (bson.A, error) {
	out := bson.A{}
	for i, s := range g.stages[:min(upTo, len(g.stages))] {
		if s.off {
			continue
		}
		v, err := mdb.Eval(s.body)
		if err != nil {
			return nil, fmt.Errorf("Stage %d %s: %w", i+1, s.op, err)
		}
		out = append(out, bson.D{{Key: s.op, Value: v}})
	}
	return out, nil
}

func (g *aggPart) title(a *App) string {
	d := g.docs
	switch {
	case d == nil:
		return "Aggregations"
	case g.result:
		more := ""
		if g.more {
			more = "first "
		}
		return "Result  " + more + count(len(d.docs), "document") + "  " + docModeNames[d.mode]
	case g.upTo == 0:
		return "Preview of the collection  " + docModeNames[d.mode]
	}
	return fmt.Sprintf("Preview after stage %d  %s  %s", g.upTo, count(len(d.docs), "document"), docModeNames[d.mode])
}

// preview shows some documents after the selected stage.
func (p *collPane) preview(a *App) tea.Cmd {
	g := &p.agg
	g.cursor = max(min(g.cursor, len(g.stages)-1), 0)
	upTo := min(g.cursor+1, len(g.stages))
	stages, err := g.pipeline(upTo)
	if err != nil {
		p.err, g.docs = err.Error(), nil
		return nil
	}
	var docs []bson.D
	return p.read(a, "Loading…", func(ctx context.Context, c *mdb.Client) (err error) {
		docs, err = c.Preview(ctx, p.database, p.coll, stages, g.options)
		return err
	}, func() tea.Cmd { p.showAgg(docs, upTo, false, false); return nil })
}

func (p *collPane) showAgg(docs []bson.D, upTo int, result, more bool) {
	g, mode := &p.agg, docList
	if g.docs != nil {
		mode = g.docs.mode
	}
	g.docs, g.upTo, g.result, g.more = newDocView(docs, mode), upTo, result, more
}

// runStages runs the full pipeline. It asks before a stage that writes.
func (p *collPane) runStages(a *App) tea.Cmd {
	g := &p.agg
	stages, err := g.pipeline(len(g.stages))
	if err != nil {
		p.err = err.Error()
		return nil
	}
	run := func() tea.Cmd {
		p.keepRecent(a, p.savedQuery(""))
		if mdb.Writes(stages) { // a different read must not stop it
			c, cmd := p.client(a)
			if c == nil {
				return cmd
			}
			a.note("The pipeline runs…")
			return a.manage(p.conn, func(ctx context.Context) (string, error) {
				_, _, err := c.Aggregate(ctx, p.database, p.coll, stages, g.options, 1)
				return "The pipeline wrote its result", err
			})
		}
		var docs []bson.D
		var more bool
		maxRows := a.w.MaxRows
		return p.read(a, "Running…", func(ctx context.Context, c *mdb.Client) (err error) {
			docs, more, err = c.Aggregate(ctx, p.database, p.coll, stages, g.options, maxRows)
			return err
		}, func() tea.Cmd {
			p.showAgg(docs, len(g.stages), true, more)
			return nil
		})
	}
	if mdb.Writes(stages) {
		last := g.stages[len(g.stages)-1]
		a.ask("This pipeline writes to the database. Run it?\n"+last.op+" "+cleanCell(head(strings.Join(strings.Fields(last.body), " "), 200)), run)
		return nil
	}
	return run()
}

func (p *collPane) drawStages(a *App, r rect, focused bool) []string {
	g := &p.agg
	s := &strip{a: a, x: r.x, y: r.y, w: r.w}
	button := func(name, key string) {
		s.add(th.button, " "+name+" ", func() tea.Cmd { a.focus = editorID; return p.key(a, keyPress(key), false) })
		s.add("", " ", nil)
	}
	s.add("", " ", nil)
	for _, b := range [][2]string{{"+ Stage", "a"}, {"Run", "ctrl+r"}, {"Text", "t"}, {"Save", "s"}, {"Open", "o"}, {"Plan", "p"}, {"Export", "x"}, {"Code", "g"}} {
		button(b[0], b[1])
	}
	if g.optText != "" {
		s.add(th.muted, " "+oneLine(g.optText), nil)
	}
	rows := []string{s.end("", nil, 0)}
	h := r.h - 1
	if len(g.stages) == 0 {
		return append(rows, wrap(" No stages yet. Press a to add the first one.", r.w, h)...)
	}
	a.zone(rect{r.x, r.y + 1, r.w, h}, func(x, y int) tea.Cmd {
		a.focus = editorID
		i := g.top + y
		if i >= len(g.stages) {
			return nil
		}
		g.cursor, g.free = i, false
		if x >= 4 && x < 7 {
			return p.key(a, keyPress("space"), false)
		}
		if a.click.double {
			return p.key(a, keyPress("e"), false)
		}
		from := i
		a.drag = func(_, y int, end bool) { // move the stage
			to := max(min(g.top+y-r.y-1, len(g.stages)-1), 0)
			for from != to {
				step := 1
				if to < from {
					step = -1
				}
				g.stages[from], g.stages[from+step] = g.stages[from+step], g.stages[from]
				from += step
			}
			g.cursor = from
		}
		return p.preview(a)
	}, func(by int) tea.Cmd { g.scroll(by, len(g.stages), h); return nil })
	return append(rows, g.list.view(len(g.stages), r.w, h, focused, func(i int) string {
		st := g.stages[i]
		mark, op, body := "[x]", paint(th.syntax[classKeyword], fit(st.op, 14)), colored(strings.Join(strings.Fields(st.body), " "), max(r.w-24, 1))
		if st.off {
			mark, op, body = "[ ]", paint(th.muted, fit(st.op, 14)), paint(th.muted, fit(strings.Join(strings.Fields(st.body), " "), max(r.w-24, 1)))
		}
		return fmt.Sprintf("%3d %s %s %s", i+1, mark, op, body)
	})...)
}

func (p *collPane) stagesKey(a *App, k string, main bool) tea.Cmd {
	g := &p.agg
	if main && g.docs != nil {
		switch {
		case g.docs.key(k):
			return nil
		case k == "y" || k == "Y":
			a.msg = "Copied"
			return copyText(g.docs.toCopy(k == "Y"))
		case k == "enter":
			_, path, value := g.docs.at()
			a.viewValue(path, value)
			return nil
		}
	}
	all := func(f func(stages bson.A) tea.Cmd) tea.Cmd {
		stages, err := g.pipeline(len(g.stages))
		if err != nil {
			p.err = err.Error()
			return nil
		}
		return f(stages)
	}
	i := g.cursor
	switch k {
	case "a", "i":
		return p.addStage(a)
	case "t":
		p.stagesText(a)
		return nil
	case "s", "ctrl+s":
		p.askSave(a)
		return nil
	case "o", "h", "alt+h":
		p.showSaved(a)
		return nil
	case "p":
		return all(func(s bson.A) tea.Cmd { return p.explain(a, s) })
	case "g":
		return all(func(s bson.A) tea.Cmd { p.askCode(a, s); return nil })
	case "x":
		return all(func(s bson.A) tea.Cmd { p.askExportStages(a, s); return nil })
	case "w":
		return all(func(s bson.A) tea.Cmd { p.askView(a, s); return nil })
	case "O":
		p.stageOptions(a)
		return nil
	case "tab":
		a.focusOn(resultsID)
		return nil
	}
	if len(g.stages) == 0 {
		return nil
	}
	switch k {
	case "up", "down", "home", "end", "pgup", "pgdown":
		g.list.key(k, len(g.stages), 5)
		if g.cursor == i {
			return nil
		}
		return p.preview(a)
	case "e", "enter":
		p.editStage(a, i)
	case "space":
		g.stages[i].off = !g.stages[i].off
		return p.preview(a)
	case "d", "delete":
		g.stages = slices.Delete(g.stages, i, i+1)
		return p.preview(a)
	case "c":
		g.stages = slices.Insert(g.stages, i+1, g.stages[i])
		g.cursor++
		return p.preview(a)
	case "K", "J", "shift+up", "shift+down":
		to := i + 1
		if k == "K" || k == "shift+up" {
			to = i - 1
		}
		if to >= 0 && to < len(g.stages) {
			g.stages[i], g.stages[to] = g.stages[to], g.stages[i]
			g.cursor = to
			return p.preview(a)
		}
	}
	return nil
}

// addStage lets the user pick a stage. It comes after the selected one.
func (p *collPane) addStage(a *App) tea.Cmd {
	d := &dialog{title: "Add a stage", question: "Type to filter:"}
	for _, s := range stageKinds {
		d.items = append(d.items, fit(s.name, 18)+s.about)
		d.search = append(d.search, strings.ToLower(s.name+" "+s.about))
	}
	d.pick = func(i int) tea.Cmd {
		g := &p.agg
		at := 0
		if len(g.stages) > 0 {
			at = g.cursor + 1
		}
		p.stageText(a, "Add stage "+strconv.Itoa(at+1), stage{op: stageKinds[i].name, body: stageKinds[i].body}, func(s stage) {
			g.stages = slices.Insert(g.stages, at, s)
			g.cursor = at
		})
		return nil
	}
	d.filter()
	a.dialog = d
	return nil
}

func (p *collPane) editStage(a *App, i int) {
	p.stageText(a, "Edit stage "+strconv.Itoa(i+1), p.agg.stages[i], func(s stage) { p.agg.stages[i] = s })
}

func (p *collPane) stageText(a *App, title string, s stage, done func(stage)) {
	about := ""
	for _, k := range stageKinds {
		if k.name == s.op {
			about = ": " + k.about
		}
	}
	a.editText(title, s.op+about, s.body, p, func(text string) (tea.Cmd, string) {
		if _, err := mdb.Eval(text); err != nil {
			return nil, err.Error()
		}
		s.body = strings.TrimSpace(text)
		done(s)
		return p.preview(a), ""
	})
}

// stagesText edits the full pipeline as one text.
func (p *collPane) stagesText(a *App) {
	g := &p.agg
	var b strings.Builder
	b.WriteString("[")
	for _, s := range g.stages {
		text := "\n  { " + s.op + ": " + strings.ReplaceAll(s.body, "\n", "\n  ") + " },"
		if s.off { // the text cannot have a stage that is off
			text = strings.ReplaceAll(text, "\n", "\n  // ")
		}
		b.WriteString(text)
	}
	b.WriteString("\n]")
	a.editText("Pipeline of "+p.coll, "Stages that are off are comments. The app removes comments when you accept.", b.String(), p, func(text string) (tea.Cmd, string) {
		stages, err := mdb.EvalPipeline(text)
		if err != nil {
			return nil, err.Error()
		}
		g.stages = nil
		for _, s := range stages {
			e := s.(bson.D)[0]
			g.stages = append(g.stages, stage{op: e.Key, body: mdb.Format(e.Value)})
		}
		g.cursor = max(len(g.stages)-1, 0)
		return p.preview(a), ""
	})
}

func (p *collPane) stageOptions(a *App) {
	g := &p.agg
	text := g.optText
	if text == "" {
		text = "{\n  // collation: { locale: \"en\" },\n  // hint: { field: 1 },\n  // maxTimeMS: 60000\n}"
	}
	a.editText("Options of the pipeline", "collation, hint and maxTimeMS", text, p, func(text string) (tea.Cmd, string) {
		d, why := document(text)
		if why != "" {
			return nil, why
		}
		var q mdb.Query
		for _, e := range d {
			sub, isDoc := e.Value.(bson.D)
			n, isInt := e.Value.(int32)
			switch {
			case e.Key == "collation" && isDoc:
				q.Collation = sub
			case e.Key == "hint" && isDoc:
				q.Hint = sub
			case e.Key == "maxTimeMS" && isInt && n >= 0:
				q.MaxTimeMS = int64(n)
			default:
				return nil, "The option " + e.Key + " is not known, or its value is not valid"
			}
		}
		if g.options, g.optText = q, ""; len(d) > 0 {
			g.optText = mdb.Line(d)
		}
		return p.preview(a), ""
	})
}

// askView makes a view from the pipeline.
func (p *collPane) askView(a *App, stages bson.A) {
	if mdb.Writes(stages) {
		a.note("A view cannot have $out or $merge")
		return
	}
	a.askText("Make a view", "Name of the new view in "+p.database+":", "", func(name string) tea.Cmd {
		if name == "" {
			return nil
		}
		options := bson.D{{Key: "viewOn", Value: p.coll}, {Key: "pipeline", Value: stages}}
		if len(p.agg.options.Collation) > 0 {
			options = append(options, bson.E{Key: "collation", Value: p.agg.options.Collation})
		}
		c, cmd := p.client(a)
		if c == nil {
			return cmd
		}
		return a.manage(p.conn, func(ctx context.Context) (string, error) {
			return "Made the view " + name, c.CreateCollection(ctx, p.database, name, options)
		})
	})
}
