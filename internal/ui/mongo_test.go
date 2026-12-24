package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/mdb"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

const mongoURI = "mongodb://127.0.0.1:57017/"

// mongoApp opens the app with an empty database on the server of compose.yaml,
// and runs the setup in it.
func mongoApp(t *testing.T, database, setup string, more ...string) *App {
	t.Helper()
	if os.Getenv("DBTERM_TEST_DOCKER") != "1" {
		t.Skip("DBTERM_TEST_DOCKER is not 1")
	}
	cfg := db.Config{Driver: "mongodb", URI: mongoURI + database + "?authSource=admin", User: "dbterm"}
	admin, err := mdb.Open(t.Context(), cfg, "te st:/?#@%&=;")
	if err != nil {
		t.Fatal(err)
	}
	drop := func() { admin.DropDatabase(context.Background(), database) }
	drop()
	ss, err := mdb.Split(setup)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.RunAll(t.Context(), ss, 5, func(int, db.Result) {}); err != nil {
		t.Fatal(err)
	}
	admin.Close()

	root := t.TempDir()
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), "default = \"m\"\n[[connection]]\nname = \"m\"\ndriver = \"mongodb\"\nuri = \""+cfg.URI+"\"\nuser = \"dbterm\"\n"+strings.Join(more, "\n"))
	a := New(load(t, root), "", "", workspace.OpenStore(t.TempDir()))
	a.Update(tea.WindowSizeMsg{Width: 130, Height: 40})
	a.passwords[db.SecretKey(cfg)] = "te st:/?#@%&=;"
	a.Auto = true
	settle(a, a.Init())
	t.Cleanup(func() {
		a.dialog = nil
		if send(a, "ctrl+q"); a.dialog != nil {
			send(a, "y")
		}
		// The context of the test is over now.
		c, err := mdb.Open(context.Background(), cfg, "te st:/?#@%&=;")
		if err == nil {
			c.DropDatabase(context.Background(), database)
			c.Close()
		}
	})
	return a
}

// goColl opens a collection from the tree.
func goColl(t *testing.T, a *App, name string) *collPane {
	t.Helper()
	s := &a.view().schema
	for i, n := range s.rows() {
		if n.table != nil && n.table.Name == name && n.table.Schema == a.view().mg.Home() {
			s.cursor = i
			send(a, "alt+1", "enter", "t") // the documents, and then the tab with all parts
			p, _ := a.pane().(*collPane)
			if p == nil || p.coll != name {
				t.Fatal("the collection did not open", a.msg)
			}
			return p
		}
	}
	t.Fatalf("no collection %s in the tree\n%s", name, screen(a))
	return nil
}

// fillEditor puts the text in the open editor and accepts it.
func fillEditor(t *testing.T, a *App, text string) {
	t.Helper()
	if a.dialog != nil && (a.dialog.doc != nil || a.dialog.sheet != nil) {
		send(a, "ctrl+t")
	}
	if a.dialog == nil || a.dialog.edit == nil {
		t.Fatalf("no editor\n%s", screen(a))
	}
	a.dialog.edit.tab.set(snapshot{text, len(text)})
	send(a, "ctrl+s")
}

func typeKeys(a *App, text string) {
	for _, r := range text {
		k := string(r)
		if k == " " {
			k = "space"
		}
		send(a, k)
	}
}

func ids(p *collPane) string {
	var out []string
	for _, d := range p.docs.docs {
		out = append(out, mdb.Text(mdb.Get(d, "_id")))
	}
	return strings.Join(out, " ")
}

