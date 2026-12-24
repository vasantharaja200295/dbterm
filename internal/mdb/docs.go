package mdb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Query is what the user asks for in the query bar.
type Query struct {
	Filter, Project, Sort, Collation, Hint bson.D
	Skip, Limit                            int64
	MaxTimeMS                              int64
}

func field(d bson.D, key string, v any) bson.D { return append(d, bson.E{Key: key, Value: v}) }

// find makes the command for the documents from offset, at most n. 0 means all.
func (q Query) find(coll string, offset, n int64) bson.D {
	cmd := bson.D{{Key: "find", Value: coll}, {Key: "filter", Value: orEmpty(q.Filter)}}
	for _, e := range []bson.E{{Key: "projection", Value: q.Project}, {Key: "sort", Value: q.Sort}, {Key: "collation", Value: q.Collation}, {Key: "hint", Value: q.Hint}} {
		if len(e.Value.(bson.D)) > 0 {
			cmd = append(cmd, e)
		}
	}
	if q.Skip+offset > 0 {
		cmd = field(cmd, "skip", q.Skip+offset)
	}
	if q.Limit > 0 && (n == 0 || q.Limit-offset < n) {
		n = max(q.Limit-offset, 0)
	}
	if n > 0 {
		cmd = field(cmd, "limit", n)
	}
	if q.MaxTimeMS > 0 {
		cmd = field(cmd, "maxTimeMS", q.MaxTimeMS)
	}
	return cmd
}

func orEmpty(d bson.D) bson.D {
	if d == nil {
		return bson.D{}
	}
	return d
}

// Find reads one page.
func (c *Client) Find(ctx context.Context, database, coll string, q Query, offset, n int64) ([]bson.D, error) {
	if q.Limit > 0 && offset >= q.Limit { // a limit of 0 would mean all
		return []bson.D{}, nil
	}
	docs, _, err := c.Read(ctx, database, q.find(coll, offset, n), int(n))
	return docs, err
}

// Count counts the documents of the query.
func (c *Client) Count(ctx context.Context, database, coll string, q Query) (int64, error) {
	if len(q.Filter) == 0 && q.Skip == 0 && len(q.Hint) == 0 {
		n, err := c.estimate(ctx, database, coll, q.MaxTimeMS)
		if q.Limit > 0 {
			n = min(n, q.Limit)
		}
		return n, err
	}
	stages := bson.A{bson.D{{Key: "$match", Value: orEmpty(q.Filter)}}}
	if q.Skip > 0 {
		stages = append(stages, bson.D{{Key: "$skip", Value: q.Skip}})
	}
	if q.Limit > 0 {
		stages = append(stages, bson.D{{Key: "$limit", Value: q.Limit}})
	}
	stages = append(stages, bson.D{{Key: "$count", Value: "n"}})
	docs, _, err := c.Read(ctx, database, aggregate(coll, stages, q), 1)
	if err != nil || len(docs) == 0 {
		return 0, err
	}
	n, _ := asFloat(Get(docs[0], "n"))
	return int64(n), nil
}

// aggregate makes the command. It takes the collation, hint and time of q.
func aggregate(coll string, stages bson.A, q Query) bson.D {
	cmd := bson.D{{Key: "aggregate", Value: coll}, {Key: "pipeline", Value: stages}, {Key: "cursor", Value: bson.D{}}}
	if !Writes(stages) {
		cmd = field(cmd, "allowDiskUse", true)
	}
	if len(q.Collation) > 0 {
		cmd = field(cmd, "collation", q.Collation)
	}
	if len(q.Hint) > 0 {
		cmd = field(cmd, "hint", q.Hint)
	}
	if q.MaxTimeMS > 0 {
		cmd = field(cmd, "maxTimeMS", q.MaxTimeMS)
	}
	return cmd
}

// Aggregate runs a pipeline and reads limit documents at most.
func (c *Client) Aggregate(ctx context.Context, database, coll string, stages bson.A, q Query, limit int) ([]bson.D, bool, error) {
	return c.ReadSome(ctx, database, aggregate(coll, stages, q), limit)
}

const (
	previewDocs = 10
	// PreviewInput is the number of documents that a slow stage gets in a
	// preview.
	PreviewInput = 100_000
	previewTime  = 60_000
)

