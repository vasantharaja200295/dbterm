package mdb

import (
	"bytes"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
)

func doc(t *testing.T, src string) bson.D {
	t.Helper()
	d, err := EvalDoc(src)
	if err != nil {
		t.Fatal(src, err)
	}
	return d
}

func TestDocuments(t *testing.T) {
	c, ctx, name := open(t, "mdb_docs"), t.Context(), "mdb_docs"
	last(t, c, `db.a.insertMany(Array.from({ length: 45 }, (_, i) => ({ _id: i, n: i % 3, name: "n" + i })))`)
	q := Query{Filter: doc(t, "{ n: 1 }"), Sort: doc(t, "{ _id: -1 }"), Skip: 1, Limit: 12}
	page, err := c.Find(ctx, name, "a", q, 10, 10)
	if err != nil || len(page) != 2 || page[1][0].Value != int32(7) {
		t.Errorf("find: %v %v", page, err)
	}
	if page, err := c.Find(ctx, name, "a", q, 20, 10); err != nil || len(page) != 0 {
		t.Errorf("after the limit: %v %v", page, err)
	}
	if n, err := c.Count(ctx, name, "a", q); n != 12 || err != nil {
		t.Error(n, err)
	}
	if n, err := c.Count(ctx, name, "a", Query{}); n != 45 || err != nil {
		t.Error(n, err)
	}

	old := bson.D{{"_id", "k"}, {"b", int32(1)}, {"$weird", 2.0}, {"a.b", int64(3)}}
	if n, err := c.Insert(ctx, name, "a", []bson.D{old}, true); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	now := append(bson.D{{"_id", "k"}, {"c", nil}}, old[1:]...)
	if err := c.Replace(ctx, name, "a", old, now); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Document(ctx, name, "a", "k"); err != nil || !reflect.DeepEqual(got, now) {
		t.Errorf("%v %v", got, err)
	}
	if err := c.Replace(ctx, name, "a", old, now); !errors.Is(err, ErrConflict) {
		t.Errorf("a changed document is replaced: %v", err)
	}
	if err := c.Delete(ctx, name, "a", old); !errors.Is(err, ErrConflict) {
		t.Errorf("a changed document is deleted: %v", err)
	}
	if err := c.Replace(ctx, name, "a", now, bson.D{{"_id", "z"}}); err == nil {
		t.Error("the _id changed")
	}
	if err := c.Delete(ctx, name, "a", now); err != nil {
		t.Error(err)
	}
	secret := bson.D{{"_id", "s"}, {"x", bson.D{{"card", bson.Binary{Subtype: 6, Data: []byte{1, 2}}}}}, {"b", int32(1)}}
	c.Insert(ctx, name, "a", []bson.D{secret}, true)
	if err := c.Replace(ctx, name, "a", secret, bson.D{{"_id", "s"}, {"b", int32(1)}}); err == nil || !strings.Contains(err.Error(), "encrypted") {
		t.Errorf("an encrypted value is lost: %v", err)
	}
	if err := c.Replace(ctx, name, "a", secret, append(secret[:2:2], bson.E{Key: "b", Value: int32(2)})); err != nil {
		t.Error(err)
	}

	// A collation of the collection must not hide a change.
	last(t, c, `db.createCollection("ci", { collation: { locale: "en", strength: 1 } }); db.ci.insertOne({ _id: 1, name: "ASHA" })`)
	if err := c.Replace(ctx, name, "ci", bson.D{{"_id", int32(1)}, {"name", "asha"}}, bson.D{{"_id", int32(1)}, {"name", "x"}}); !errors.Is(err, ErrConflict) {
		t.Errorf("collation: %v", err)
	}

	if m, n, err := c.UpdateMany(ctx, name, "a", doc(t, "{ n: 1 }"), doc(t, "{ $set: { z: 1 } }"), Query{}); m != 15 || n != 15 || err != nil {
		t.Error(m, n, err)
	}
	if _, _, err := c.UpdateMany(ctx, name, "a", bson.D{}, doc(t, "{ z: 1 }"), Query{}); err == nil {
		t.Error("an update without an operator")
	}
	if n, err := c.DeleteMany(ctx, name, "a", doc(t, "{ n: 1 }"), Query{}); n != 15 || err != nil {
		t.Error(n, err)
	}
	if n, err := c.Insert(ctx, name, "a", []bson.D{{{"_id", int32(0)}}, {{"_id", "new"}}}, false); n != 1 || err == nil {
		t.Errorf("unordered: %d %v", n, err)
	}
}

