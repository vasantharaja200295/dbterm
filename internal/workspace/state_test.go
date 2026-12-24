package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var sample = State{OpenFiles: []string{"a.sql", "dir/b.sql"}, Active: 1,
	Cursors: map[string]int{"dir/b.sql": 4}, Conns: map[string]string{"a.sql": "local"}}

func TestStateRoundTrip(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "dbterm"), t.TempDir()
	if got := OpenStore(dir).Load(root); !reflect.DeepEqual(got, State{}) {
		t.Error(got)
	}
	if err := OpenStore(dir).Save(root, sample); err != nil {
		t.Fatal(err)
	}
	if got := OpenStore(dir).Load(root); !reflect.DeepEqual(got, sample) {
		t.Errorf("%+v", got)
	}
}

func TestStateDamaged(t *testing.T) {
	for _, bad := range []string{"{", "", `{"workspaces": 5}`} {
		dir, root := t.TempDir(), t.TempDir()
		path := filepath.Join(dir, "state.json")
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		s := OpenStore(dir)
		if got := s.Load(root); !reflect.DeepEqual(got, State{}) {
			t.Error(got)
		}
		if data, err := os.ReadFile(path + ".bad"); err != nil || string(data) != bad {
			t.Errorf("%q: %q %v", bad, data, err)
		}
		if err := s.Save(root, sample); err != nil {
			t.Error(err)
		}
	}
}

// A file that the app cannot read for a different reason stays as it is.
func TestStateUnreadable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	s := OpenStore(dir)
	// The error of the write is different: the app must give the read error.
	_, want := os.ReadFile(path)
	if err := s.Save(t.TempDir(), sample); err == nil || err.Error() != want.Error() {
		t.Error(err, "want", want)
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Error("replaced", err)
	}
}

