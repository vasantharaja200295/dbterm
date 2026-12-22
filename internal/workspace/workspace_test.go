package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// config writes a workspace.toml and returns the root.
func config(t *testing.T, content string) string {
	t.Helper()
	return filepath.Dir(filepath.Dir(put(t, ".dbterm/workspace.toml", content)))
}

func TestLoadWithoutFile(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	w, err := Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if w.MaxRows != 1000 || len(w.Connections) != 0 || !filepath.IsAbs(w.Root) {
		t.Errorf("%+v", w)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("created %v", entries)
	}
}

func TestSaveThenLoad(t *testing.T) {
	w := &Workspace{Root: t.TempDir(), Default: "shop", MaxRows: 50, Connections: []Connection{
		{Name: "shop", Driver: "postgres", Host: "localhost", Port: 5432, User: "app", Database: "shop", TLS: "prefer", ReadOnly: true},
		{Name: "my", Driver: "mysql", Host: "db"},
		{Name: "local", Driver: "sqlite", Path: "data/app.db"},
	}}
	for range 2 { // the second Save replaces the file
		if err := w.Save(); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Load(w.Root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, w) {
		t.Errorf("got %+v want %+v", got, w)
	}
	text := read(t, filepath.Join(w.Root, ".dbterm", "workspace.toml"))
	if !strings.Contains(text, "[[connection]]") || !strings.Contains(text, "max_rows = 50") || strings.Contains(text, "port = 0") {
		t.Error(text)
	}
	if c, ok := got.Find("local"); !ok || c.Path != "data/app.db" {
		t.Error(c, ok)
	}
	if _, ok := got.Find("no"); ok {
		t.Error("found")
	}

	w.Default = "no"
	if err := w.Save(); err == nil {
		t.Error("Save wrote a file that Load cannot read")
	}
}

func TestLoadDefaultsMaxRows(t *testing.T) {
	w, err := Load(config(t, "[[connection]]\nname = \"a\"\ndriver = \"sqlite\"\n"))
	if err != nil || w.MaxRows != 1000 {
		t.Fatal(w, err)
	}
}

func TestLoadErrors(t *testing.T) {
	conn := "[[connection]]\nname = \"a\"\ndriver = \"sqlite\"\n"
	for _, tc := range []struct{ name, in, want string }{
		{"syntax", "max_rows = 5\nx = = 1\n", "line 2"},
		{"driver", "[[connection]]\nname = \"pg\"\ndriver = \"oracle\"\n", `"pg"`},
		{"duplicate", conn + conn, `"a"`},
		{"unknown key", "max_row = 5\n", "max_row"},
		{"unknown connection key", conn + "pasword = \"s3cret\"\n", "pasword"},
		{"max_rows", "max_rows = 0\n", "max_rows"},
		{"empty name", "[[connection]]\ndriver = \"sqlite\"\n", "name"},
		{"default", "default = \"b\"\n" + conn, `"b"`},
	} {
		_, err := Load(config(t, tc.in))
		if err == nil {
			t.Errorf("%s: no error", tc.name)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, "workspace.toml") || !strings.Contains(msg, tc.want) || strings.Contains(msg, "s3cret") {
			t.Errorf("%s: %s", tc.name, msg)
		}
	}
}

func TestSQLFiles(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{
		"b.sql", "a.sql", "a/z.sql", "reports/a.SQL", "notes.txt",
		".git/x.sql", "node_modules/x.sql", "a/.hidden/x.sql", "a/node_modules/x.sql", "dir.sql/in.txt",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := (&Workspace{Root: root}).SQLFiles()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.sql", "a/z.sql", "b.sql", "reports/a.SQL"}; !slices.Equal(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
	if _, err := (&Workspace{Root: filepath.Join(root, "no")}).SQLFiles(); err == nil {
		t.Error("no error for a missing root")
	}
}

func TestResolveArg(t *testing.T) {
	dir := t.TempDir()
	cwd := t.TempDir()
	t.Chdir(cwd)
	cwd, _ = os.Getwd()
	for name, content := range map[string]string{
		"q.SQL": "select 1", "app.db": "SQLite format 3\x00rest", "other.txt": "SQLite format", "empty.db": "",
	} {
		os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
	}
	in := func(name string) string { return filepath.Join(dir, name) }
	for _, tc := range []struct{ arg, root, file, db string }{
		{"", cwd, "", ""},
		{dir, dir, "", ""},
		{".", cwd, "", ""},
		{in("q.SQL"), dir, in("q.SQL"), ""},
		{in("app.db"), cwd, "", in("app.db")},
	} {
		root, file, db, err := ResolveArg(tc.arg)
		if err != nil || root != tc.root || file != tc.file || db != tc.db {
			t.Errorf("%q: got %q %q %q %v", tc.arg, root, file, db, err)
		}
	}
	for _, name := range []string{"missing", "missing.sql", "other.txt", "empty.db"} {
		if _, _, _, err := ResolveArg(in(name)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, _, err := ResolveArg(in("missing")); !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
}
