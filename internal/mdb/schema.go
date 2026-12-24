package mdb

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Field is what a sample of documents has in one field.
type Field struct {
	Name, Path string
	Of         int // the number of documents that could have the field
	Count      int // the number that have it
	Types      []*FieldType
	Fields     []*Field // the fields of the documents in it, also of documents in an array
	docs       int      // the number of these documents
	index      map[string]*Field
}

// FieldType is one type of the values of a field.
type FieldType struct {
	Name   string
	Count  int
	Values []any      // of a simple type
	Items  *Field     // the elements of the arrays
	Length [3]float64 // the least, mean and largest length of the arrays
}

// Schema is the result of an analysis.
type Schema struct {
	Docs   int
	Fields []*Field
}

// Analyze counts the types of all fields.
func Analyze(docs []bson.D) Schema {
	root := &Field{}
	for _, d := range docs {
		root.addDoc(d)
	}
	root.finish()
	return Schema{len(docs), root.Fields}
}

func (f *Field) addDoc(d bson.D) {
	f.docs++
	for _, e := range d {
		sub := f.index[e.Key]
		if sub == nil {
			if f.index == nil {
				f.index = map[string]*Field{}
			}
			path := e.Key
			if f.Path != "" {
				path = f.Path + "." + e.Key
			}
			sub = &Field{Name: e.Key, Path: path}
			f.index[e.Key] = sub
			f.Fields = append(f.Fields, sub)
		}
		sub.Count++
		sub.addValue(e.Value)
	}
}

func (f *Field) addValue(v any) {
	name := TypeName(v)
	i := slices.IndexFunc(f.Types, func(t *FieldType) bool { return t.Name == name })
	if i < 0 {
		i = len(f.Types)
		f.Types = append(f.Types, &FieldType{Name: name})
	}
	t := f.Types[i]
	t.Count++
	switch v := v.(type) {
	case bson.D:
		f.addDoc(v)
	case bson.A:
		n := float64(len(v))
		if t.Items == nil {
			t.Items = &Field{Name: f.Name, Path: f.Path}
			t.Length = [3]float64{n, 0, n}
		}
		t.Length = [3]float64{min(t.Length[0], n), t.Length[1] + n, max(t.Length[2], n)}
		for _, e := range v {
			t.Items.Count++
			if d, ok := e.(bson.D); ok { // the fields have the path of the array
				f.addDoc(d)
				t.Items.addValue(bson.D{})
			} else {
				t.Items.addValue(e)
			}
		}
	default:
		t.Values = append(t.Values, v)
	}
}

func (f *Field) finish() {
	slices.SortStableFunc(f.Types, func(a, b *FieldType) int { return b.Count - a.Count })
	for _, t := range f.Types {
		if t.Items != nil {
			t.Length[1] /= float64(t.Count)
			t.Items.Of = t.Items.Count
			t.Items.finish()
		}
	}
	for _, sub := range f.Fields {
		sub.Of = f.docs
		sub.finish()
	}
}

// TypeText names the types, for example "string | null" or "array<int>".
func (f *Field) TypeText() string {
	var names []string
	for _, t := range f.Types {
		name := t.Name
		if t.Items != nil && len(t.Items.Types) > 0 {
			name += "<" + t.Items.TypeText() + ">"
		}
		names = append(names, name)
	}
	return strings.Join(names, " | ")
}

// Bar is one line of a chart. Filter selects the documents of the bar; it is
// nil if there is none.
type Bar struct {
	Label  string
	Count  int
	Filter any
}

const maxBars = 10

// Chart sums up the values. note tells what the bars do not show.
func (t *FieldType) Chart() (bars []Bar, note string) {
	if len(t.Values) == 0 {
		if t.Items != nil {
			note = fmt.Sprintf("Array length: least %g, average %.1f, largest %g", t.Length[0], t.Length[1], t.Length[2])
		}
		return nil, note
	}
	switch t.Values[0].(type) {
	case int32, int64, float64:
		return numberChart(t.Values)
	case bson.DateTime, bson.ObjectID:
		return timeChart(t.Values)
	case bson.Decimal128, string, bool, bson.Symbol, bson.Regex, bson.Binary:
		return valueChart(t.Values)
	}
	return nil, ""
}

// valueChart shows the most frequent values.
func valueChart(values []any) ([]Bar, string) {
	index := map[string]int{}
	var bars []Bar
	for _, v := range values {
		k := scalar(v)
		i, ok := index[k]
		if !ok {
			i = len(bars)
			index[k] = i
			bars = append(bars, Bar{Label: Text(v), Filter: v})
		}
		bars[i].Count++
	}
	slices.SortStableFunc(bars, func(a, b Bar) int { return cmp.Or(b.Count-a.Count, strings.Compare(a.Label, b.Label)) })
	note := ""
	if n := len(bars); n > maxBars {
		note = fmt.Sprintf("%d different values", n)
		if n == len(values) {
			note = "All values are different"
		}
		bars = bars[:maxBars]
	}
	return bars, note
}

