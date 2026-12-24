package ui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/mdb"
)

func sheetAt(t *testing.T, a *App, name string) *sheetRow {
	t.Helper()
	if a.dialog == nil || a.dialog.sheet == nil {
		t.Fatalf("no form\n%s", screen(a))
	}
	rows := a.dialog.sheet.rows()
	i := slices.IndexFunc(rows, func(r *sheetRow) bool { return strings.TrimSpace(r.name) == name })
	if i < 0 {
		t.Fatalf("no row %s\n%s", name, screen(a))
	}
	a.dialog.sheet.at = rows[i]
	return rows[i]
}

func fillSheet(t *testing.T, a *App, name, text string) {
	t.Helper()
	sheetAt(t, a, name)
	send(a, "ctrl+a")
	typeKeys(a, text)
	a.comp = nil
}

func pickRow(t *testing.T, a *App, name, choice string) {
	t.Helper()
	r := sheetAt(t, a, name)
	for r.text() != choice {
		send(a, "right")
	}
}

func TestCollectionForm(t *testing.T) {
	a := mongoApp(t, "ui_form", `db.src.insertOne({ _id: 1, status: "paid" })`)
	open := func() {
		t.Helper()
		a.dialog = nil
		a.askNewCollection("m", "ui_form")
	}
	options := func(name string) string {
		t.Helper()
		all, err := a.conns["m"].mg.Collections(t.Context(), "ui_form")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range all {
			if c.Name == name {
				return c.Type + " " + mdb.Line(c.Options)
			}
		}
		return "none"
	}
	for _, c := range []struct {
		name  string
		steps func()
		want  string
	}{
		{"plain", func() {}, "collection {}"},
		{"sensors", func() {
			pickRow(t, a, "Kind", "time series")
			fillSheet(t, a, "Time field", "at")
			fillSheet(t, a, "Meta field", "sensor")
			pickRow(t, a, "Granularity", "minutes")
			fillSheet(t, a, "Delete after", "3600")
		}, `timeseries { expireAfterSeconds: Long("3600"), timeseries: { timeField: "at", metaField: "sensor", granularity: "minutes"`},
		{"log", func() {
			pickRow(t, a, "Kind", "capped")
			fillSheet(t, a, "Size", "1048576")
			fillSheet(t, a, "Max documents", "10")
		}, `collection { capped: true, size: 1048576, max: 10 }`},
		{"cluster", func() { pickRow(t, a, "Kind", "clustered") }, "collection { clusteredIndex: "},
		{"paid", func() {
			pickRow(t, a, "Kind", "view")
			fillSheet(t, a, "From collection", "src")
			fillSheet(t, a, "Pipeline", `[{ $match: { status: "paid" } }]`)
		}, `view { viewOn: "src", pipeline: [{ $match: { status: "paid" } }] }`},
		{"text", func() {
			sheetAt(t, a, "Own collation")
			send(a, "space")
			fillSheet(t, a, "Locale", "de")
			pickRow(t, a, "Strength", "2")
		}, `collection { collation: { locale: "de", caseLevel: false`},
	} {
		open()
		fillSheet(t, a, "Collection", c.name)
		c.steps()
		send(a, "enter")
		if a.dialog != nil {
			t.Fatalf("%s: %s", c.name, a.dialog.sheet.note)
		}
		if p, ok := a.pane().(*collPane); !ok || p.coll != c.name {
			t.Errorf("%s does not open", c.name)
		}
		if got := options(c.name); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	open()
	for name, bad := range map[string]string{"Database": "a.b", "Collection": "a$b"} {
		old := sheetAt(t, a, name).text()
		fillSheet(t, a, name, bad)
		if send(a, "enter"); a.dialog == nil {
			t.Fatalf("%s is accepted", bad)
		}
		sheetAt(t, a, name).in.setText(old)
	}
	// A form with values asks before it closes.
	send(a, "esc")
	shows(t, a, "Close without a save?")
	send(a, "n")
	if a.dialog == nil || a.dialog.sheet == nil {
		t.Fatal("the form is gone")
	}
	send(a, "esc", "y")
	if a.dialog != nil {
		t.Error("the form stays")
	}
}

func TestIndexForm(t *testing.T) {
	a := mongoApp(t, "ui_ixform", `db.a.insertOne({ _id: 1, status: "paid", at: new Date() })`)
	p := goColl(t, a, "a")
	send(a, "4", "a")
	shows(t, a, "Create an index on a", "Field 1", "Unique", "TTL")
	send(a, "enter")
	shows(t, a, "Give the name of a field")
	typeKeys(a, "stat")
	if a.comp == nil || a.comp.items[0].text != "status" {
		t.Error("no list of the fields")
	}
	send(a, "tab")
	fillSheet(t, a, "Field 2", "at")
	rows := a.dialog.sheet.rows()
	a.dialog.sheet.at = rows[3]
	send(a, "right")
	sheetAt(t, a, "Unique")
	send(a, "space")
	sheetAt(t, a, "Partial")
	send(a, "space")
	fillSheet(t, a, "Filter", `{ status: "open" }`)
	send(a, "enter")
	shows(t, a, "Made the index", "status_1_at_-1", "unique, parti")
	send(a, "a")
	fillSheet(t, a, "Field 1", "at")
	sheetAt(t, a, "TTL")
	send(a, "space")
	fillSheet(t, a, "Seconds", "60")
	send(a, "ctrl+t")
	shows(t, a, "key: { at: 1 }", `expireAfterSeconds: Long("60")`)
	send(a, "ctrl+s")
	shows(t, a, "TTL 60 s")
	if len(p.indexes) != 3 {
		t.Error(p.indexes)
	}
}

func TestDocumentForm(t *testing.T) {
	a := mongoApp(t, "ui_docform", `db.a.insertOne({ _id: 1, name: "Meera", n: Long("5"), price: Decimal128("9.90"), tags: ["x", "y"], address: { city: "Pune" }, bin: BinData(0, "AP8="), none: null })`)
	p := goColl(t, a, "a")
	stored := func() string {
		t.Helper()
		var out []string
		docs, err := a.conns["m"].mg.Find(t.Context(), "ui_docform", "a", mdb.Query{Sort: bson.D{{Key: "_id", Value: 1}}, Project: bson.D{}}, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range docs {
			out = append(out, mdb.Line(d))
		}
		return strings.Join(out, "\n")
	}
	send(a, "e")
	shows(t, a, "Edit document", "Field", "Type", "Value", "Meera", "decimal", "9.90", `BinData(0, "AP8=")`, "null")
	f := a.dialog.doc
	row := func(name string) {
		t.Helper()
		i := slices.IndexFunc(f.rows, func(r docRow) bool { return r.name == name })
		if i < 0 {
			t.Fatal(name, f.rows)
		}
		f.focus(i, cellValue)
	}
	row("name")
	send(a, "ctrl+a")
	typeKeys(a, "Ravi")
	row("n")
	send(a, "ctrl+a")
	typeKeys(a, "x")
	send(a, "ctrl+s")
	shows(t, a, "Give a whole number")
	send(a, "ctrl+a")
	typeKeys(a, "7")
	row("1") // the second tag
	send(a, "ctrl+n")
	typeKeys(a, "z")
	row("address")
	send(a, "ctrl+o")
	typeKeys(a, "zip")
	send(a, "tab", "right", "tab") // int
	send(a, "ctrl+a")
	typeKeys(a, "411001")
	row("none")
	send(a, "ctrl+d")
	row("price")
	send(a, "shift+tab", "enter")
	shows(t, a, "Type of price", "objectId")
	send(a, "esc")
	if a.dialog == nil || a.dialog.doc != f {
		t.Fatal("esc in the list of types closes the form")
	}
	send(a, "ctrl+s")
	want := `{ _id: 1, name: "Ravi", n: Long("7"), price: Decimal128("9.90"), tags: ["x", "y", "z"], address: { city: "Pune", zip: 411001 }, bin: BinData(0, "AP8=") }`
	if got := stored(); got != want {
		t.Fatalf("%s\nwant %s\n%s", got, want, screen(a))
	}

	// A new document: type the fields one after the other.
	send(a, "a")
	f = a.dialog.doc
	if f.rows[0].name != "_id" || f.rows[0].kind != "objectId" || f.at != 1 || f.col != cellName {
		t.Fatal(f.rows, f.at, f.col)
	}
	f.rows[0].kind, f.rows[0].text = "int", "2"
	typeKeys(a, "title")
	send(a, "tab", "tab")
	typeKeys(a, "a b")
	send(a, "tab") // the last value makes the next field
	typeKeys(a, "ok")
	send(a, "tab", "enter")
	a.dialog.cursor = slices.Index(docKinds, "bool")
	send(a, "enter")
	send(a, "ctrl+a")
	typeKeys(a, "true")
	send(a, "tab")
	typeKeys(a, "sizes")
	send(a, "tab", "enter")
	a.dialog.cursor = slices.Index(docKinds, "array")
	send(a, "enter", "tab", "tab")
	typeKeys(a, "S")
	send(a, "ctrl+n")
	typeKeys(a, "M")
	send(a, "ctrl+t")
	shows(t, a, `sizes: ["S", "M"]`)
	send(a, "ctrl+t")
	shows(t, a, "sizes", "array")
	send(a, "ctrl+s")
	if got := stored(); got != want+"\n"+`{ _id: 2, title: "a b", ok: true, sizes: ["S", "M"] }` {
		t.Fatal(got, screen(a))
	}

	// Two fields with one name, and a field without a name.
	send(a, "a")
	f = a.dialog.doc
	typeKeys(a, "x")
	send(a, "tab", "tab", "tab")
	typeKeys(a, "x")
	send(a, "ctrl+s")
	shows(t, a, "The field x is there two times")
	send(a, "ctrl+d", "ctrl+n", "tab", "tab")
	typeKeys(a, "value")
	send(a, "ctrl+s")
	shows(t, a, "Give a name for the field")
	send(a, "esc", "y")

	// The _id stays, and the mouse works.
	p.docs.cursor = 0
	send(a, "e")
	a.dialog.doc.focus(0, cellValue)
	send(a, "ctrl+d")
	shows(t, a, "_id of a document cannot change")
	mouseOn(t, a, "Ravi", 1)
	if f := a.dialog.doc; f.rows[f.at].name != "name" || f.col != cellValue {
		t.Error("a click does not go to the value")
	}
	mouseOn(t, a, "Add field", 1)
	if n := len(a.dialog.doc.rows); n != 13 {
		t.Error(n, "rows")
	}
	a.Update(tea.PasteMsg{Content: "pasted\nname"})
	shows(t, a, "pasted name")
	send(a, "esc", "y")
}

// The form and the documents must agree for all types.
func TestDocFormExact(t *testing.T) {
	d, err := mdb.EvalDoc(`{ _id: ObjectId("66f0a1b2c3d4e5f60718293a"), "": 1, "a.b": 1.5, d: Double(5), z: Double(-0), nan: NaN, l: Long("9007199254740993"), dec: Decimal128("1E+3"),
		at: ISODate("2026-01-05T10:00:00.123Z"), far: new Date(Long("9000000000000000")), re: /a/i, ts: Timestamp({ t: 1, i: 2 }), u: UUID("00112233-4455-6677-8899-aabbccddeeff"),
		s: " spaces ", e: "", n: null, o: {}, l2: [], deep: [[1, { a: [null, true] }], {}], min: MinKey(), sym: BSONSymbol("x"), nl: "a\nb" }`)
	if err != nil {
		t.Fatal(err)
	}
	rows, ok := docRows(d, 0, nil)
	if !ok {
		t.Fatal("too many rows")
	}
	// The form drops only the row without a name and a value, so give it one.
	f := &docForm{rows: rows}
	if _, _, why := f.build(); why != "Give a name for the field" {
		t.Error(why)
	}
	f.rows[1].name = "one"
	d[1].Key = "one"
	got, _, why := f.build()
	if why != "" || !sameValue(got, d) {
		t.Errorf("%s\n%s\n%s", why, mdb.Format(got), mdb.Format(d))
	}
	for i := range f.rows { // the cursor on each cell changes nothing
		for col := range cellCount {
			f.focus(i, col)
		}
	}
	if got, _, _ := f.build(); !sameValue(got, d) || f.changed {
		t.Error("the cursor changes the document\n", mdb.Format(got))
	}
}

func TestFormSizes(t *testing.T) {
	a := mongoApp(t, "ui_formsize", `db.a.insertOne(Object.fromEntries(Array.from({ length: 40 }, (_, i) => ["field" + i + "日本", i % 3 ? "x".repeat(i * 9) : { a: { b: [1, 2] } }])))`)
	p := goColl(t, a, "a")
	forms := map[string]func(){
		"collection": func() { a.askNewCollection("m", "") },
		"index":      func() { p.askIndex(a) },
		"document":   func() { send(a, "alt+4", "home", "e") },
	}
	for name, open := range forms {
		for _, size := range [][2]int{{80, 20}, {130, 40}, {81, 21}} {
			a.dialog = nil
			a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			open()
			if a.dialog == nil {
				t.Fatal(name, "no form")
			}
			for _, k := range []string{"", "tab", "right", "down", "down", "down", "up", "tab", "x", "pgdown", "ctrl+n"} {
				if k != "" {
					send(a, k)
				}
				lines := strings.Split(screen(a), "\n")
				if len(lines) != size[1] {
					t.Fatalf("%s %v %s: %d lines", name, size, k, len(lines))
				}
				for _, line := range lines {
					if w := widths.StringWidth(line); w != size[0] {
						t.Fatalf("%s %v %s: width %d %q", name, size, k, w, line)
					}
				}
			}
			if d := a.dialog; d.sheet != nil && !strings.Contains(screen(a), "Cancel") {
				t.Error("the buttons are not visible")
			}
		}
	}
	a.dialog = nil
}