func TestIndexesAndRules(t *testing.T) {
	c, ctx, name := open(t, "mdb_index"), t.Context(), "mdb_index"
	last(t, c, `db.a.insertMany([{ _id: 1, email: "a@x", age: 5 }, { _id: 2, email: "b@x", age: "old" }])`)
	if err := c.CreateIndex(ctx, name, "a", doc(t, "{ email: 1, age: -1 }"), doc(t, "{ unique: true, partialFilterExpression: { age: { $gt: 1 } } }")); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateIndex(ctx, name, "a", doc(t, "{ at: 1 }"), doc(t, "{ name: 'ttl', expireAfterSeconds: 60 }")); err != nil {
		t.Fatal(err)
	}
	if err := c.HideIndex(ctx, name, "a", "ttl", true); err != nil {
		t.Error(err)
	}
	xs, err := c.Indexes(ctx, name, "a")
	if err != nil || len(xs) != 3 || xs[1].Name != "email_1_age_-1" || !xs[1].Unique || !xs[2].Hidden || xs[1].Size <= 0 || xs[1].Uses != 0 || !strings.HasPrefix(strings.Join(xs[2].Props, ","), "hidden,TTL 60 s") {
		t.Errorf("%+v %v", xs, err)
	}
	if err := c.DropIndex(ctx, name, "a", "ttl"); err != nil {
		t.Error(err)
	}
	if err := c.DropIndex(ctx, name, "a", "*"); err == nil {
		t.Error("* drops all indexes")
	}
	last(t, c, "db.a.find({ email: 'a@x' }).toArray()")

	rules := doc(t, `{ $jsonSchema: { bsonType: "object", properties: { age: { bsonType: "int" } } } }`)
	good, bad, n, err := c.CheckRules(ctx, name, "a", rules)
	if err != nil || n != 1 || Get(good, "_id") != int32(1) || Get(bad, "_id") != int32(2) {
		t.Errorf("%v %v %d %v", good, bad, n, err)
	}
	if err := c.SetValidation(ctx, name, "a", Validation{rules, "moderate", "error"}); err != nil {
		t.Fatal(err)
	}
	if v, err := c.Validation(ctx, name, "a"); err != nil || v.Level != "moderate" || v.Action != "error" || !reflect.DeepEqual(v.Rules, rules) {
		t.Errorf("%+v %v", v, err)
	}
	if _, err := c.Insert(ctx, name, "a", []bson.D{{{"age", "x"}}}, true); err == nil || !strings.Contains(err.Error(), "failed validation") || !strings.Contains(err.Error(), "bsonType") {
		t.Errorf("validation error: %v", err)
	}
	docs, _ := c.Sample(ctx, name, "a", nil, 10)
	own := Analyze(docs).Rules()
	if _, bad, _, err := c.CheckRules(ctx, name, "a", own); bad != nil || err != nil {
		t.Errorf("the rules of the sample: %s\n%v %v", Format(own), bad, err)
	}

	p, err := c.Explain(ctx, name, "a", nil, Query{Filter: doc(t, "{ email: 'a@x', age: { $gt: 2 } }")})
	if err != nil {
		t.Fatal(err)
	}
	if plan := ReadPlan(p); plan.Returned != 1 || plan.Keys != 1 || plan.Docs != 1 || plan.Scan || !reflect.DeepEqual(plan.Indexes, []string{"email_1_age_-1"}) || len(plan.Tree) != 2 {
		t.Errorf("%+v", plan)
	}
	stages, _ := EvalPipeline("[{ $match: { age: 5 } }, { $sort: { x: 1 } }, { $group: { _id: '$age', n: { $sum: 1 } } }]")
	if p, err = c.Explain(ctx, name, "a", stages, Query{}); err != nil {
		t.Fatal(err)
	}
	if plan := ReadPlan(p); !plan.Scan || plan.Docs != 2 || len(plan.Tree) < 3 {
		t.Errorf("%+v\n%s", plan, Format(p))
	}
	last(t, c, `db.createView("v", "a", [{ $match: { _id: 1 } }]); db.createCollection("ts", { timeseries: { timeField: "at" } })`)
	tables, err := c.Tables(ctx)
	var mine []string
	for _, x := range tables {
		if x.Schema == name {
			mine = append(mine, x.Name+" "+x.Kind)
		}
	}
	if err != nil || strings.Join(mine, ",") != "a collection,ts timeseries,v view" {
		t.Error(mine, err)
	}
	x, err := c.Table(ctx, name, "a")
	if err != nil || len(x.Columns) != 3 || x.Columns[2].Name != "age" || len(x.Indexes) != 2 {
		t.Errorf("%+v %v", x, err)
	}
	if _, err := c.Load(ctx); err != nil {
		t.Error(err)
	}
	if _, err := c.SlowOps(ctx); err != nil {
		t.Error(err)
	}
	if err := c.Rename(ctx, name, "a", "b"); err != nil {
		t.Error(err)
	}
	if err := c.DropDatabase(ctx, "admin"); err == nil {
		t.Error("admin is deleted")
	}
}