func TestStateRoots(t *testing.T) {
	dir, base := t.TempDir(), t.TempDir()
	one, two := OpenStore(dir), OpenStore(dir)
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	if err := one.Save(a, sample); err != nil {
		t.Fatal(err)
	}
	if err := two.Save(b, State{OpenFiles: []string{"b.sql"}}); err != nil {
		t.Fatal(err)
	}
	if got := one.Load(a); !reflect.DeepEqual(got, sample) {
		t.Error(got)
	}
	if got := one.Recent(); !reflect.DeepEqual(got, []string{b, a}) {
		t.Error(got)
	}
	// A visit puts the root first and keeps its state.
	if err := one.Visit(a); err != nil {
		t.Fatal(err)
	}
	if got := one.Recent(); !reflect.DeepEqual(got, []string{a, b}) || !reflect.DeepEqual(one.Load(a), sample) {
		t.Error(got)
	}
	for i := range 25 {
		if err := one.Visit(filepath.Join(base, strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	if got := one.Recent(); len(got) != 20 || got[0] != filepath.Join(base, "24") {
		t.Error(len(got), got)
	}
}

func TestStateRootCase(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows ignores the letter case")
	}
	s, root := OpenStore(t.TempDir()), filepath.Join(t.TempDir(), "Shop")
	if err := s.Save(root, sample); err != nil {
		t.Fatal(err)
	}
	other := strings.ToUpper(root)
	if got := s.Load(other); !reflect.DeepEqual(got, sample) {
		t.Error(got)
	}
	if err := s.Visit(other); err != nil || len(s.Recent()) != 1 {
		t.Error(s.Recent(), err)
	}
	if err := s.AddHistory(root, HistoryEntry{SQL: "x"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.History(other, 10); len(got) != 1 || err != nil {
		t.Error(got, err)
	}
}

func TestHistory(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	s := OpenStore(dir)
	if got, err := s.History(root, 10); len(got) != 0 || err != nil {
		t.Fatal(got, err)
	}
	first := HistoryEntry{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Conn: "local",
		SQL: "SELECT '<a>'\n\t, 2", Millis: 7}
	add := func(e HistoryEntry) {
		t.Helper()
		if err := s.AddHistory(root, e); err != nil {
			t.Fatal(err)
		}
	}
	add(first)
	files, err := filepath.Glob(filepath.Join(dir, "history", "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	f, err := os.OpenFile(files[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{damaged\n")
	f.Close()
	add(HistoryEntry{SQL: "two", Error: "bad"})
	add(HistoryEntry{SQL: strings.Repeat("x", 1<<20+1)}) // too large: no entry
	add(HistoryEntry{SQL: "three"})
	got, err := s.History(root, 10)
	if err != nil || len(got) != 3 || got[0].SQL != "three" || got[1].Error != "bad" || !reflect.DeepEqual(got[2], first) {
		t.Errorf("%+v %v", got, err)
	}
	if got, _ = s.History(root, 2); len(got) != 2 || got[1].SQL != "two" {
		t.Errorf("%+v", got)
	}
	if got, _ = s.History(t.TempDir(), 10); len(got) != 0 {
		t.Error("another root", got)
	}
}

// A write that stopped before the newline must not damage the next entry.
func TestHistoryAfterTornLine(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	s := OpenStore(dir)
	add := func(sql string) {
		t.Helper()
		if err := s.AddHistory(root, HistoryEntry{SQL: sql}); err != nil {
			t.Fatal(err)
		}
	}
	add("one")
	files, _ := filepath.Glob(filepath.Join(dir, "history", "*.jsonl"))
	f, err := os.OpenFile(files[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"sql":"to`)
	f.Close()
	add("two")
	add("three")
	got, err := s.History(root, 10)
	if err != nil || len(got) != 3 || got[1].SQL != "two" || got[2].SQL != "one" {
		t.Errorf("%+v %v", got, err)
	}
	if data, _ := os.ReadFile(files[0]); strings.Contains(string(data), "\n\n") {
		t.Errorf("empty lines: %q", data)
	}
}

func TestStateModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no file modes")
	}
	dir, root := filepath.Join(t.TempDir(), "dbterm"), t.TempDir()
	s := OpenStore(dir)
	if err := s.Save(root, sample); err != nil {
		t.Fatal(err)
	}
	if err := s.AddHistory(root, HistoryEntry{SQL: "x"}); err != nil {
		t.Fatal(err)
	}
	history, _ := filepath.Glob(filepath.Join(dir, "history", "*"))
	for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, "history"): 0o700,
		filepath.Join(dir, "state.json"): 0o600, history[0]: 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Error(path, info.Mode(), err)
		}
	}
}

// Two windows have the same temporary tabs. No window can remove the text of the
// other one.
func TestSaveTemps(t *testing.T) {
	s := OpenStore(t.TempDir())
	texts := func(want ...string) {
		t.Helper()
		var got []string
		for _, temp := range s.Temps() {
			got = append(got, temp.Text)
		}
		if !slices.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	save := func(was, now []TempFile) {
		t.Helper()
		if err := s.SaveTemps(was, now); err != nil {
			t.Fatal(err)
		}
	}
	a := TempFile{ID: "a", Name: "untitled-1", Text: "a"}
	b := TempFile{ID: "b", Name: "untitled-1", Text: "b"}
	save(nil, []TempFile{a})
	save(nil, []TempFile{b}) // a window that did not see a
	texts("a", "b")
	both := s.Temps()

	a2, a3 := a, a
	a2.Text, a3.Text = "a2", "a3"
	save(both, []TempFile{a2, b})
	save(both, []TempFile{a, b}) // the other window changed nothing
	texts("a2", "b")
	now := []TempFile{a3, b} // it changed the same tab
	save(both, now)
	texts("a2", "b", "a3")
	if now[0].ID == "a" {
		t.Error("two tabs have one ID")
	}
	save(both, []TempFile{b}) // it closes a, which has new text
	texts("a2", "b", "a3")
	save(s.Temps(), []TempFile{a2, now[0]})
	texts("a2", "a3")
	save([]TempFile{b}, []TempFile{b}) // a closed tab does not come back
	texts("a2", "a3")
	if err := s.Save(t.TempDir(), sample); err != nil {
		t.Fatal(err)
	}
	texts("a2", "a3")
}

func TestImportConnections(t *testing.T) {
	one, two := filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")
	file := func(root, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, ".dbterm"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(OldFile(root), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oneText := "default = \"db\"\nmax_rows = 7\n[[connection]]\nname = \"db\"\ndriver = \"sqlite\"\npath = \"a.db\"\n"
	same := "[[connection]]\nname = \"pg\"\ndriver = \"postgres\"\nhost = \"h\"\n"
	file(one, oneText+same)
	file(two, "default = \"db\"\n[[connection]]\nname = \"db\"\ndriver = \"sqlite\"\npath = \"a.db\"\n"+same)
	dir := t.TempDir()
	state, _ := json.Marshal(map[string]any{"workspaces": []map[string]any{{"root": two, "connections": map[string]string{"q.sql": "db", "p.sql": "pg", "untitled-1": "db"},
		"temp": []map[string]any{{"name": "untitled-1", "text": "SELECT 1"}, {"name": "untitled-2", "text": "SELECT 2"}}}}})
	if err := os.WriteFile(filepath.Join(dir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	s := OpenStore(dir)
	text, err := s.ImportConnections(one)
	if err != nil || !strings.Contains(text, "db (two)") {
		t.Fatal(text, err)
	}
	w, err := Load(one, s.ConnectionsFile())
	if err != nil {
		t.Fatal(err)
	}
	want := []Connection{{Name: "db", Driver: "sqlite", Path: filepath.Join(one, "a.db")}, {Name: "pg", Driver: "postgres", Host: "h"},
		{Name: "db (two)", Driver: "sqlite", Path: filepath.Join(two, "a.db")}}
	if !reflect.DeepEqual(w.Connections, want) || w.Default != "db" || w.MaxRows != 7 {
		t.Errorf("%+v", w)
	}
	// The files of the second workspace do not go to a database of the first one.
	got := s.Load(two)
	if got.Default != "db (two)" || !reflect.DeepEqual(got.Conns, map[string]string{"q.sql": "db (two)", "p.sql": "pg"}) {
		t.Errorf("%+v", got)
	}
	temps := s.Temps()
	if len(temps) != 2 || temps[0].Conn != "db (two)" || temps[1].Conn != "db (two)" || temps[0].ID == "" || temps[0].ID == temps[1].ID {
		t.Errorf("%+v", temps)
	}
	if b, _ := os.ReadFile(OldFile(one)); string(b) != oneText+same {
		t.Error("the old file changed")
	}
	// It runs one time only.
	file(one, same)
	if text, err = s.ImportConnections(one); text != "" || err != nil {
		t.Error(text, err)
	}

	// A file that is not valid stops nothing, and the user sees its path.
	s = OpenStore(t.TempDir())
	file(two, "nonsense")
	if text, err = s.ImportConnections(two); err != nil || !strings.Contains(text, OldFile(two)) {
		t.Error(text, err)
	}
	if _, err := os.Stat(s.ConnectionsFile()); err == nil {
		t.Error("an empty file")
	}
}

// Two folders can have the same connection with different names.
func TestImportSameSettings(t *testing.T) {
	s := OpenStore(t.TempDir())
	one, two := t.TempDir(), t.TempDir()
	for root, name := range map[string]string{one: "Local-DB", two: "Local DB"} {
		path := OldFile(root)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		text := "default = \"" + name + "\"\n[[connection]]\nname = \"" + name + "\"\ndriver = \"postgres\"\nuser = \"u\"\ndatabase = \"d\"\n"
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.Save(root, State{Conns: map[string]string{"a.sql": name}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ImportConnections(one); err != nil {
		t.Fatal(err)
	}
	w, err := Load(two, s.ConnectionsFile())
	if err != nil || len(w.Connections) != 1 || w.Connections[0].Name != "Local-DB" {
		t.Fatal(w, err)
	}
	if state := s.Load(two); state.Conns["a.sql"] != "Local-DB" || state.Default != "" {
		t.Errorf("%+v", state)
	}
}
