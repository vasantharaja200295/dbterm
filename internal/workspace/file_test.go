package workspace

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// put writes content to name in a new temporary folder.
func put(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func open(t *testing.T, p string) *File {
	t.Helper()
	f, err := ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// onlyFile fails if the folder of p holds anything else, such as a temporary file.
func onlyFile(t *testing.T, p string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(p) {
		t.Errorf("folder holds %v", entries)
	}
}

func TestRoundTripKeepsBytes(t *testing.T) {
	for _, in := range []string{
		"a\nb\n", "a\r\nb\r\n", "\xEF\xBB\xBFa\r\n", "a\tb", "", "a", "a\n\n\n",
		"\xEF\xBB\xBF", "\xEF\xBB\xBF\xEF\xBB\xBFa", "é 漢 \u2028x",
	} {
		p := put(t, "a.sql", in)
		f := open(t, p)
		if reason := f.EditBlock(); reason != "" {
			t.Errorf("%q: blocked: %s", in, reason)
		}
		if strings.Contains(f.Text, "\r") || strings.HasPrefix(in, bom+"a") && strings.HasPrefix(f.Text, bom) {
			t.Errorf("text %q", f.Text)
		}
		if err := f.Write(f.Text, false); err != nil {
			t.Fatal(err)
		}
		if got := read(t, p); got != in {
			t.Errorf("got %q want %q", got, in)
		}
		onlyFile(t, p)
	}
}

func TestWriteKeepsFormat(t *testing.T) {
	p := put(t, "a.sql", bom+"a\r\nb\r\n")
	f := open(t, p)
	if err := f.Write("a\nc\r\nd\n", false); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, p), bom+"a\r\nc\r\nd\r\n"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if f.Text != "a\nc\nd\n" {
		t.Errorf("text %q", f.Text)
	}
}

func TestWriteStopsIfDiskChanged(t *testing.T) {
	p := put(t, "a.sql", "one")
	f := open(t, p)
	os.WriteFile(p, []byte("two"), 0o644)
	if err := f.Write("mine", false); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if got := read(t, p); got != "two" {
		t.Fatalf("%q", got)
	}
	if err := f.Write("mine", true); err != nil {
		t.Fatal(err)
	}
	if err := f.Write("mine 2", false); err != nil {
		t.Fatal("second save:", err)
	}
}

func TestWriteStopsIfDeleted(t *testing.T) {
	p := put(t, "a.sql", "one")
	f := open(t, p)
	os.Remove(p)
	if err := f.Write("mine", false); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("file exists", err)
	}
	if err := f.Write("mine", true); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "mine" {
		t.Fatalf("%q", got)
	}
}

func TestNewFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "new.sql")
	f := NewFile(p)
	if err := f.Write("a\nb\n", false); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "a\nb\n" {
		t.Fatalf("%q", got)
	}
	if err := f.Write("c", false); err != nil {
		t.Fatal("second save:", err)
	}

	p = put(t, "taken.sql", "theirs")
	f = NewFile(p)
	if err := f.Write("mine", false); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if got := read(t, p); got != "theirs" {
		t.Fatalf("%q", got)
	}
	if err := f.Write("mine", true); err != nil {
		t.Fatal(err)
	}
}

func TestEditBlock(t *testing.T) {
	blocked := map[string]string{
		"10,001 lines":    strings.Repeat("a\n", 10000) + "a",
		"final newline":   strings.Repeat("a\n", 10000), // the editor has 10,001 rows
		"invalid UTF-8":   "a\xffb",
		"mixed endings":   "a\r\nb\n",
		"CR only":         "a\rb\r",
		"CR with CRLF":    "a\r\r\n",
		"tab mark":        "a⿻b",
		"NUL":             "a\x00b",
		"escape":          "a\x1b[0m",
		"form feed":       "a\fb",
		"replacement run": "a\uFFFDb",
	}
	for name, in := range blocked {
		p := put(t, "a.sql", bom+in)
		f := open(t, p)
		if f.EditBlock() == "" {
			t.Errorf("%s: no reason", name)
		}
		if f.Text != in {
			t.Errorf("%s: text changed", name)
		}
		for _, force := range []bool{false, true} {
			if err := f.Write("x", force); err == nil {
				t.Errorf("%s: write with force %v is possible", name, force)
			}
		}
		if read(t, p) != bom+in {
			t.Errorf("%s: file changed", name)
		}
	}
	for name, in := range map[string]string{
		"10,000 lines":      strings.Repeat("a\n", 9999) + "a",
		"10,000 CRLF lines": strings.Repeat("a\r\n", 9999) + "a",
		"empty":             "",
		"one line":          "select 1",
	} {
		if reason := open(t, put(t, "a.sql", in)).EditBlock(); reason != "" {
			t.Errorf("%s: %s", name, reason)
		}
	}
}

func TestWriteKeepsMode(t *testing.T) {
	p := put(t, "a.sql", "one")
	os.Chmod(p, 0o600)
	before, _ := os.Stat(p)
	f := open(t, p)
	if err := f.Write("two", false); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(p)
	if before.Mode() != after.Mode() {
		t.Errorf("mode %v, was %v", after.Mode(), before.Mode())
	}
}

func TestFailedRenameKeepsOriginal(t *testing.T) {
	// A rename of a file over a folder fails on all systems.
	p := filepath.Join(t.TempDir(), "a.sql")
	if err := os.MkdirAll(filepath.Join(p, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(p, []byte("x"), 0o644); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(filepath.Join(p, "keep")); err != nil {
		t.Error(err)
	}
	onlyFile(t, p)
}

func TestWriteThroughSymlink(t *testing.T) {
	target := put(t, "real.sql", "one")
	link := filepath.Join(t.TempDir(), "link.sql")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symbolic links:", err)
	}
	f := open(t, link)
	if err := f.Write("two", false); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatal("the link is gone", err)
		}
		if got := read(t, target); got != want {
			t.Fatalf("%q want %q", got, want)
		}
	}
	check("two")

	os.Remove(target)
	if err := NewFile(link).Write("x", false); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if err := f.Write("three", true); err != nil {
		t.Fatal(err)
	}
	check("three")
}

func TestReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.csv")
	put := func(text string, fail error) error {
		return Replace(path, 0o600, func(w io.Writer) error {
			if _, err := io.WriteString(w, text); err != nil {
				return err
			}
			return fail
		})
	}
	check := func(want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		entries, _ := os.ReadDir(dir)
		if err != nil || string(data) != want || len(entries) != 1 {
			t.Fatalf("%q, %d files, %v", data, len(entries), err)
		}
	}
	if err := put("old", nil); err != nil {
		t.Fatal(err)
	}
	check("old")
	full := errors.New("disk full")
	if err := put(strings.Repeat("new", 10_000), full); err != full {
		t.Fatal(err)
	}
	check("old")
	if err := put("new", nil); err != nil {
		t.Fatal(err)
	}
	check("new")
}

func TestReplacePanic(t *testing.T) {
	dir := t.TempDir()
	defer func() {
		entries, _ := os.ReadDir(dir)
		if got := recover(); got != "boom" || len(entries) != 0 {
			t.Errorf("panic %v, %d files", got, len(entries))
		}
	}()
	Replace(filepath.Join(dir, "a.csv"), 0o600, func(io.Writer) error { panic("boom") })
}