func TestMongoDocuments(t *testing.T) {
	a := mongoApp(t, "ui_docs", `db.orders.insertMany(Array.from({ length: 45 }, (_, i) => ({ _id: i, status: i % 3 ? "paid" : "open", total: i * 1.5, items: [{ sku: "s" + i }], address: { city: "Pune" } })))`)
	shows(t, a, "ui_docs", "orders  45", "m (mongodb)")
	p := goColl(t, a, "orders")
	shows(t, a, "Documents", "Aggregations", "Validation", "1–20 of 45  List", "_id: 0", `status: "open"`, "items: Array (1)", "Filter")

	send(a, "]", "]")
	shows(t, a, "41–45 of 45")
	send(a, "]")
	shows(t, a, "last page")
	send(a, "[", "/")
	typeKeys(a, `{ status: "open", total: { $gt: 3 } }`)
	send(a, "enter")
	shows(t, a, "1–14 of 14")
	send(a, "f4")
	shows(t, a, "Project", "Collation", "Max time")
	p.inputs[qSort].setText("{ _id: -1 }")
	p.inputs[qLimit].setText("3")
	send(a, "enter")
	if ids(p) != "42 39 36" {
		t.Error(ids(p))
	}
	shows(t, a, "1–3 of 3")
	p.inputs[qSkip].setText("x")
	send(a, "enter")
	shows(t, a, "Skip: give a number")
	p.inputs[qSkip].setText("")
	p.inputs[qLimit].setText("")
	send(a, "f4")
	p.inputs[qFilter].setText("{ status: }")
	send(a, "enter")
	shows(t, a, "Filter: Line 1")
	p.inputs[qFilter].setText("{ _id: { $in: [1, 2] } }")
	p.inputs[qSort].setText("")
	send(a, "enter", "esc")

	// The three forms.
	send(a, "v")
	shows(t, a, "JSON", `"status": "paid"`)
	send(a, "v")
	shows(t, a, "Table", "│ address", `{ city: "Pune" }`)
	send(a, "v")

	// Open a field, and edit the value in it.
	send(a, "home", "down", "down", "down", "right", "down", "right", "down")
	shows(t, a, `sku: "s1"`)
	if _, path, _ := p.docs.at(); strings.Join(path, ".") != "items.0.sku" {
		t.Fatal(path)
	}
	send(a, "enter")
	shows(t, a, "Edit document", "Field", "sku")
	if f := a.dialog.doc; f.rows[f.at].name != "sku" || f.col != cellValue {
		t.Fatal(f.rows[f.at], f.col)
	}
	send(a, "ctrl+a")
	typeKeys(a, "new")
	send(a, "ctrl+s")
	shows(t, a, "Changed 1 document", `sku: "new"`)
	send(a, "f")
	if got := p.inputs[qFilter].Text(); got != `{ _id: { $in: [1, 2] }, "items.sku": "new" }` {
		t.Error(got)
	}
	send(a, "enter")
	if ids(p) != "1" {
		t.Error(ids(p))
	}

	// Edit, clone, add and delete.
	send(a, "esc", "e")
	shows(t, a, "Edit document", "_id: 1")
	fillEditor(t, a, `{ _id: 2, x: 1 }`)
	if a.dialog != nil && a.dialog.edit != nil {
		send(a, "esc")
	}
	shows(t, a, "_id of a document cannot change")
	send(a, "e")
	fillEditor(t, a, `{ _id: 1, items: [{ sku: "new" }], n: Long("5"), when: new Date(0) }`)
	shows(t, a, "Changed 1 document", "n: 5", "when: 1970-01-01")
	send(a, "c")
	fillEditor(t, a, `[{ _id: "c1", items: [{ sku: "new" }] }, { _id: "c2" }]`)
	shows(t, a, "Added 2 documents")
	p.inputs[qFilter].setText(`{ _id: /^c/ }`)
	send(a, "/", "enter", "esc", "home", "d")
	shows(t, a, "Delete this document", `_id: "c1"`)
	send(a, "n")
	send(a, "d", "y")
	shows(t, a, "Deleted 1 document")
	if ids(p) != "c2" {
		t.Error(ids(p))
	}

	// A change of a different program is not lost.
	send(a, "e")
	mg := a.conns["m"].mg
	mg.UpdateMany(t.Context(), "ui_docs", "orders", bson.D{{Key: "_id", Value: "c2"}}, bson.D{{Key: "$set", Value: bson.D{{Key: "other", Value: true}}}}, mdb.Query{})
	fillEditor(t, a, `{ _id: "c2", mine: true }`)
	shows(t, a, "Nothing is written", "other: true")

	// Changes of all documents of the filter.
	p.inputs[qFilter].setText(`{ status: "open" }`)
	send(a, "/", "enter", "esc", "U")
	fillEditor(t, a, "{ a: 1 }")
	shows(t, a, "needs an operator")
	fillEditor(t, a, `{ $set: { status: "closed" } }`)
	shows(t, a, "Change 15 documents", `status: "open"`)
	send(a, "y")
	shows(t, a, "Matched 15, changed 15", "No document matches")
	p.inputs[qFilter].setText(`{ status: "closed" }`)
	send(a, "/", "enter", "esc", "X")
	shows(t, a, "Delete 15 documents", "cannot undo")
	send(a, "y")
	shows(t, a, "Deleted 15 documents")

	p.inputs[qFilter].setText("")
	send(a, "/", "enter", "esc", "X")
	shows(t, a, "ALL documents")
	send(a, "esc", "p")
	shows(t, a, "Query plan", "Documents read", "full collection", "COLLSCAN")
	send(a, "esc", "/", "alt+h")
	shows(t, a, "Saved and recent", `status: "closed"`)
	send(a, "esc", "ctrl+s")
	shows(t, a, "nothing to save")
	p.inputs[qFilter].setText(`{ status: "paid" }`)
	send(a, "ctrl+s")
	typeKeys(a, "mine")
	send(a, "enter")
	send(a, "alt+h")
	shows(t, a, "★ mine")
	p.inputs[qFilter].setText("")
	send(a, "enter")
	shows(t, a, `status: "paid"`, "of 29")

	send(a, "esc", "x")
	shows(t, a, "The documents of the query")
	send(a, "enter", "down", "down", "enter", "enter", "enter")
	shows(t, a, "Exported 29 documents")
	data, err := os.ReadFile(filepath.Join(a.w.Root, "orders.csv"))
	if err != nil || !strings.HasPrefix(string(data), "_id,status,total,items,address.city\n") {
		t.Errorf("%.80s %v", data, err)
	}
	send(a, "I")
	typeKeys(a, "orders.csv")
	send(a, "enter")
	shows(t, a, "Start the import", "Column total", "number")
	send(a, "down", "enter")
	shows(t, a, "first error: no")
	send(a, "home", "enter")
	shows(t, a, "Added 0 documents, 29 failed", "duplicate key")
	send(a, "esc")
	hides(t, a, "Importing")
}

