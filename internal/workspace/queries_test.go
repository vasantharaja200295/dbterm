package workspace

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestQueries(t *testing.T) {
	s := OpenStore(t.TempDir())
	add := func(name, filter string, at int) {
		t.Helper()
		if err := s.SaveQuery(SavedQuery{Name: name, Connection: "c", Collection: "shop.a", Fields: map[string]string{"filter": filter}, Time: time.Unix(int64(at), 0)}); err != nil {
			t.Fatal(err)
		}
	}
	add("mine", "{a: 1}", 1)
	for i := range maxRecentQueries + 5 {
		add("", strconv.Itoa(i), 10+i)
	}
	add("", "20", 100)
	all, err := s.Queries()
	if err != nil || len(all) != maxRecentQueries+1 || all[0].Fields["filter"] != "20" || all[len(all)-1].Name != "mine" {
		t.Fatalf("%d %+v %v", len(all), all[0], err)
	}
	if err := s.DeleteQuery(all[0].ID); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Queries(); len(again) != len(all)-1 {
		t.Error("the query is not deleted")
	}

	r := Relation{Connection: "c", Schema: "shop", From: "a", Field: "b", To: "c", ToField: "_id"}
	s.SaveRelation(r)
	r.Removed = true
	s.SaveRelation(r)
	if rs, err := s.Relations("c", "shop"); err != nil || len(rs) != 1 || !rs[0].Removed {
		t.Error(rs, err)
	}
	if rs, _ := s.Relations("c", "other"); len(rs) != 0 {
		t.Error(rs)
	}
	os.WriteFile(s.queriesPath(), []byte("{bad"), 0o600)
	if err := s.DeleteQuery("x"); err == nil {
		t.Error("a damaged file is replaced")
	}
}
