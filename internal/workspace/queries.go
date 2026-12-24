package workspace

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// SavedQuery is a query or a pipeline of a MongoDB collection. Without a name
// it is a recent one.
type SavedQuery struct {
	ID         string            `json:"id"`
	Name       string            `json:"name,omitempty"`
	Connection string            `json:"connection"`
	Collection string            `json:"collection"` // with the database
	Fields     map[string]string `json:"fields,omitempty"`
	Stages     []SavedStage      `json:"stages,omitempty"`
	Time       time.Time         `json:"time"`
}

// SavedStage is one stage of a pipeline.
type SavedStage struct {
	Operator string `json:"operator"`
	Body     string `json:"body"`
	Off      bool   `json:"off,omitempty"`
}

// Relation is a line that the user added to a diagram, or removed from it.
type Relation struct {
	Connection string `json:"connection"`
	Schema     string `json:"schema"`
	From       string `json:"from"`
	Field      string `json:"field"`
	To         string `json:"to"`
	ToField    string `json:"to_field"`
	Removed    bool   `json:"removed,omitempty"`
}

type queriesFile struct {
	Queries   []SavedQuery `json:"queries"`
	Relations []Relation   `json:"relations,omitempty"`
}

// maxRecentQueries is the number of recent queries of one collection.
const maxRecentQueries = 30

func (s *Store) queriesPath() string { return filepath.Join(s.dir, "mongodb.json") }

func (s *Store) readQueries() (queriesFile, error) {
	var f queriesFile
	data, err := os.ReadFile(s.queriesPath())
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	return f, json.Unmarshal(data, &f)
}

// change reads the file, changes it and writes it. A damaged file stays as it
// is, so that the user can repair it.
func (s *Store) change(f func(*queriesFile)) error {
	q, err := s.readQueries()
	if err != nil {
		return err
	}
	f(&q)
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	return Replace(s.queriesPath(), 0o600, func(w io.Writer) error {
		e := json.NewEncoder(w)
		e.SetIndent("", " ")
		return e.Encode(q)
	})
}

// Queries returns the saved and the recent queries, the newest first.
func (s *Store) Queries() ([]SavedQuery, error) {
	f, err := s.readQueries()
	slices.SortStableFunc(f.Queries, func(a, b SavedQuery) int { return b.Time.Compare(a.Time) })
	return f.Queries, err
}

// SaveQuery adds a query. A recent one that is the same goes away, and also the
// oldest ones.
func (s *Store) SaveQuery(q SavedQuery) error {
	q.ID = rand.Text()
	return s.change(func(f *queriesFile) {
		mine := func(o SavedQuery) bool {
			return o.Name == "" && o.Connection == q.Connection && o.Collection == q.Collection && (len(o.Stages) > 0) == (len(q.Stages) > 0)
		}
		if q.Name == "" {
			f.Queries = slices.DeleteFunc(f.Queries, func(o SavedQuery) bool {
				a, b := o, q
				a.ID, b.ID, a.Time, b.Time = "", "", time.Time{}, time.Time{}
				x, _ := json.Marshal(a)
				y, _ := json.Marshal(b)
				return string(x) == string(y)
			})
		}
		f.Queries = append(f.Queries, q)
		n := 0
		for i := len(f.Queries) - 1; i >= 0; i-- {
			if mine(f.Queries[i]) {
				if n++; n > maxRecentQueries {
					f.Queries = slices.Delete(f.Queries, i, i+1)
				}
			}
		}
	})
}

// DeleteQuery removes a query.
func (s *Store) DeleteQuery(id string) error {
	return s.change(func(f *queriesFile) {
		f.Queries = slices.DeleteFunc(f.Queries, func(q SavedQuery) bool { return q.ID == id })
	})
}

// Relations returns the changes of the user to the diagram of a schema.
func (s *Store) Relations(connection, schema string) ([]Relation, error) {
	f, err := s.readQueries()
	return slices.DeleteFunc(f.Relations, func(r Relation) bool { return r.Connection != connection || r.Schema != schema }), err
}

// SaveRelation adds a change. It takes the place of an older one for the same
// line.
func (s *Store) SaveRelation(r Relation) error {
	return s.change(func(f *queriesFile) {
		f.Relations = slices.DeleteFunc(f.Relations, func(o Relation) bool {
			o.Removed = r.Removed
			return o == r
		})
		f.Relations = append(f.Relations, r)
	})
}