func TestMongoCompletion(t *testing.T) {
	a := mongoApp(t, "ui_comp", `db.orders.insertMany([{ _id: 1, status: "paid", customer: { name: "a" } }]); db["odd name"].insertOne({ z: 1 })`)
	offers := func(want ...string) {
		t.Helper()
		if a.comp == nil {
			t.Fatalf("no list for %q %s", want, a.msg)
		}
		var got []string
		for _, i := range a.comp.items {
			got = append(got, i.text)
		}
		all := " " + strings.Join(got, " ") + " "
		for _, w := range want {
			if !strings.Contains(all, " "+w+" ") {
				t.Errorf("no %q in %.300s", w, all)
			}
		}
	}
	setSQL(a, "db.or|")
	send(a, "ctrl+space")
	offers("orders")
	if a.comp.items[0].text != "orders" {
		t.Error(a.comp.items[0])
	}
	setSQL(a, "db.od|")
	send(a, "ctrl+space")
	offers(`getCollection("odd name")`)
	setSQL(a, "db.orders.fi|")
	send(a, "ctrl+space")
	offers("find", "findOne")
	setSQL(a, "db.orders.find({}).so|")
	send(a, "ctrl+space")
	offers("sort")
	setSQL(a, "db.orders.find({ st|")
	send(a, "ctrl+space")
	offers("status")
	setSQL(a, "db.orders.find({ customer|")
	send(a, "ctrl+space")
	offers("customer", `"customer.name"`)
	setSQL(a, "db.orders.find({ $g|")
	send(a, "ctrl+space")
	offers("$gt", "$gte")
	send(a, "esc")

	goColl(t, a, "orders")
	send(a, "/")
	typeKeys(a, "{ stat")
	offers("status")
	shows(t, a, "field")
	send(a, "tab")
	typeKeys(a, `: "paid" }`)
	send(a, "enter")
	shows(t, a, "1–1 of 1")
}