// Preview runs the pipeline on a part of the documents, and never writes.
func (c *Client) Preview(ctx context.Context, database, coll string, stages bson.A, q Query) ([]bson.D, error) {
	if Writes(stages) {
		return nil, errors.New("This stage writes. It has no preview. Press ctrl+r to run the pipeline.")
	}
	var out bson.A
	limited := false
	for _, s := range stages {
		if d, _ := s.(bson.D); len(d) > 0 && !limited {
			switch d[0].Key {
			case "$group", "$bucket", "$bucketAuto", "$sortByCount", "$facet", "$setWindowFields", "$densify", "$fill":
				out, limited = append(out, bson.D{{Key: "$limit", Value: PreviewInput}}), true
			}
		}
		out = append(out, s)
	}
	out = append(out, bson.D{{Key: "$limit", Value: previewDocs}})
	if q.MaxTimeMS == 0 {
		q.MaxTimeMS = previewTime
	}
	docs, _, err := c.Aggregate(ctx, database, coll, out, q, previewDocs)
	return docs, err
}

// Sample reads n random documents of the filter.
func (c *Client) Sample(ctx context.Context, database, coll string, filter bson.D, n int) ([]bson.D, error) {
	stages := bson.A{}
	if len(filter) > 0 {
		stages = append(stages, bson.D{{Key: "$match", Value: filter}})
	}
	stages = append(stages, bson.D{{Key: "$sample", Value: bson.D{{Key: "size", Value: n}}}})
	docs, _, err := c.ReadSome(ctx, database, aggregate(coll, stages, Query{MaxTimeMS: previewTime}), n)
	return docs, err
}

// insertBatch is the number of documents in one command.
const insertBatch = 1000

// Insert adds documents, and gives an _id to each one without it. It returns
// the number that the server has. With ordered it stops at the first error.
func (c *Client) Insert(ctx context.Context, database, coll string, docs []bson.D, ordered bool) (int64, error) {
	return c.insert(ctx, database, coll, docs, ordered, nil)
}

func (c *Client) insert(ctx context.Context, database, coll string, docs []bson.D, ordered bool, options bson.D) (n int64, err error) {
	for len(docs) > 0 {
		batch := bson.A{}
		size := 0
		for len(batch) < min(insertBatch, len(docs)) {
			d := docs[len(batch)]
			if !has(d, "_id") {
				d = append(bson.D{{Key: "_id", Value: bson.NewObjectID()}}, d...)
			}
			raw, err := bson.Marshal(d)
			if err != nil {
				return n, err
			}
			if size += len(raw); size > 40<<20 && len(batch) > 0 { // a message has 48 MB at most
				break
			}
			batch = append(batch, bson.Raw(raw))
		}
		docs = docs[len(batch):]
		cmd := bson.D{{Key: "insert", Value: coll}, {Key: "documents", Value: batch}, {Key: "ordered", Value: ordered}}
		out, e := c.Command(ctx, database, append(cmd, options...))
		done, _ := asFloat(Get(out, "n"))
		n += int64(done)
		if e != nil {
			if err == nil {
				err = e
			}
			var some writeError
			if !errors.As(e, &some) {
				return n, err
			}
			if ordered {
				return n + int64(some.items[0]), err
			}
			n += int64(len(batch) - len(some.items))
		}
	}
	return n, err
}

// Document reads one document again.
func (c *Client) Document(ctx context.Context, database, coll string, id any) (bson.D, error) {
	docs, _, err := c.Read(ctx, database, bson.D{{Key: "find", Value: coll}, {Key: "filter", Value: byID(id)}, {Key: "limit", Value: 1}}, 1)
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return nil, errors.New("The document is deleted")
	}
	return docs[0], nil
}

func byID(id any) bson.D { return bson.D{{Key: "_id", Value: bson.D{{Key: "$eq", Value: id}}}} }

// unchanged selects the document only if it is still the same on the server.
func unchanged(old bson.D) bson.D {
	return bson.D{byID(Get(old, "_id"))[0],
		{Key: "$expr", Value: bson.D{{Key: "$eq", Value: bson.A{"$$ROOT", bson.D{{Key: "$literal", Value: old}}}}}}}
}

// simple compares strings exactly, also if the collection has a collation.
var simple = bson.D{{Key: "locale", Value: "simple"}}