func TestPreview(t *testing.T) {
	c, ctx, name := open(t, "mdb_preview"), t.Context(), "mdb_preview"
	last(t, c, `db.a.insertMany(Array.from({ length: 30 }, (_, i) => ({ _id: i, n: i % 3 })))`)
	stages, _ := EvalPipeline("[{ $group: { _id: '$n', c: { $sum: 1 } } }, { $sort: { _id: 1 } }]")
	docs, err := c.Preview(ctx, name, "a", stages, Query{})
	if err != nil || len(docs) != 3 || Line(docs[0]) != "{ _id: 0, c: 10 }" {
		t.Error(docs, err)
	}
	stages = append(stages, doc(t, "{ $out: 'b' }"))
	if _, err := c.Preview(ctx, name, "a", stages, Query{}); err == nil {
		t.Error("a preview writes")
	}
	if _, _, err := c.Aggregate(ctx, name, "a", stages, Query{}, 10); err != nil {
		t.Error(err)
	}
	if n, _ := c.Estimate(ctx, name, "b"); n != 3 {
		t.Error(n)
	}
}

func TestAnalyze(t *testing.T) {
	docs := []bson.D{doc(t, `{ _id: 1, name: "a", at: ISODate("2026-01-05"), tags: ["x", "y"], items: [{ price: 5 }, { price: 6, q: 1 }], address: { city: "Pune" } }`),
		doc(t, `{ _id: 2, name: null, at: ISODate("2026-03-05"), tags: [], items: [{ price: 7 }] }`)}
	s := Analyze(docs)
	text := ""
	var walk func(fs []*Field)
	walk = func(fs []*Field) {
		for _, f := range fs {
			text += f.Path + ":" + f.TypeText() + " "
			text += strings.TrimSpace(strings.Repeat("?", f.Of-f.Count)) + ";"
			walk(f.Fields)
		}
	}
	walk(s.Fields)
	want := "_id:int ;name:string | null ;at:date ;tags:array<string> ;items:array<object> ;items.price:int ;items.q:int ??;address:object ?;address.city:string ;"
	if text != want {
		t.Errorf("%s\nwant %s", text, want)
	}
	chart := func(values ...any) string {
		bars, note := (&FieldType{Values: values, Count: len(values)}).Chart()
		out := ""
		for _, b := range bars {
			out += b.Label + "=" + strings.Repeat("|", b.Count) + ";"
		}
		return out + note
	}
	if got := chart("a", "b", "a"); got != "a=||;b=|;" {
		t.Error(got)
	}
	var many []any
	for i := range 100 {
		many = append(many, float64(i)/2)
	}
	if got := chart(many...); !strings.HasPrefix(got, "0 – 5=||||||||||;5 – 10=") || !strings.HasSuffix(got, "Least 0, average 24.75, largest 49.5") {
		t.Error(got)
	}
	if got := chart(docs[0][2].Value, docs[1][2].Value); !strings.HasPrefix(got, "2026-01=|;2026-02=;2026-03=|;") {
		t.Error(got)
	}
	for _, values := range [][]any{{int32(5)}, {1e300, -1e300, 0.0, 1.0, 2.0, 3.0, 4.0, 5.0, 6.0, 7.0, 8.0, 9.0}, {bson.ObjectID{}}, {true}} {
		chart(values...)
	}
}