func TestMongoAggregations(t *testing.T) {
	a := mongoApp(t, "ui_agg", `db.orders.insertMany(Array.from({ length: 30 }, (_, i) => ({ _id: i, status: i % 3 ? "paid" : "open", total: i })))`)
	p := goColl(t, a, "orders")
	send(a, "2")
	shows(t, a, "No stages yet", "Preview of the collection")
	add := func(name, body string) {
		t.Helper()
		send(a, "alt+3", "a")
		typeKeys(a, name)
		send(a, "enter")
		shows(t, a, "Add stage")
		fillEditor(t, a, body)
	}
	add("$match", `{ status: "paid" }`)
	add("$group", `{ _id: "$status", n: { $sum: 1 } }`)
	shows(t, a, "Preview after stage 2  1 document", `_id: "paid"`, "n: 20", "[x] $match")
	send(a, "up", "space")
	shows(t, a, "[ ] $match", "Preview after stage 1  10 documents")
	send(a, "down")
	shows(t, a, "Preview after stage 2  2 documents")
	send(a, "K")
	if p.agg.stages[0].op != "$group" {
		t.Error("the stage did not move")
	}
	send(a, "J", "up", "space", "ctrl+r")
	shows(t, a, "Result  1 document")
	send(a, "t")
	shows(t, a, "Pipeline of orders")
	fillEditor(t, a, `[{ $match: { total: { $gte: 28 } } }, { $sort: { _id: -1 } }, { $set: { big: true } }]`)
	shows(t, a, "Preview after stage 3  2 documents", "big: true")
	send(a, "O")
	fillEditor(t, a, "{ foo: 1 }")
	shows(t, a, "foo is not known")
	fillEditor(t, a, "{ maxTimeMS: 5000 }")
	shows(t, a, "maxTimeMS: 5000")
	send(a, "s")
	typeKeys(a, "big ones")
	send(a, "enter", "w")
	typeKeys(a, "big_orders")
	send(a, "enter")
	shows(t, a, "Made the view big_orders")
	send(a, "p")
	shows(t, a, "Query plan")
	send(a, "esc", "g", "down", "enter")
	shows(t, a, "Node.js (copied)", "collection.aggregate(")
	send(a, "esc")

	add("$out", `"copy"`)
	shows(t, a, "It has no preview")
	if n, _ := a.conns["m"].mg.Estimate(t.Context(), "ui_agg", "copy"); n != 0 {
		t.Error("the preview wrote")
	}
	send(a, "ctrl+r")
	shows(t, a, "This pipeline writes")
	send(a, "y")
	shows(t, a, "wrote its result", "copy  2")
	send(a, "o")
	shows(t, a, "★ big ones")
	send(a, "enter")
	if len(p.agg.stages) != 3 {
		t.Error(p.agg.stages)
	}
	v := goColl(t, a, "big_orders")
	shows(t, a, "1–2 of 2")
	send(a, "a")
	shows(t, a, "A view is read-only")
	send(a, "4")
	if v.part != partDocs {
		t.Error("a view shows indexes")
	}
}

func TestMongoParts(t *testing.T) {
	a := mongoApp(t, "ui_parts", `db.a.insertMany(Array.from({ length: 30 }, (_, i) => ({ _id: i, status: i % 3 ? "paid" : "open", total: i, tags: ["x"], address: { city: "Pune" } })))`)
	p := goColl(t, a, "a")
	send(a, "3")
	shows(t, a, "read a sample")
	send(a, "f5")
	shows(t, a, "sample of 30 documents", "status string", "address object", "In 30 of 30 documents")
	send(a, "down", "tab", "down", "down", "down", "down", "f")
	if got := p.inputs[qFilter].Text(); got != `{ status: "paid" }` {
		t.Error(got)
	}
	send(a, "left", "end", "enter")
	shows(t, a, "city string")

	send(a, "4")
	shows(t, a, "Indexes  1", "_id_", "{ _id: 1 }")
	send(a, "d")
	shows(t, a, "needs the index of _id")
	send(a, "a")
	fillEditor(t, a, `{ key: { status: 1 }, sparse: true }`)
	shows(t, a, "Made the index", "status_1", "sparse")
	send(a, "down", "h")
	shows(t, a, "do not use status_1", "hidden")
	send(a, "enter")
	shows(t, a, "sparse: true")
	send(a, "esc", "d")
	shows(t, a, "Drop the index status_1")
	send(a, "y")
	shows(t, a, "Indexes  1")

	send(a, "5")
	shows(t, a, "no rules")
	send(a, "g")
	shows(t, a, "Rules of a", "$jsonSchema", "bsonType")
	send(a, "ctrl+s")
	shows(t, a, "Saved the rules", "strict", "refuses the write")
	send(a, "t")
	shows(t, a, "All documents pass")
	send(a, "esc", "e")
	fillEditor(t, a, `{ level: "moderate", action: "error", rules: { status: "paid" } }`)
	send(a, "t")
	shows(t, a, "10 documents fail")
	send(a, "esc", "d", "y")
	shows(t, a, "Removed the rules", "no rules")
}