// ErrConflict tells that a document changed after the user read it.
var ErrConflict = errors.New("The document changed or is deleted since you opened it. Nothing is written.")

// Replace writes the new document if the old one did not change.
func (c *Client) Replace(ctx context.Context, database, coll string, old, now bson.D) error {
	if !reflect.DeepEqual(Get(old, "_id"), Get(now, "_id")) {
		return errors.New("The _id of a document cannot change. Clone the document for a new _id.")
	}
	if !reflect.DeepEqual(secrets(old, "", nil), secrets(now, "", nil)) {
		return errors.New("The document has encrypted values. dbterm cannot change them.")
	}
	var u any = now
	if slices.ContainsFunc(now, func(e bson.E) bool { return strings.HasPrefix(e.Key, "$") }) { // it would be an operator
		u = bson.A{bson.D{{Key: "$replaceWith", Value: bson.D{{Key: "$literal", Value: now}}}}}
	}
	out, err := c.Command(ctx, database, bson.D{{Key: "update", Value: coll}, {Key: "updates", Value: bson.A{
		bson.D{{Key: "q", Value: unchanged(old)}, {Key: "u", Value: u}, {Key: "collation", Value: simple}}}}})
	return one(out, err)
}

// one checks that a command found its one document.
func one(out bson.D, err error) error {
	if err != nil {
		return err
	}
	if n, _ := asFloat(Get(out, "n")); n != 1 {
		return ErrConflict
	}
	return nil
}

// secrets finds the encrypted values with their paths.
func secrets(v any, path string, found map[string]any) map[string]any {
	switch v := v.(type) {
	case bson.D:
		for _, e := range v {
			found = secrets(e.Value, path+"."+e.Key, found)
		}
	case bson.A:
		for i, e := range v {
			found = secrets(e, fmt.Sprintf("%s.%d", path, i), found)
		}
	default:
		if Encrypted(v) {
			if found == nil {
				found = map[string]any{}
			}
			found[path] = v
		}
	}
	return found
}

// Delete deletes the document if it did not change.
func (c *Client) Delete(ctx context.Context, database, coll string, old bson.D) error {
	return one(c.Command(ctx, database, bson.D{{Key: "delete", Value: coll}, {Key: "deletes", Value: bson.A{
		bson.D{{Key: "q", Value: unchanged(old)}, {Key: "limit", Value: 1}, {Key: "collation", Value: simple}}}}}))
}

// UpdateMany changes all documents of the filter. update is a document with
// operators, or a pipeline.
func (c *Client) UpdateMany(ctx context.Context, database, coll string, filter bson.D, update any, q Query) (matched, modified int64, err error) {
	if d, ok := update.(bson.D); ok && (len(d) == 0 || !strings.HasPrefix(d[0].Key, "$")) {
		return 0, 0, errors.New("The update needs an operator such as $set")
	}
	u := bson.D{{Key: "q", Value: orEmpty(filter)}, {Key: "u", Value: update}, {Key: "multi", Value: true}}
	if len(q.Collation) > 0 {
		u = field(u, "collation", q.Collation)
	}
	out, err := c.Command(ctx, database, bson.D{{Key: "update", Value: coll}, {Key: "updates", Value: bson.A{u}}})
	n, _ := asFloat(Get(out, "n"))
	m, _ := asFloat(Get(out, "nModified"))
	return int64(n), int64(m), err
}

// DeleteMany deletes all documents of the filter.
func (c *Client) DeleteMany(ctx context.Context, database, coll string, filter bson.D, q Query) (int64, error) {
	d := bson.D{{Key: "q", Value: orEmpty(filter)}, {Key: "limit", Value: 0}}
	if len(q.Collation) > 0 {
		d = field(d, "collation", q.Collation)
	}
	out, err := c.Command(ctx, database, bson.D{{Key: "delete", Value: coll}, {Key: "deletes", Value: bson.A{d}}})
	n, _ := asFloat(Get(out, "n"))
	return int64(n), err
}

// Index is one index with its size and its use.
type Index struct {
	Name   string
	Keys   bson.D
	Unique bool
	Hidden bool
	Type   string // regular, text, wildcard, hashed, 2dsphere or clustered
	Props  []string
	Size   int64 // -1 if it is unknown
	Uses   int64 // -1 if it is unknown
	Since  time.Time
	Spec   bson.D
}