func TestTransfer(t *testing.T) {
	c, ctx, name := open(t, "mdb_transfer"), t.Context(), "mdb_transfer"
	last(t, c, `db.a.insertMany([{ _id: ObjectId("66f0a1b2c3d4e5f60718293a"), name: "Asha, \"A\"", n: Long("5"), d: 1.5, at: ISODate("2026-01-05"), address: { city: "Pune" }, tags: ["x"] }, { _id: 2, extra: true }])`)
	var out bytes.Buffer
	n, err := c.Export(ctx, &out, "csv", Source{Database: name, Coll: "a"}, nil)
	want := "_id,name,n,d,at,address.city,tags,extra\n66f0a1b2c3d4e5f60718293a,\"Asha, \"\"A\"\"\",5,1.5,2026-01-05T00:00:00.000Z,Pune,\"[\"\"x\"\"]\",\n2,,,,,,,true\n"
	if err != nil || n != 2 || out.String() != want {
		t.Errorf("%d %v\n%s", n, err, out.String())
	}
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	load := func(m Import, coll string) (ImportResult, error) {
		return c.Import(ctx, name, coll, m, func(ImportResult) {})
	}

	for _, format := range []string{"json", "canonical"} {
		out.Reset()
		if n, err := c.Export(ctx, &out, format, Source{Database: name, Coll: "a"}, nil); n != 2 || err != nil {
			t.Fatal(n, err)
		}
		m, err := Inspect(file(format+".json", out.String()))
		if err != nil || m.CSV {
			t.Fatal(m, err)
		}
		if r, err := load(m, format); r.Inserted != 2 || r.Failed != 0 || err != nil {
			t.Fatalf("%+v %v", r, err)
		}
	}
	a, _ := c.Find(ctx, name, "a", Query{}, 0, 0)
	b, _ := c.Find(ctx, name, "canonical", Query{}, 0, 0)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("%v\n%v", a, b)
	}

	m, err := Inspect(file("a.csv", "\xef\xbb\xbfid;address.city;zip;at;ok;id2\n1;Pune;007;2026-01-05;true;66f0a1b2c3d4e5f60718293a\n2;;411001;;false;\n"))
	if err != nil || !m.CSV || m.Delimiter != ';' || !reflect.DeepEqual(m.Columns, []ImportColumn{{"id", "number"}, {"address.city", "string"}, {"zip", "string"}, {"at", "date"}, {"ok", "boolean"}, {"id2", "objectId"}}) {
		t.Fatalf("%+v %v", m, err)
	}
	if r, err := load(m, "csv"); r.Inserted != 2 || err != nil {
		t.Fatalf("%+v %v", r, err)
	}
	docs, _ := c.Find(ctx, name, "csv", Query{Project: doc(t, "{ _id: 0 }"), Sort: doc(t, "{ id: 1 }")}, 0, 0)
	if len(docs) != 2 || Line(docs[0]) != `{ id: 1, address: { city: "Pune" }, zip: "007", at: ISODate("2026-01-05T00:00:00.000Z"), ok: true, id2: ObjectId("66f0a1b2c3d4e5f60718293a") }` || Line(docs[1]) != `{ id: 2, zip: "411001", ok: false }` {
		t.Errorf("%v", docs)
	}

	bad := file("bad.jsonl", "{\"_id\": 1}\n{\"_id\": 1}\n{\"a\": {\"$oid\": 5}}\n{\"_id\": 3}\n")
	m, _ = Inspect(bad)
	if r, err := load(m, "stop"); r.Inserted != 1 || err == nil {
		t.Errorf("stop: %+v %v", r, err)
	}
	m.StopOnErrors = false
	if r, err := load(m, "go"); r.Inserted != 2 || r.Failed != 2 || len(r.Errors) != 2 || err != nil {
		t.Errorf("continue: %+v %v", r, err)
	}
	m, _ = Inspect(file("cut.json", "[{\"_id\": 1}, {\"_id\": 2}"))
	if r, err := load(m, "cut"); r.Inserted != 2 || err == nil {
		t.Errorf("cut file: %+v %v", r, err)
	}
	for _, text := range []string{"", "a,a\n1,2\n", "\xff\xfe\x00"} {
		if m, err := Inspect(file("x", text)); err == nil {
			t.Errorf("%q: %+v", text, m)
		}
	}
}