func TestMongoShellRuns(t *testing.T) {
	a := mongoApp(t, "ui_shell", `db.a.insertMany([{ _id: 1, name: "Asha", deep: { x: [1, 2] } }, { _id: 2 }])`)
	setSQL(a, "const n = db.a.countDocuments()\nprint(\"n is\", n)\ndb.a.find()\n|")
	send(a, "f5")
	shows(t, a, "3/3  2 documents", `name: "Asha"`, "deep: Object 1 field")
	send(a, "alt+4", "[")
	shows(t, a, "2/3", "n is 2")
	send(a, "]", "v", "v")
	shows(t, a, "│ name", "Asha")
	send(a, "x")
	shows(t, a, "Export: 2 documents of the result")
	send(a, "esc")
	setSQL(a, "db.b.insertOne({ x: n })|")
	send(a, "ctrl+r")
	shows(t, a, "acknowledged", "insertedId", "b  1")
	setSQL(a, "foo.bar|")
	send(a, "ctrl+r")
	shows(t, a, "foo is not defined")
	setSQL(a, "use ui_shell2|")
	send(a, "ctrl+r")
	shows(t, a, "switched to db ui_shell2", "m (mongodb) → ui_shell2")

	setSQL(a, "// @conn other\ndb.a.find()|")
	send(a, "ctrl+r")
	shows(t, a, "The @conn comment is for other", "Run it on m?")
	send(a, "n")
	setSQL(a, "// @conn m\nwhile (true) {}|")
	_, cmd := a.Update(keyMsg("ctrl+r"))
	c := background(cmd)
	time.Sleep(200 * time.Millisecond)
	send(a, "alt+x")
	finish(t, a, c)
	shows(t, a, "Cancelled")

	send(a, "ctrl+s")
	typeKeys(a, "script")
	send(a, "enter")
	if a.tab().file.Path != filepath.Join(a.w.Root, "script.js") {
		t.Error(a.tab().file.Path)
	}
	shows(t, a, "script.js")
}

func TestMongoTree(t *testing.T) {
	a := mongoApp(t, "ui_tree", `db.a.insertOne({ _id: 1, x: { y: 1 } })`)
	node := func(name string) {
		t.Helper()
		s := &a.view().schema
		for i, n := range s.rows() {
			if strings.HasPrefix(n.text, name) {
				s.cursor = i
				a.focus = schemaID
				return
			}
		}
		t.Fatalf("no %s\n%s", name, screen(a))
	}
	node("a")
	send(a, "right")
	shows(t, a, "x.y int", "_id int pk")
	send(a, "i")
	shows(t, a, "Average size", "Fields of a sample")
	send(a, "esc")
	node("ui_tree")
	send(a, "i")
	shows(t, a, "Collections     1", "Index size")
	send(a, "esc", "n")
	shows(t, a, "Create a collection", "Database", "ui_tree", "normal")
	fillSheet(t, a, "Collection", "logs")
	pickRow(t, a, "Kind", "capped")
	send(a, "enter")
	shows(t, a, "needs a size in bytes")
	fillSheet(t, a, "Size", "4096")
	send(a, "enter")
	shows(t, a, "Made ui_tree.logs", "No documents")
	node("logs")
	send(a, "R")
	a.dialog.value = ""
	typeKeys(a, "log2")
	send(a, "enter")
	shows(t, a, "The new name is log2")
	node("log2")
	send(a, "D")
	typeKeys(a, "wrong")
	send(a, "enter")
	shows(t, a, "Nothing is deleted", "log2")
	send(a, "D")
	typeKeys(a, "log2")
	send(a, "enter")
	shows(t, a, "Dropped log2")
	if rows := a.view().schema.rows(); rows[len(rows)-1].text == "log2" {
		t.Error("log2 is still in the tree")
	}
	goColl(t, a, "a")
	send(a, "f9")
	shows(t, a, "Choose a connection")
	send(a, "esc")
	shows(t, a, "Not connected")
	send(a, "alt+4", "enter")
	shows(t, a, "1–1 of 1")
	node("ui_tree")
	send(a, "D")
	typeKeys(a, "ui_tree")
	send(a, "enter")
	shows(t, a, "Dropped ui_tree")
}

