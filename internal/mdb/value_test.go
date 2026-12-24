package mdb

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestFormatParse(t *testing.T) {
	dec, _ := bson.ParseDecimal128("1.50")
	id, _ := bson.ObjectIDFromHex("66f0a1b2c3d4e5f60718293a")
	all := bson.D{{"_id", id}, {"2", "b"}, {"1", "a"}, {"with space", int32(1)}, {"long", int64(5)}, {"big", int64(math.MaxInt64)},
		{"double", 5.0}, {"half", 0.5}, {"zero", math.Copysign(0, -1)}, {"huge", 1e300}, {"inf", math.Inf(-1)}, {"dec", dec},
		{"date", bson.DateTime(1767607200123)}, {"far", bson.DateTime(math.MaxInt64 / 2)}, {"old", bson.DateTime(-1)},
		{"uuid", bson.Binary{Subtype: 4, Data: make([]byte, 16)}}, {"bin", bson.Binary{Subtype: 0, Data: []byte{0, 255}}},
		{"re", bson.Regex{Pattern: `^a\d+$`, Options: "i"}}, {"re2", bson.Regex{Pattern: "a/b*[/]", Options: "x"}},
		{"ts", bson.Timestamp{T: 7, I: 8}}, {"min", bson.MinKey{}}, {"max", bson.MaxKey{}}, {"undef", bson.Undefined{}},
		{"sym", bson.Symbol("s")}, {"code", bson.JavaScript("function() { return \"x\" }")},
		{"scope", bson.CodeWithScope{Code: "x", Scope: bson.D{{"a", int32(1)}}}},
		{"text", "quote \" back \\ line\n tab\t ⿻ é 😀 \u2028 \x00"}, {"null", nil}, {"yes", true},
		{"list", bson.A{int32(1), bson.A{}, bson.D{}, bson.D{{"a", bson.D{{"b", bson.A{"long text that needs a new line", "long text that needs a new line", "x"}}}}}}}}
	for name, text := range map[string]string{"Format": Format(all), "Line": Line(all), "canonical": JSON(all, true, true)} {
		got, err := Parse(text)
		if err != nil {
			t.Errorf("%s: %v\n%s", name, err, text)
			continue
		}
		if g, _ := got.(bson.D); !reflect.DeepEqual(g, all) {
			for i := range min(len(g), len(all)) {
				if !reflect.DeepEqual(g[i], all[i]) {
					t.Errorf("%s: %#v, want %#v", name, g[i], all[i])
				}
			}
		}
	}
	if strings.Contains(Line(all), "\n") {
		t.Error("Line has a new line")
	}
	if strings.ContainsAny(Format(bson.D{{"a", "⿻\x07"}}), "⿻\x07") {
		t.Error("the editor cannot keep the text")
	}
}

func TestParse(t *testing.T) {
	for src, want := range map[string]any{
		`{ status: 'paid', total: { $gt: 50 } }`: bson.D{{"status", "paid"}, {"total", bson.D{{"$gt", int32(50)}}}},
		"{} // comment":                          bson.D{},
		"/* a */ [1, 2.5, -3,];":                 bson.A{int32(1), 2.5, int32(-3)},
		"3000000000":                             3e9,
		"0x10":                                   int32(16),
		"1e3":                                    int32(1000),
		"-Infinity":                              math.Inf(-1),
		`/a\/b/gi`:                               bson.Regex{Pattern: "a/b", Options: "i"},
		`ISODate("2026-01-05")`:                  bson.DateTime(1767571200000),
		`new Date(5)`:                            bson.DateTime(5),
		`{"$date":"1970-01-01T00:00:01Z"}`:       bson.DateTime(1000),
		`{"$regex":"a"}`:                         bson.D{{"$regex", "a"}},
		`"\u00e9\ud83d\ude00\x41"`:               "é😀A",
		"NumberLong(5)":                          int64(5),
		"NumberDecimal(1.5)":                     func() any { d, _ := bson.ParseDecimal128("1.5"); return d }(),
		`BinData(0, "AP8=")`:                     bson.Binary{Data: []byte{0, 255}},
	} {
		if got, err := Parse(src); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%s) = %#v, %v, want %#v", src, got, err, want)
		}
	}
	for _, src := range []string{"", "{", "{a}", "{a:1,a:2}", "[1 2]", `"a`, "foo", "foo()", "ObjectId('x')", "1 1", "{a: 08}", "`${x}`",
		"Date.now()", strings.Repeat("[", 5000), "1_", "/a", `{"$oid": 5}`, "BinData(0, 5)"} {
		if got, err := Parse(src); err == nil {
			t.Errorf("Parse(%s) = %#v, want an error", src[:min(len(src), 20)], got)
		}
	}
	if _, err := Parse("{\n a: 1,\n b: }"); err == nil || !strings.HasPrefix(err.Error(), "Line 3") {
		t.Errorf("error: %v", err)
	}
}