func numberChart(values []any) ([]Bar, string) {
	seen := map[float64]bool{}
	lo, hi, sum, n := math.Inf(1), math.Inf(-1), 0.0, 0
	for _, v := range values {
		f, _ := asFloat(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		lo, hi, sum, n = min(lo, f), max(hi, f), sum+f, n+1
		seen[f] = true
	}
	if n == 0 || len(seen) <= maxBars {
		bars, _ := valueChart(values)
		slices.SortFunc(bars, func(a, b Bar) int {
			x, _ := asFloat(a.Filter)
			y, _ := asFloat(b.Filter)
			return cmp.Compare(x, y)
		})
		return bars, ""
	}
	// A round step makes the borders easy to read.
	step := (hi - lo) / maxBars
	power := math.Pow(10, math.Floor(math.Log10(step)))
	for _, m := range []float64{1, 2, 5, 10} {
		if step <= m*power {
			step = m * power
			break
		}
	}
	first := math.Floor(lo / step)
	bars := make([]Bar, int(math.Floor(hi/step)-first)+1)
	edge := func(i int) any { return Whole(round((first + float64(i)) * step)) }
	for i := range bars {
		bars[i].Label = Text(edge(i)) + " – " + Text(edge(i+1))
		bars[i].Filter = bson.D{{Key: "$gte", Value: edge(i)}, {Key: "$lt", Value: edge(i + 1)}}
	}
	for _, v := range values {
		if f, _ := asFloat(v); !math.IsNaN(f) && !math.IsInf(f, 0) {
			bars[max(min(int(math.Floor(f/step)-first), len(bars)-1), 0)].Count++
		}
	}
	return bars, fmt.Sprintf("Least %s, average %s, largest %s", Text(Whole(lo)), Text(Whole(round(sum/float64(n)))), Text(Whole(hi)))
}

// round removes the noise of the last digits.
func round(f float64) float64 {
	if f == 0 {
		return 0
	}
	p := math.Pow(10, 9-math.Ceil(math.Log10(math.Abs(f))))
	if r := math.Round(f*p) / p; !math.IsNaN(r) && !math.IsInf(r, 0) {
		return r
	}
	return f
}

func timeChart(values []any) ([]Bar, string) {
	var times []time.Time
	for _, v := range values {
		switch v := v.(type) {
		case bson.DateTime:
			times = append(times, v.Time().UTC())
		case bson.ObjectID:
			times = append(times, v.Timestamp().UTC())
		}
	}
	if len(times) == 0 {
		return nil, ""
	}
	slices.SortFunc(times, time.Time.Compare)
	first, last := times[0], times[len(times)-1]
	// Take the smallest unit that gives a short chart.
	units := []struct {
		label string
		start func(time.Time) time.Time
		next  func(time.Time) time.Time
	}{
		{"2006-01-02 15:04", func(t time.Time) time.Time { return t.Truncate(time.Minute) }, func(t time.Time) time.Time { return t.Add(time.Minute) }},
		{"2006-01-02 15h", func(t time.Time) time.Time { return t.Truncate(time.Hour) }, func(t time.Time) time.Time { return t.Add(time.Hour) }},
		{"2006-01-02", func(t time.Time) time.Time { return t.Truncate(24 * time.Hour) }, func(t time.Time) time.Time { return t.AddDate(0, 0, 1) }},
		{"2006-01", func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC) }, func(t time.Time) time.Time { return t.AddDate(0, 1, 0) }},
		{"2006", func(t time.Time) time.Time { return time.Date(t.Year(), 1, 1, 0, 0, 0, 0, time.UTC) }, func(t time.Time) time.Time { return t.AddDate(1, 0, 0) }},
	}
	note := "From " + first.Format(time.DateTime) + " to " + last.Format(time.DateTime) + " UTC"
	for _, u := range units {
		var bars []Bar
		at := 0
		for t := u.start(first); !t.After(last) && len(bars) <= 14; {
			next := u.next(t)
			b := Bar{Label: t.Format(u.label)}
			for at < len(times) && times[at].Before(next) {
				b.Count++
				at++
			}
			if _, ok := values[0].(bson.DateTime); ok {
				b.Filter = bson.D{{Key: "$gte", Value: bson.NewDateTimeFromTime(t)}, {Key: "$lt", Value: bson.NewDateTimeFromTime(next)}}
			}
			bars = append(bars, b)
			t = next
		}
		if len(bars) <= 14 {
			return bars, note
		}
	}
	return nil, note
}

// jsonTypes returns the bsonType value of the rules for a field.
func jsonTypes(f *Field) any {
	out := bson.A{}
	for _, t := range f.Types {
		if t.Name != "undefined" && t.Name != "encrypted" {
			out = append(out, t.Name)
		}
	}
	if len(out) == 1 {
		return out[0]
	}
	return out
}

// Rules makes validation rules that all documents of the sample pass.
func (s Schema) Rules() bson.D {
	return bson.D{{Key: "$jsonSchema", Value: rules(s.Fields, s.Docs)}}
}

func rules(fields []*Field, docs int) bson.D {
	required, properties := bson.A{}, bson.D{}
	for _, f := range fields {
		if f.Count == docs {
			required = append(required, f.Name)
		}
		p := bson.D{{Key: "bsonType", Value: jsonTypes(f)}}
		array := slices.IndexFunc(f.Types, func(t *FieldType) bool { return t.Items != nil && len(t.Items.Types) > 0 })
		if array >= 0 {
			items := f.Types[array].Items
			item := bson.D{{Key: "bsonType", Value: jsonTypes(items)}}
			if len(f.Fields) > 0 && !slices.ContainsFunc(f.Types, func(t *FieldType) bool { return t.Name == "object" }) {
				item = append(item, rules(f.Fields, f.docs)[1:]...)
			}
			p = append(p, bson.E{Key: "items", Value: item})
		} else if len(f.Fields) > 0 {
			p = append(p, rules(f.Fields, f.docs)[1:]...)
		}
		properties = append(properties, bson.E{Key: f.Name, Value: p})
	}
	out := bson.D{{Key: "bsonType", Value: "object"}}
	if len(required) > 0 { // the server does not accept an empty list
		out = append(out, bson.E{Key: "required", Value: required})
	}
	return append(out, bson.E{Key: "properties", Value: properties})
}