func TestMongoReadOnlyApp(t *testing.T) {
	a := mongoApp(t, "ui_read", `db.a.insertOne({ _id: 1 })`, "read_only = true")
	goColl(t, a, "a")
	for _, k := range []string{"e", "a", "d", "c", "U", "X", "I", "n", "N", "R", "D"} {
		send(a, k)
		if a.dialog != nil || !strings.Contains(a.msg, "read-only") {
			t.Errorf("%s: %q %v", k, a.msg, a.dialog)
			a.dialog = nil
		}
	}
	send(a, "alt+1", "D")
	shows(t, a, "read-only")
}

func TestMongoPerformance(t *testing.T) {
	a := mongoApp(t, "ui_perf", `db.a.insertOne({ _id: 1 })`)
	send(a, "alt+1")
	_, cmd := a.Update(keyMsg("P"))
	p := a.pane().(*perfPane)
	// The reads never end, so the test runs only some of them.
	for range 3 {
		done := make(chan tea.Msg, 1)
		run := cmd
		go func() {
			m := run()
			for {
				if b, ok := m.(tea.BatchMsg); ok {
					for _, c := range b {
						if c != nil {
							m = c()
						}
					}
					continue
				}
				break
			}
			done <- m
		}()
		_, cmd = a.Update(<-done)
	}
	if p.err != "" || len(p.rates["reads"]) == 0 {
		t.Fatalf("%+v", p.err)
	}
	shows(t, a, "Performance", "Active reads", "Network in", "Collection")
	p.ops = []mdb.Op{{ID: int32(5), Kind: "query", NS: "a.b", Millis: 7, Command: bson.D{{Key: "find", Value: "b"}}}}
	send(a, "alt+4", "enter")
	shows(t, a, "Operation 5", `find: "b"`)
	send(a, "esc", "K")
	shows(t, a, "Stop the operation 5?")
	send(a, "n")
	send(a, "alt+w")
	if a.pane() != nil {
		t.Error("the tab did not close")
	}
}

// The screen must keep its size in each part, also in a small window.
func TestMongoScreenSize(t *testing.T) {
	a := mongoApp(t, "ui_size", `db.orders.insertMany([{ _id: 1, name: "日本語 \x1b[31mred", long: "x".repeat(500), a: [1, [2, { b: 3 }]] }, { _id: 2, "\x1b[31m": 1 }]); db.runCommand({ collMod: "orders", validator: { name: { $ne: 5 } } })`)
	p := goColl(t, a, "orders")
	tabs := a.tabs
	for _, size := range [][2]int{{80, 20}, {100, 30}, {200, 60}, {81, 21}} { // below the editor
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		a.tabs, a.active = tabs[:1], 0
		for _, k := range []string{"alt+4", "v", "v", "v", "/", "x", "esc", "alt+3", "alt+4"} {
			send(a, k)
			lines := strings.Split(screen(a), "\n")
			if len(lines) != size[1] {
				t.Fatalf("%v below the editor %s: %d lines", size, k, len(lines))
			}
			for _, line := range lines {
				if w := widths.StringWidth(line); w != size[0] {
					t.Fatalf("%v below the editor %s: width %d %q", size, k, w, line)
				}
			}
		}
	}
	a.tabs, a.active = tabs, len(tabs)-1
	p.agg.stages = []stage{{op: "$match", body: "{ }"}, {op: "$sort", body: "{ _id: 1 }", off: true}}
	for _, size := range [][2]int{{80, 20}, {100, 30}, {200, 60}, {81, 21}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for part := range partCount {
			for _, k := range []string{"alt+4", "alt+3"} {
				a.dialog = nil
				p.part = part
				settle(a, p.load(a))
				if part == partSchema {
					settle(a, p.find(a))
				}
				send(a, k)
				for _, more := range []string{"", "f4", "v", "f3"} {
					if more != "" {
						send(a, more)
					}
					lines := strings.Split(screen(a), "\n")
					if len(lines) != size[1] {
						t.Fatalf("%v part %d %s %s: %d lines", size, part, k, more, len(lines))
					}
					for _, line := range lines {
						if w := widths.StringWidth(line); w != size[0] {
							t.Fatalf("%v part %d %s %s: width %d %q", size, part, k, more, w, line)
						}
					}
					if strings.Contains(a.View().Content, "\x1b[31m") {
						t.Fatal("a code from a document reaches the terminal")
					}
				}
			}
		}
	}
}

