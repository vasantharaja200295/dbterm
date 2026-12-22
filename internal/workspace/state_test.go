package workspace

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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
