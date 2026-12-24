package mdb

import (
	"context"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
)

const (
	relationSample = 100
	relationValues = 5
	relationChecks = 1500
)

// Relations adds the fields and the likely foreign keys to the collections. A
// field is a foreign key if its values are the _id of documents in a different
// collection. MongoDB does not store such relations.
func (c *Client) Relations(ctx context.Context, tables []db.Table) error {
	type found struct {
		fields []*Field
		idType string
	}
	all := make([]found, len(tables))
	for i, t := range tables {
		docs, err := c.Sample(ctx, t.Schema, t.Name, nil, relationSample)
		if err != nil {
			return err
		}
		var walk func(fs []*Field)
		walk = func(fs []*Field) {
			for _, f := range fs {
				all[i].fields = append(all[i].fields, f)
				if f.Path == "_id" && len(f.Types) > 0 {
					all[i].idType = f.Types[0].Name
				}
				walk(f.Fields)
			}
		}
		s := Analyze(docs)
		walk(s.Fields)
		tables[i].Columns, tables[i].ForeignKeys = nil, nil
		for _, f := range s.Fields {
			tables[i].Columns = append(tables[i].Columns, columns(f)...)
		}
	}
	checks := 0
	for i := range tables {
		for _, f := range all[i].fields {
			values, kind := refValues(f)
			if len(values) == 0 {
				continue
			}
			for j, to := range tables {
				if to.View || to.Schema != tables[i].Schema || all[j].idType != kind || f.Path == "_id" && i == j {
					continue
				}
				// Two collections can both have the _id 1, so for a simple type
				// the name must also agree.
				if kind != "objectId" && kind != "binData" && !nameMatches(f.Name, to.Name) || f.Path == "_id" && !nameMatches(tables[i].Name, to.Name) {
					continue
				}
				if checks++; checks > relationChecks {
					return nil
				}
				docs, _, err := c.Read(ctx, to.Schema, bson.D{{Key: "find", Value: to.Name}, {Key: "filter", Value: bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: values}}}}},
					{Key: "projection", Value: bson.D{{Key: "_id", Value: 1}}}, {Key: "maxTimeMS", Value: 5000}}, 0)
				if err != nil {
					return err
				}
				if len(docs) == len(values) {
					tables[i].ForeignKeys = append(tables[i].ForeignKeys, db.ForeignKey{Columns: []string{f.Path}, RefTable: to.Name, RefColumns: []string{"_id"}})
					break
				}
			}
		}
	}
	return nil
}

// refValues returns some different values of the field, or of its array, and
// their type.
func refValues(f *Field) (bson.A, string) {
	for _, t := range f.Types {
		if t.Items != nil && len(t.Items.Types) > 0 {
			t = t.Items.Types[0]
		}
		switch t.Name {
		case "objectId", "binData", "string", "int", "long":
			var out bson.A
			for _, v := range t.Values {
				if len(out) < relationValues && !slices.ContainsFunc(out, func(o any) bool { return scalar(o) == scalar(v) }) {
					out = append(out, v)
				}
			}
			return out, t.Name
		}
	}
	return nil, ""
}

// nameMatches tells if a field such as userId or user_ids names the collection
// users.
func nameMatches(field, coll string) bool {
	clean := func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(s), "_", ""), "-", "")
	}
	field, coll = clean(field), clean(coll)
	for _, end := range []string{"ids", "id", "refs", "ref"} {
		if s, ok := strings.CutSuffix(field, end); ok && s != "" {
			field = s
			break
		}
	}
	one := func(s string) string {
		if t, ok := strings.CutSuffix(s, "ies"); ok {
			return t + "y"
		}
		for _, end := range []string{"ses", "xes", "ches"} {
			if strings.HasSuffix(s, end) {
				return strings.TrimSuffix(s, "es")
			}
		}
		return strings.TrimSuffix(s, "s")
	}
	return field != "" && one(field) == one(coll)
}