func TestMongoForm(t *testing.T) {
	a := start(t, load(t, t.TempDir()), "", "")
	send(a, "ctrl+t", "a")
	f := a.dialog.form
	for f.values[fDriver] != "mongodb" {
		f.at = fDriver
		send(a, "right")
	}
	if f.values[fTLS] != "default" {
		t.Error(f.values[fTLS])
	}
	shows(t, a, "Address", "SSH server", "Certificate")
	f.at = fAddress
	a.Update(tea.PasteMsg{Content: "mongodb+srv://app:se%40cret@cluster0.x.mongodb.net/shop?retryWrites=true&authSource=admin&tls=true"})
	if strings.Contains(screen(a), "cret") || f.values[fUser] != "app" || f.values[fPassword] != "se@cret" || f.values[fAddress] != "mongodb+srv://cluster0.x.mongodb.net/?retryWrites=true" ||
		f.values[fDatabase] != "shop" || f.values[fUserDB] != "admin" || f.values[fTLS] != "require" {
		t.Errorf("%q", f.values)
	}
	c, ok := f.connection()
	if !ok || c.URI != "mongodb+srv://cluster0.x.mongodb.net/shop?authSource=admin&retryWrites=true&tls=true" || c.User != "app" {
		t.Errorf("%+v %s", c, f.note)
	}
	// The same with single keys.
	f.values[fAddress], f.values[fUser], f.values[fPassword] = "", "", ""
	f.at = fAddress
	typeKeys(a, "mongodb://bob:pw@host1:27017")
	if f.values[fAddress] != "mongodb://host1:27017" || f.values[fUser] != "bob" || f.values[fPassword] != "pw" {
		t.Errorf("%q", f.values)
	}
	for at, bad := range map[field]string{fSSH: "host", fProxy: "socks5://a:b@h:1", fAddress: "mongodb://h/?tlsCertificateKeyFilePassword=x"} {
		old := f.values[at]
		f.values[at] = bad
		if _, ok := f.connection(); ok {
			t.Errorf("%s is accepted", bad)
		}
		f.values[at] = old
	}
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	f.at = fReadOnly
	shows(t, a, "Read-only", "Save")
}

func TestScriptFiles(t *testing.T) {
	if got := dialectOf(workspace.Connection{Driver: "mongodb"}); got != sqltext.Mongo {
		t.Error(got)
	}
	root := t.TempDir()
	for _, name := range []string{"a.sql", "b.js", "app/package.json", "app/index.js", "app/seed.mongodb.js", "x.txt", "page.js"} {
		write(t, filepath.Join(root, filepath.FromSlash(name)), map[bool]string{true: "import x from 'y'", false: "db.a.find()"}[name == "page.js"])
	}
	files, err := load(t, root).SQLFiles()
	if err != nil || strings.Join(files, " ") != "a.sql app/seed.mongodb.js b.js" {
		t.Error(files, err)
	}
	for c, want := range map[string]bool{"sqlite": false, "mongodb": true} {
		if (wrongFile(workspace.Connection{Driver: c}, "x.js") == "") != want || (wrongFile(workspace.Connection{Driver: c}, "x.sql") == "") == want {
			t.Error(c)
		}
	}
}

