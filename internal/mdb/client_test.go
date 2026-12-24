package mdb

import (
	"cmp"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
)

const testPassword = "te st:/?#@%&=;"

// DBTERM_TEST_MONGO is the address of a different server, for example an older one.
var (
	testServer = cmp.Or(os.Getenv("DBTERM_TEST_MONGO"), "127.0.0.1:57017")
	testConfig = db.Config{Driver: "mongodb", URI: "mongodb://" + testServer + "/?authSource=admin", User: "dbterm"}
)

// open connects to the server of compose.yaml, with an empty database.
func open(t *testing.T, database string) *Client {
	t.Helper()
	if os.Getenv("DBTERM_TEST_DOCKER") != "1" {
		t.Skip("DBTERM_TEST_DOCKER is not 1")
	}
	cfg := testConfig
	cfg.URI = strings.Replace(cfg.URI, "/?", "/"+database+"?", 1)
	c, err := Open(t.Context(), cfg, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	drop := func() { c.DropDatabase(context.Background(), database) }
	drop()
	t.Cleanup(func() { drop(); c.Close() })
	return c
}

// run runs the text as the app does.
func run(t *testing.T, c *Client, src string) []db.Result {
	t.Helper()
	ss, err := Split(src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	var out []db.Result
	c.RunAll(t.Context(), ss, 5, func(_ int, r db.Result) { out = append(out, r) })
	return out
}

func last(t *testing.T, c *Client, src string) db.Result {
	t.Helper()
	all := run(t, c, src)
	r := all[len(all)-1]
	if r.Err != nil {
		t.Fatalf("%s: %v", src, r.Err)
	}
	return r
}

func TestSplit(t *testing.T) {
	src := "// first\nconst a = 1; let b = 2\n\nuse shop\n(function () { print(1) })();\n(a + b).toString()\n// end\ndb.x.find({ a: 1,\n  b: 2 })\n  .sort({ a: 1 })\nshow dbs;\n"
	ss, err := Split(src)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var lines []int
	for _, s := range ss {
		got = append(got, s.Text)
		lines = append(lines, s.Line)
		if !strings.HasPrefix(src[s.Start:], s.Text) {
			t.Errorf("the start of %q is wrong", s.Text)
		}
	}
	want := []string{"const a = 1", "let b = 2", "use shop", "(function () { print(1) })()", "(a + b).toString()", "db.x.find({ a: 1,\n  b: 2 })\n  .sort({ a: 1 })", "show dbs"}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(lines, []int{2, 2, 4, 5, 6, 8, 11}) {
		t.Errorf("%q %v", got, lines)
	}
	if _, err := Split("a = 1\nb = = 2"); err == nil || !strings.HasPrefix(err.Error(), "Line 2") {
		t.Error(err)
	}
	for _, src := range []string{"`\nuse shop\n`", "/*\nuse shop\n*/ 1"} {
		if ss, err := Split(src); err != nil || len(ss) != 1 {
			t.Errorf("%q: %v %v", src, ss, err)
		}
	}
	if ss, err := Split(" \n// only a comment"); err != nil || len(ss) != 0 {
		t.Error(ss, err)
	}
	at := func(mark string) string {
		s, err := At(src, strings.Index(src, mark))
		if err != nil {
			t.Fatal(err)
		}
		return s.Text
	}
	if at("b: 2") != want[5] || at("let") != "let b = 2" || at("show") != "show dbs" || at("// first") != "const a = 1" {
		t.Error("At finds the wrong statement")
	}
	if s, err := At("x = = 1\n\ndb.a.find()", 12); err != nil || s.Text != "db.a.find()" || s.Line != 3 {
		t.Error(s, err)
	}
	if ss, err := OnLine(src, strings.Index(src, "b: 2")); err != nil || len(ss) != 1 || ss[0].Text != want[5] {
		t.Error(ss, err)
	}
	if ss, _ := OnLine(src, strings.Index(src, "let")); len(ss) != 2 {
		t.Error(ss)
	}
}

func TestEval(t *testing.T) {
	v, err := EvalDoc(`{ at: { $gt: new Date(Date.now() - 1000) }, n: 2 * 3, id: ObjectId("66f0a1b2c3d4e5f60718293a"), re: /^a/i, l: Long("5"), f: [1.5] }`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := bson.ObjectIDFromHex("66f0a1b2c3d4e5f60718293a")
	if v[1].Value != int32(6) || v[2].Value != id || v[3].Value != (bson.Regex{Pattern: "^a", Options: "i"}) || v[4].Value != int64(5) {
		t.Errorf("%#v", v)
	}
	if v, err = EvalDoc("status: 'paid'"); err != nil || !reflect.DeepEqual(v, bson.D{{"status", "paid"}}) {
		t.Error(v, err)
	}
	for _, src := range []string{"[1]", "5", "{a: }", "{a: db.x}", "{a: foo()}", "{a: (() => { while (true) {} })()}", "{a: (function f() { return f() })()}"} {
		if v, err := EvalDoc(src); err == nil {
			t.Errorf("%s = %v", src, v)
		}
	}
	if p, err := EvalPipeline("[{ $match: {} }, { $limit: 5 }]"); err != nil || len(p) != 2 {
		t.Error(p, err)
	}
	if _, err := EvalPipeline("[{ match: {} }]"); err == nil {
		t.Error("a wrong stage is accepted")
	}
}

func TestOpen(t *testing.T) {
	if os.Getenv("DBTERM_TEST_DOCKER") != "1" {
		t.Skip("DBTERM_TEST_DOCKER is not 1")
	}
	_, err := Open(t.Context(), testConfig, "wrong word")
	if !PasswordRefused(err) || strings.Contains(err.Error(), "wrong word") {
		t.Errorf("wrong password: %v", err)
	}
	cfg := testConfig
	cfg.URI = "mongodb://127.0.0.1:1/?serverSelectionTimeoutMS=300"
	if _, err = Open(t.Context(), cfg, testPassword); err == nil || PasswordRefused(err) || strings.Contains(err.Error(), "te st") || len(err.Error()) > 300 {
		t.Errorf("no server: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	cfg.URI = "mongodb://127.0.0.1:1/"
	start := time.Now()
	if _, err = Open(ctx, cfg, ""); err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("cancel: %v after %v", err, time.Since(start))
	}
}

func TestShell(t *testing.T) {
	c := open(t, "mdb_shell")
	r := last(t, c, `db.orders.insertMany([{ _id: 1, status: "paid", total: 10.5 }, { _id: 2, status: "open", total: 5, "2": "b", tags: ["a"] }, { _id: 3, status: "paid", n: Long("9007199254740993"), at: ISODate("2026-01-05") }])`)
	if !r.HasDocs || Line(r.Docs[0]) != `{ acknowledged: true, insertedIds: { "0": 1, "1": 2, "2": 3 } }` {
		t.Errorf("insertMany: %v", r)
	}
	r = last(t, c, `db.orders.find({ status: "paid" }).sort({ _id: -1 })`)
	if len(r.Docs) != 2 || Line(r.Docs[0]) != `{ _id: 3, status: "paid", n: Long("9007199254740993"), at: ISODate("2026-01-05T00:00:00.000Z") }` {
		t.Errorf("find: %v", r.Docs)
	}
	for src, want := range map[string]string{
		`db.orders.countDocuments({ status: "paid" })`:   "2",
		`db.orders.find().count()`:                       "3",
		`db.orders.findOne({ _id: 3 }).n + 0`:            "9007199254740992",
		`db.orders.findOne({ _id: 3 }).n`:                `Long("9007199254740993")`,
		`db.orders.findOne({ _id: 3 }).at.getFullYear()`: "2026",
		`db.orders.distinct("status")`:                   `["open", "paid"]`,
		`db.getName()`:                                   "mdb_shell",
		`db`:                                             "mdb_shell",
		`db.orders`:                                      "mdb_shell.orders",
		`db.getSiblingDB("other").a.b.getFullName()`:     "other.a.b",
		`let sum = 0; for (const o of db.orders.find()) sum += o.total || 0; sum`: "15.5",
		`const x = { a: 1 }; x.a`:                                                           "1",
		`const x = { a: 2 }; x.a`:                                                           "2",
		`class P { get v() { return 3 } }; new P().v`:                                       "3",
		`class P { get v() { return 4 } }; new P().v`:                                       "4",
		`print("a", 1, { b: 2 }); "end"`:                                                    "end",
		`db.orders.find().map((o) => o._id).toArray()`:                                      "[1, 2, 3]",
		`db.orders.getIndexes()[0].name`:                                                    "_id_",
		`db.orders.createIndex({ status: 1, total: -1 })`:                                   "status_1_total_-1",
		`db.getCollectionNames()`:                                                           `["orders"]`,
		`EJSON.stringify({ a: Long("5"), b: [1] }, { relaxed: false })`:                     `{"a":{"$numberLong":"5"},"b":[{"$numberInt":"1"}]}`,
		`EJSON.parse('{"$oid":"66f0a1b2c3d4e5f60718293a"}').toString()`:                     "66f0a1b2c3d4e5f60718293a",
		`ObjectId("66f0a1b2c3d4e5f60718293a").equals(ObjectId("66f0a1b2c3d4e5f60718293a"))`: "true",
		`Double(5) instanceof Double`:                                                       "true",
		`undefined`:                                                                         "",
		`(async () => 7)()`:                                                                 "7",
	} {
		if r := last(t, c, src); r.HasDocs || r.Text != want {
			t.Errorf("%s = %q %v, want %q", src, r.Text, r.Docs, want)
		}
	}
	for _, c2 := range [][2]string{
		{`db.orders.updateOne({ _id: 1 }, { $set: { total: Double(5) } })`, "{ acknowledged: true, insertedId: null, matchedCount: 1, modifiedCount: 1, upsertedCount: 0 }"},
		{`db.orders.updateOne({ _id: 9 }, { $set: { a: 1 } }, { upsert: true })`, "{ acknowledged: true, insertedId: 9, matchedCount: 0, modifiedCount: 0, upsertedCount: 1 }"},
		{`db.orders.replaceOne({ _id: 9 }, { a: 2 })`, "{ acknowledged: true, insertedId: null, matchedCount: 1, modifiedCount: 1, upsertedCount: 0 }"},
		{`db.orders.findOneAndUpdate({ _id: 9 }, { $inc: { a: 1 } }, { returnDocument: "after" })`, "{ _id: 9, a: 3 }"},
		{`db.orders.findOneAndDelete({ _id: 9 })`, "{ _id: 9, a: 3 }"},
		{`db.orders.deleteMany({ _id: 77 })`, "{ acknowledged: true, deletedCount: 0 }"},
		{`db.orders.aggregate([{ $group: { _id: "$status", n: { $sum: 1 } } }, { $sort: { _id: 1 } }])`, `{ _id: "open", n: 1 }`},
		{`db.orders.aggregate({ $match: { _id: 1 } }, { $project: { total: 1 } })`, "{ _id: 1, total: Double(5) }"},
		{`db.orders.findOne({ _id: 1 }, { total: 1 })`, "{ _id: 1, total: 5 }"}, // a number of JavaScript has one type
		{`db.orders.bulkWrite([{ insertOne: { document: { _id: 20 } } }, { deleteOne: { filter: { _id: 20 } } }])`, `{ acknowledged: true, insertedCount: 1, insertedIds: { "0": 20 }, matchedCount: 0, modifiedCount: 0, deletedCount: 1, upsertedCount: 0, upsertedIds: {} }`},
	} {
		src, want := c2[0], c2[1]
		if r := last(t, c, src); len(r.Docs) == 0 || Line(r.Docs[0]) != want {
			t.Errorf("%s = %q %v, want %s", src, r.Text, r.Docs, want)
		}
	}
	for _, src := range []string{`db.orders.find().explain("executionStats")`, `db.orders.explain().find({ _id: 1 })`, `db.orders.stats()`, `db.stats()`,
		`db.serverStatus()`, `show dbs`, `show collections`, `db.hello()`, `db.currentOp()`, `db.getUsers()`} {
		if r := last(t, c, src); !r.HasDocs || len(r.Docs) == 0 {
			t.Errorf("%s: %q", src, r.Text)
		}
	}
	for src, want := range map[string]string{
		`db.orders.insertOne({ _id: 1 })`:     "duplicate key",
		`db.orders.find({ $bad: 1 })`:         "unknown top level operator",
		`db.orders.updateOne({}, { a: 1 })`:   "needs an operator",
		`db.orders.deleteMany()`:              "The filter is missing",
		`foo.bar`:                             "foo is not defined",
		`throw new Error("mine")`:             "mine",
		`ObjectId("x")`:                       "not valid",
		`const o = {}; o.o = o; o`:            "too many levels",
		`db.runCommand({ nothing: 1 })`:       "no such command",
		`(function f() { return f() + 1 })()`: "",
	} {
		all := run(t, c, src)
		if r := all[len(all)-1]; r.Err == nil || !strings.Contains(r.Err.Error(), want) || strings.Contains(r.Err.Error(), "GoError") {
			t.Errorf("%s: %v, want %q", src, r.Err, want)
		}
	}
	last(t, c, `db.many.insertMany(Array.from({ length: 2500 }, (_, i) => ({ i })))`)
	if r := last(t, c, `db.many.find()`); len(r.Docs) != 5 || !r.More {
		t.Errorf("limit: %d %v", len(r.Docs), r.More)
	}
	if r := last(t, c, `db.many.find().toArray().length`); r.Text != "2500" {
		t.Error(r.Text)
	}
	last(t, c, "use mdb_other")
	if c.Place() != "mdb_other" || last(t, c, "db").Text != "mdb_other" {
		t.Error("use has no effect", c.Place())
	}
}

func TestShellCancel(t *testing.T) {
	c := open(t, "mdb_cancel")
	last(t, c, `db.a.insertOne({ x: 1 })`)
	for _, src := range []string{"while (true) {}", "sleep(60000)", `db.a.find({ $where: "sleep(60000) || true" })`} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		start := time.Now()
		err := c.RunAll(ctx, []sqltext.Statement{{Text: src}}, 5, func(int, db.Result) {})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Errorf("%s: %v after %v", src, err, time.Since(start))
		}
		if r := last(t, c, "1 + 1"); r.Text != "2" {
			t.Errorf("after the cancel: %v", r)
		}
	}
}

func TestReadOnly(t *testing.T) {
	w := open(t, "mdb_read")
	last(t, w, `db.a.insertOne({ _id: 1 })`)
	cfg := testConfig
	cfg.URI, cfg.ReadOnly = "mongodb://"+testServer+"/mdb_read?authSource=admin", true
	c, err := Open(t.Context(), cfg, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, src := range []string{`db.a.insertOne({})`, `db.a.updateMany({}, { $set: { b: 1 } })`, `db.a.deleteMany({})`, `db.a.drop()`, `db.dropDatabase()`,
		`db.a.aggregate([{ $out: "b" }])`, `db.a.aggregate([{ $merge: "b" }])`, `db.a.createIndex({ b: 1 })`, `db.a.findOneAndDelete({})`,
		`db.runCommand({ INSERT: "a", documents: [{}] })`, `db.adminCommand({ killOp: 1, op: 1 })`, `db.setProfilingLevel(1)`, `db.createCollection("c")`,
		`db.a.mapReduce(function () {}, function () {}, { out: "x" })`, `db.adminCommand({ shutdown: 1 })`, `db.runCommand({ explain: { aggregate: "a", pipeline: [{ $out: "z" }], cursor: {} } })`} {
		all := run(t, c, src)
		if r := all[len(all)-1]; !errors.Is(r.Err, ErrReadOnly) {
			t.Errorf("%s: %v", src, r.Err)
		}
	}
	if r := last(t, c, "db.a.find()"); len(r.Docs) != 1 {
		t.Error("a read failed")
	}
	ctx := t.Context()
	if err := c.Replace(ctx, "mdb_read", "a", bson.D{{"_id", int32(1)}}, bson.D{{"_id", int32(1)}, {"x", 1}}); !errors.Is(err, ErrReadOnly) {
		t.Error(err)
	}
	if got := last(t, w, "db.getCollectionNames()").Text; got != `["a"]` {
		t.Error(got)
	}
}