func TestCode(t *testing.T) {
	q := Query{Filter: doc(t, `{ status: "it's \"$x\"", id: ObjectId("66f0a1b2c3d4e5f60718293a"), at: { $gt: ISODate("2026-01-05") }, n: { $in: [1, Long("5"), 1.5, null, true] }, d: Decimal128("1.5"), r: /a/i }`), Sort: doc(t, "{ a: 1 }"), Limit: 5, MaxTimeMS: 100}
	stages, _ := EvalPipeline(`[{ $match: { a: { $gt: ISODate("2026-01-05") } } }, { $limit: 5 }]`)
	for _, l := range Languages() {
		for _, s := range []Source{{"shop", "orders", q, nil}, {"shop", "orders", Query{}, stages}} {
			code := Code(l, "mongodb://localhost:27017/", s)
			if !strings.Contains(code, "orders") || strings.Contains(code, "%!") || strings.Contains(code, "%s") {
				t.Errorf("%s:\n%s", l, code)
			}
			if l == "Go" {
				if _, err := parser.ParseFile(token.NewFileSet(), "x.go", code, 0); err != nil {
					t.Errorf("%v\n%s", err, code)
				}
			}
		}
	}
}

func TestSingle(t *testing.T) {
	for s, want := range map[string]string{`it's "a"`: `'it\'s "a"'`, `a\`: `'a\\'`, `"`: `'"'`, "": "''", `\"`: `'\\"'`} {
		if got := single(s); got != want {
			t.Errorf("single(%s) = %s, want %s", s, got, want)
		}
	}
}

func TestRelations(t *testing.T) {
	c, ctx, name := open(t, "mdb_relations"), t.Context(), "mdb_relations"
	last(t, c, `const u = [ObjectId(), ObjectId()]; db.users.insertMany(u.map((_id) => ({ _id }))); db.products.insertMany([{ _id: 1 }, { _id: 2 }]); db.categories.insertMany([{ _id: 1 }]);
		db.orders.insertMany([{ owner: u[0], items: [{ product_id: 1 }, { product_id: 2 }], qty: 1 }, { owner: u[1], category: 1 }])`)
	tables := []db.Table{{Schema: name, Name: "categories"}, {Schema: name, Name: "orders"}, {Schema: name, Name: "products"}, {Schema: name, Name: "users"}}
	if err := c.Relations(ctx, tables); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range tables {
		for _, k := range x.ForeignKeys {
			got = append(got, x.Name+"."+k.Columns[0]+">"+k.RefTable)
		}
	}
	slices.Sort(got) // the sample has no order
	if strings.Join(got, " ") != "orders.category>categories orders.items.product_id>products orders.owner>users" {
		t.Error(got)
	}
}