func mouseOn(t *testing.T, a *App, text string, dx int) {
	t.Helper()
	for y, line := range strings.Split(screen(a), "\n") {
		if i := strings.Index(line, text); i >= 0 {
			clickAt(a, widths.StringWidth(line[:i])+dx, y)
			return
		}
	}
	t.Fatalf("no %q on the screen\n%s", text, screen(a))
}

func TestMongoMouse(t *testing.T) {
	a := mongoApp(t, "ui_mouse", `db.a.insertMany([{ _id: 1, x: { y: 1 } }, { _id: 2 }]); db.b.insertOne({ _id: 9 })`)
	mouseOn(t, a, "a  2", 0)
	p := a.inlineColl()
	if p == nil {
		t.Fatal(screen(a))
	}
	shows(t, a, "ui_mouse.a", "+ Add document")
	mouseOn(t, a, " More… ", 2)
	p, _ = a.pane().(*collPane)
	if p == nil {
		t.Fatal(screen(a))
	}
	mouseOn(t, a, "▸ x: Object", 0)
	shows(t, a, "▾ x: Object", "y: 1")
	mouseOn(t, a, `{ field: "value" }`, 1)
	if a.focus != editorID {
		t.Error("a click does not go to the filter")
	}
	typeKeys(a, "{ _id: 2 }")
	mouseOn(t, a, " Find ", 2)
	shows(t, a, "1–1 of 1")
	mouseOn(t, a, " Aggregations ", 3)
	if p.part != partStages {
		t.Fatal(p.part)
	}
	p.agg.stages = []stage{{op: "$match", body: "{}"}, {op: "$limit", body: "1"}}
	mouseOn(t, a, "[x] $limit", 1)
	if !p.agg.stages[1].off || p.agg.cursor != 1 {
		t.Error("a click does not switch the stage off")
	}
	mouseOn(t, a, " Indexes ", 3)
	shows(t, a, "_id_")
}

func TestMongoTabs(t *testing.T) {
	a := mongoApp(t, "ui_tabs", `db.a.insertOne({ _id: 1, bad: 1 }); db.b.insertOne({ _id: 9 })`)
	p := goColl(t, a, "a")
	goColl(t, a, "b")
	if goColl(t, a, "a") != p || len(a.tabs) != 3 {
		t.Error("the collection has two tabs")
	}
	// A run in the shell changes the data of a tab that is not visible.
	a.active = 0
	setSQL(a, "db.a.insertOne({ _id: 2 })|")
	send(a, "ctrl+r")
	if len(p.docs.docs) != 1 {
		t.Fatal("the hidden tab loaded")
	}
	goColl(t, a, "a")
	shows(t, a, "1–2 of 2")

	// Text that is not UTF-8 would not stay the same.
	mg := a.conns["m"].mg
	if _, err := mg.Insert(t.Context(), "ui_tabs", "a", []bson.D{{{Key: "_id", Value: 0}, {Key: "s", Value: "a\xffb"}}}, true); err != nil {
		t.Fatal(err)
	}
	send(a, "f5", "alt+4", "ctrl+end", "e")
	if a.dialog != nil || !strings.Contains(a.msg, "UTF-8") {
		t.Errorf("%q", a.msg)
		a.dialog = nil
	}

	// A new name of the connection moves its tabs.
	send(a, "ctrl+t", "e")
	a.dialog.form.values[fName] = "m2"
	send(a, "enter")
	if p.conn != "m2" || a.current() != "m2" {
		t.Error(p.conn, a.current())
	}
	shows(t, a, "1–3 of 3")

	// A pick of the same connection changes nothing.
	n := len(a.tabs)
	send(a, "ctrl+t", "enter")
	if len(a.tabs) != n || a.pane() != pane(p) || a.current() != "m2" {
		t.Error(len(a.tabs), a.current())
	}
	send(a, "ctrl+t", "d", "y")
	for _, x := range a.tabs {
		if x.pane != nil {
			t.Error("a tab of the deleted connection stays")
		}
	}
}
