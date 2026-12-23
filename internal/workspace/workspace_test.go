package workspace

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// config writes a workspace.toml and returns the root.
func config(t *testing.T, content string) string {
	t.Helper()
	return filepath.Dir(filepath.Dir(put(t, ".dbterm/workspace.toml", content)))
}

func TestLoadWithoutFile(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	w, err := loadOld(".")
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
	root := t.TempDir()
	w := &Workspace{Root: root, path: OldFile(root), Default: "shop", MaxRows: 50, Connections: []Connection{
		{Name: "shop", Driver: "postgres", Host: "localhost", Port: 5432, User: "app", Database: "shop", TLS: "prefer", ReadOnly: true},
		{Name: "my", Driver: "mysql", Host: "db"},
		{Name: "local", Driver: "sqlite", Path: "data/app.db"},
	}}
	for range 2 { // the second Save replaces the file
		if err := w.Save(); err != nil {
			t.Fatal(err)
		}
	}
	got, err := loadOld(w.Root)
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
	w, err := loadOld(config(t, "[[connection]]\nname = \"a\"\ndriver = \"sqlite\"\n"))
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
		_, err := loadOld(config(t, tc.in))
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

// A folder that the app cannot read does not hide the other files.
func TestSQLFilesSkipsBadFolder(t *testing.T) {
	for _, cause := range []error{fs.ErrNotExist, errors.New("The device is not ready"), fs.ErrPermission} {
		files := fstest.MapFS{"a.sql": {}, "bad/b.sql": {}, "c/d.sql": {}, "z.sql": {}}
		got, err := sqlFiles("root", badFolder{files, "bad", cause})
		if want := []string{"a.sql", "c/d.sql", "z.sql"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%v: got %q %v, want %q", cause, got, err, want)
		}
		if _, err := sqlFiles("root", badFolder{files, ".", cause}); !errors.Is(err, cause) {
			t.Errorf("root: %v", err)
		}
	}
}

// badFolder gives an error for one folder.
type badFolder struct {
	fstest.MapFS
	name  string
	cause error
}

func (b badFolder) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == b.name {
		return nil, &fs.PathError{Op: "open", Path: name, Err: b.cause}
	}
	return b.MapFS.ReadDir(name)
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

// linkDir makes link point to the folder target. On Windows it makes a
// junction, which needs no special privilege.
func linkDir(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestSQLFilesRootIsLink(t *testing.T) {
	target := filepath.Dir(put(t, "a.sql", ""))
	os.MkdirAll(filepath.Join(target, "sub"), 0o755)
	os.WriteFile(filepath.Join(target, "sub", "b.sql"), nil, 0o644)
	link := filepath.Join(t.TempDir(), "link")
	linkDir(t, target, link)
	got, err := (&Workspace{Root: link}).SQLFiles()
	if want := []string{"a.sql", "sub/b.sql"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v %v want %v", got, err, want)
	}
	if _, err := (&Workspace{Root: filepath.Join(target, "a.sql")}).SQLFiles(); err == nil {
		t.Error("no error for a root that is a file")
	}
}

func TestLoadErrorsHaveNoValues(t *testing.T) {
	conn := "[[connection]]\nname = \"a\"\ndriver = \"sqlite\"\n"
	for _, in := range []string{
		conn + "password = hunter2\n",
		conn + "password = \"hunter2\n",
		conn + "password = 'hunter2' x\n",
		conn + "password = \"\\qhunter2\"\n",
		conn + "password = 31337hunter2\n",
		conn + "password = \"hunter2\"\n",
		conn + "port = \"hunter2\"\n",
		conn + "read_only = \"hunter2\"\n",
		conn + "port = 99999999999999999999\n",
		"max_rows = \"hunter2\"\n",
		"default = [\"hunter2\"]\n",
		"connection = \"hunter2\"\n",
	} {
		_, err := loadOld(config(t, in))
		if err == nil {
			t.Errorf("%q: no error", in)
			continue
		}
		t.Log(err)
		for _, secret := range []string{"hunter", "31337", "999999"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%q: %v", in, err)
			}
		}
	}
}

func TestLoadKeyCase(t *testing.T) {
	w, err := loadOld(config(t, "MAX_ROWS = 5\n"))
	if err != nil || w.MaxRows != 5 {
		t.Fatal(w, err)
	}
}

// Save keeps the changes of another program.
func TestSaveAfterChangeOnDisk(t *testing.T) {
	const text = "max_rows = 7\n"
	conn := Connection{Name: "a", Driver: "sqlite"}
	for name, change := range map[string]func(path string) error{
		"changed": func(path string) error { return os.WriteFile(path, []byte("max_rows = 8\n"), 0o644) },
		"deleted": os.Remove,
	} {
		root := config(t, text)
		path := OldFile(root)
		w, err := loadOld(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := change(path); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(path)
		w.Connections = append(w.Connections, conn)
		if err := w.Save(); !errors.Is(err, ErrChanged) {
			t.Errorf("%s: %v", name, err)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("%s: the file is now %q", name, after)
		}
		if _, err := os.Stat(path); name == "deleted" && err == nil {
			t.Error("the file is back")
		}
	}

	w, err := loadOld(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := OldFile(w.Root)
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := w.Save(); !errors.Is(err, ErrChanged) || read(t, path) != text {
		t.Error("created:", err, read(t, path))
	}
}

// loadOld uses the file in the workspace for the connections.
func loadOld(root string) (*Workspace, error) { return Load(root, OldFile(root)) }