// Indexes returns the indexes of a collection.
func (c *Client) Indexes(ctx context.Context, database, coll string) ([]Index, error) {
	docs, _, err := c.Read(ctx, database, bson.D{{Key: "listIndexes", Value: coll}}, 0)
	if err != nil {
		return nil, err
	}
	var all []Index
	for _, d := range docs {
		x := Index{Size: -1, Uses: -1, Type: "regular", Spec: d}
		x.Name, _ = Get(d, "name").(string)
		x.Keys, _ = Get(d, "key").(bson.D)
		x.Unique, _ = Get(d, "unique").(bool)
		x.Hidden, _ = Get(d, "hidden").(bool)
		for _, k := range x.Keys {
			if s, ok := k.Value.(string); ok {
				x.Type = s
			} else if strings.HasSuffix(k.Key, "$**") {
				x.Type = "wildcard"
			}
		}
		for _, p := range []struct{ key, name string }{{"unique", "unique"}, {"prepareUnique", "prepareUnique"}, {"sparse", "sparse"}, {"hidden", "hidden"}, {"clustered", "clustered"}} {
			if on, _ := Get(d, p.key).(bool); on {
				x.Props = append(x.Props, p.name)
			}
		}
		if v := Get(d, "expireAfterSeconds"); v != nil {
			x.Props = append(x.Props, "TTL "+Text(v)+" s")
		}
		if v, ok := Get(d, "partialFilterExpression").(bson.D); ok {
			x.Props = append(x.Props, "partial "+Line(v))
		}
		if v, ok := Get(d, "collation").(bson.D); ok {
			x.Props = append(x.Props, "collation "+Text(Get(v, "locale")))
		}
		all = append(all, x)
	}
	// These two need more rights, so an error only leaves the values out.
	if stats, _, err := c.Read(ctx, database, aggregate(coll, bson.A{bson.D{{Key: "$indexStats", Value: bson.D{}}}}, Query{}), 0); err == nil {
		for _, s := range stats {
			use, _ := Get(s, "accesses").(bson.D)
			ops, _ := asFloat(Get(use, "ops"))
			since, _ := Get(use, "since").(bson.DateTime)
			for i := range all {
				if all[i].Name == Get(s, "name") {
					all[i].Uses, all[i].Since = max(all[i].Uses, 0)+int64(ops), since.Time()
					if building, _ := Get(s, "building").(bool); building {
						all[i].Props = append(all[i].Props, "building")
					}
				}
			}
		}
	}
	if stats, err := c.Stats(ctx, database, coll); err == nil {
		sizes, _ := Get(stats, "indexSizes").(bson.D)
		for i := range all {
			if n, ok := asFloat(Get(sizes, all[i].Name)); ok {
				all[i].Size = int64(n)
			}
		}
	}
	return all, nil
}

// Stats returns the storage numbers of a collection.
func (c *Client) Stats(ctx context.Context, database, coll string) (bson.D, error) {
	return c.Command(ctx, database, bson.D{{Key: "collStats", Value: coll}})
}

// CreateIndex makes an index. If options has no name, the name comes from the
// keys, as in the shell.
func (c *Client) CreateIndex(ctx context.Context, database, coll string, keys, options bson.D) error {
	if len(keys) == 0 {
		return errors.New("The index needs a field")
	}
	spec := bson.D{{Key: "key", Value: keys}}
	if !has(options, "name") {
		spec = field(spec, "name", indexName(keys))
	}
	_, err := c.Command(ctx, database, bson.D{{Key: "createIndexes", Value: coll}, {Key: "indexes", Value: bson.A{append(spec, options...)}}})
	return err
}

func indexName(keys bson.D) string {
	var parts []string
	for _, k := range keys {
		parts = append(parts, k.Key, Text(k.Value))
	}
	return strings.Join(parts, "_")
}

// DropIndex deletes an index.
func (c *Client) DropIndex(ctx context.Context, database, coll, name string) error {
	if name == "*" { // this would mean all indexes
		return errors.New("The index name is not valid")
	}
	_, err := c.Command(ctx, database, bson.D{{Key: "dropIndexes", Value: coll}, {Key: "index", Value: name}})
	return err
}

// HideIndex hides an index from the planner, or shows it again.
func (c *Client) HideIndex(ctx context.Context, database, coll, name string, hidden bool) error {
	_, err := c.Command(ctx, database, bson.D{{Key: "collMod", Value: coll},
		{Key: "index", Value: bson.D{{Key: "name", Value: name}, {Key: "hidden", Value: hidden}}}})
	return err
}

// Validation is the rule of a collection.
type Validation struct {
	Rules         bson.D
	Level, Action string
}

// Validation reads the rule. It is empty if there is none.
func (c *Client) Validation(ctx context.Context, database, coll string) (Validation, error) {
	v := Validation{Level: "strict", Action: "error"}
	list, err := c.Collections(ctx, database)
	if err != nil {
		return v, err
	}
	i := slices.IndexFunc(list, func(l Collection) bool { return l.Name == coll })
	if i < 0 {
		return v, fmt.Errorf("The collection %s does not exist", coll)
	}
	o := list[i].Options
	v.Rules, _ = Get(o, "validator").(bson.D)
	if s, ok := Get(o, "validationLevel").(string); ok {
		v.Level = s
	}
	if s, ok := Get(o, "validationAction").(string); ok {
		v.Action = s
	}
	return v, nil
}

// SetValidation writes the rule.
func (c *Client) SetValidation(ctx context.Context, database, coll string, v Validation) error {
	_, err := c.Command(ctx, database, bson.D{{Key: "collMod", Value: coll}, {Key: "validator", Value: orEmpty(v.Rules)},
		{Key: "validationLevel", Value: v.Level}, {Key: "validationAction", Value: v.Action}})
	return err
}

// CheckRules finds one document that passes the rule and one that fails, and
// counts the ones that fail.
func (c *Client) CheckRules(ctx context.Context, database, coll string, rules bson.D) (good, bad bson.D, failed int64, err error) {
	limit := Query{MaxTimeMS: 20_000}
	first := func(filter bson.D) (bson.D, error) {
		limit.Filter = filter
		docs, err := c.Find(ctx, database, coll, limit, 0, 1)
		if err != nil || len(docs) == 0 {
			return nil, err
		}
		return docs[0], nil
	}
	fails := bson.D{{Key: "$nor", Value: bson.A{rules}}}
	if good, err = first(rules); err != nil {
		return
	}
	if bad, err = first(fails); err != nil || bad == nil {
		return
	}
	limit.Filter = fails
	failed, err = c.Count(ctx, database, coll, limit)
	return
}

// CreateCollection makes a collection. options can make it capped, clustered,
// a time series, or a view.
func (c *Client) CreateCollection(ctx context.Context, database, coll string, options bson.D) error {
	_, err := c.Command(ctx, database, append(bson.D{{Key: "create", Value: coll}}, options...))
	return err
}

// Drop deletes a collection or a view.
func (c *Client) Drop(ctx context.Context, database, coll string) error {
	_, err := c.Command(ctx, database, bson.D{{Key: "drop", Value: coll}})
	return err
}

// DropDatabase deletes a database with all its collections.
func (c *Client) DropDatabase(ctx context.Context, database string) error {
	if System(database) {
		return errors.New("The server needs this database")
	}
	_, err := c.Command(ctx, database, bson.D{{Key: "dropDatabase", Value: 1}})
	return err
}

// Rename gives a collection a new name in the same database.
func (c *Client) Rename(ctx context.Context, database, from, to string) error {
	_, err := c.Command(ctx, "admin", bson.D{{Key: "renameCollection", Value: database + "." + from}, {Key: "to", Value: database + "." + to}})
	return err
}

// Explain returns the plan of a query or of a pipeline with its numbers.
func (c *Client) Explain(ctx context.Context, database, coll string, stages bson.A, q Query) (bson.D, error) {
	cmd := q.find(coll, 0, 0)
	if stages != nil {
		if Writes(stages) { // do not take a risk with a stage that writes
			return nil, errors.New("The app does not explain a pipeline with $out or $merge")
		}
		cmd = aggregate(coll, stages, q)
	}
	return c.Command(ctx, database, bson.D{{Key: "explain", Value: cmd}, {Key: "verbosity", Value: "executionStats"}})
}
