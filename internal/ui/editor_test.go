package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"dbterm/internal/workspace"
)

// editorApp makes a workspace with the files and opens the named file.
func editorApp(t *testing.T, name string, files map[string]string) (*App, string) {
	t.Helper()
	root := t.TempDir()
	for n, text := range files {
		write(t, filepath.Join(root, n), text)
	}
	a := start(t, load(t, root), "", "")
	if name != "" {
		settle(a, a.openFile(filepath.Join(a.w.Root, name)))
		a.focus = editorID
	}
	return a, a.w.Root
}

// SetText replaces the whole text as one edit.
func (t *tab) SetText(s string) {
	t.push(snapshot{t.Text(), t.Offset()})
	t.redo = nil
	offset := min(t.Offset(), len(s))
	for offset > 0 && offset < len(s) && !utf8.RuneStart(s[offset]) {
		offset--
	}
	t.set(snapshot{s, offset})
}

func typeText(a *App, s string) {
	for _, r := range s {
		send(a, string(r))
	}
}

func paste(a *App, s string) {
	_, cmd := a.Update(tea.PasteMsg{Content: s})
	settle(a, cmd)
}

func disk(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSaveKeepsBytes(t *testing.T) {
	a, root := editorApp(t, "", map[string]string{"q.sql": "\ufeffa\tb\r\nc\r\n"})
	send(a, "enter") // on the only file
	if a.focus != editorID || len(a.tabs) != 1 {
		t.Fatal(a.focus, screen(a))
	}
	typeText(a, "x")
	if !strings.Contains(screen(a), "q.sql ●") || !strings.Contains(screen(a), "xa→ b") {
		t.Fatal(screen(a))
	}
	send(a, "ctrl+s")
	if got := disk(t, filepath.Join(root, "q.sql")); got != "\ufeffxa\tb\r\nc\r\n" {
		t.Fatalf("%q", got)
	}
	if a.tab().Dirty() || strings.Contains(screen(a), "q.sql ●") {
		t.Error("dirty after the save")
	}
}

func TestTextHasTabs(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "a\tb\nc"})
	send(a, "tab", "ctrl+g")
	tb := a.tab()
	if tb.Text() != "\ta\tb\nc" || tb.Selection() != tb.Text() {
		t.Errorf("%q %q", tb.Text(), tb.Selection())
	}
	if note := tb.paste("\tz\r\ny"); note != "" {
		t.Error(note)
	}
	if tb.Text() != "\tz\ny" || tb.Selection() != "" || !tb.Dirty() {
		t.Errorf("%q %q", tb.Text(), tb.Selection())
	}
}

func TestLineLimit(t *testing.T) {
	lines := strings.Repeat("x\n", 149) + "end"
	a, root := editorApp(t, "q.sql", map[string]string{"q.sql": lines})
	tb := a.tab()
	if tb.Text() != lines {
		t.Fatal("lines are lost", strings.Count(tb.Text(), "\n"))
	}
	tb.GoTo(150)
	send(a, "end", "enter", "y")
	send(a, "ctrl+s")
	if got := disk(t, filepath.Join(root, "q.sql")); got != lines+"\ny" {
		t.Fatal("lines are lost", len(got))
	}

	full := strings.Repeat("x\n", 9999) + "x"
	tb.SetText(full)
	if tb.Text() != full {
		t.Fatal("10,000 lines do not fit")
	}
	refused := func(name string) {
		t.Helper()
		if tb.Text() != full || !strings.Contains(a.msg, "10,000") {
			t.Fatal(name, len(tb.Text()), a.msg)
		}
		send(a, "down")
		if a.msg != "" {
			t.Fatal("the message stays")
		}
	}
	paste(a, "1\r\n2")
	refused("paste")
	send(a, "enter")
	refused("enter")
	_, cmd := a.Update(clipMsg{tab: tb, text: "\n"})
	settle(a, cmd)
	refused("ctrl+v")
	// A paste that replaces as many lines as it adds is permitted.
	send(a, "ctrl+g")
	paste(a, "a\nb")
	if tb.Text() != "a\nb" {
		t.Fatalf("%q %s", tb.Text(), a.msg)
	}
}

func TestPaste(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "z"})
	tb := a.tab()
	paste(a, "a\r\nb\rc\td")
	if tb.Text() != "a\nb\nc\tdz" {
		t.Fatalf("%q", tb.Text())
	}
	for _, bad := range []string{"⿻", "\x1b[2J", "\ufffd", "\xff", "\u0085"} {
		a.msg = ""
		send(a, "ctrl+g")
		a.Update(tea.PasteMsg{Content: "ok" + bad})
		if tb.Text() != "a\nb\nc\tdz" || a.msg == "" {
			t.Fatalf("%q: %q %q", bad, tb.Text(), a.msg)
		}
	}
	a.msg = ""
	send(a, "⿻")
	if tb.Text() != "a\nb\nc\tdz" || a.msg == "" {
		t.Fatalf("typed: %q %q", tb.Text(), a.msg)
	}
	a.focus = filesID
	paste(a, "q")
	if tb.Text() != "a\nb\nc\tdz" {
		t.Fatal("a paste outside the editor changes the text")
	}
}

func TestOffsetAndGoTo(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "é日\t!\né日x"})
	tb := a.tab()
	if tb.Offset() != 0 {
		t.Fatal(tb.Offset())
	}
	for _, want := range []int{2, 5, 6, 7, 8, 10, 13, 14} {
		send(a, "right")
		if tb.Offset() != want {
			t.Fatal(tb.Offset(), want)
		}
	}
	for line, want := range map[int]int{1: 0, 2: 8, 0: 0, 99: 8} {
		if tb.GoTo(line); tb.Offset() != want {
			t.Error(line, tb.Offset(), want)
		}
	}
}

func TestUndo(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "one\ntwo"})
	tb := a.tab()
	is := func(want string) {
		t.Helper()
		if tb.Text() != want {
			t.Fatalf("%q, want %q", tb.Text(), want)
		}
	}
	send(a, "end")
	typeText(a, "ab")
	send(a, "left", "right")
	send(a, "ctrl+z")
	is("onea\ntwo")
	if tb.Offset() != 4 || !tb.Dirty() {
		t.Error(tb.Offset(), tb.Dirty())
	}
	send(a, "ctrl+z", "ctrl+z")
	is("one\ntwo")
	if tb.Dirty() {
		t.Error("dirty at the saved text")
	}
	send(a, "ctrl+y", "ctrl+y")
	is("oneab\ntwo")
	send(a, "ctrl+z", "c")
	send(a, "ctrl+y")
	is("oneac\ntwo") // an edit clears the redo steps
	for range 300 {
		send(a, "y")
	}
	if len(tb.undo) != maxUndo {
		t.Error(len(tb.undo))
	}
	big := strings.Repeat("x", 3<<20) // a direct call: the text area is slow with this
	for range 40 {
		tb.push(snapshot{big, 0})
	}
	if n := len(tb.undo); n == 0 || n > maxUndoBytes/(3<<20) {
		t.Error("no memory limit:", n)
	}
}

// The text area removes the line break too when delete removes the last
// character of a line.
func TestDeleteKeepsLineBreak(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "ab\ncd"})
	tb := a.tab()
	send(a, "right", "delete")
	if tb.Text() != "a\ncd" {
		t.Fatalf("%q", tb.Text())
	}
	send(a, "delete") // at the end of the line, delete joins the lines
	if tb.Text() != "acd" {
		t.Fatalf("%q", tb.Text())
	}
	send(a, "shift+right", "shift+right", "delete")
	if tb.Text() != "a" {
		t.Fatalf("%q", tb.Text())
	}
}

func TestDeleteUndoCursor(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "ab\ncd"})
	send(a, "right", "delete", "ctrl+z")
	if tb := a.tab(); tb.Text() != "ab\ncd" || tb.Offset() != 1 {
		t.Fatalf("%q %d", tb.Text(), tb.Offset())
	}
}

// A tab is a space for the word keys.
func TestWordKeys(t *testing.T) {
	const src = "\ta\tbb\n\tcc"
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": src})
	tb := a.tab()
	reset := func(end bool) {
		send(a, "ctrl+home")
		tb.set(snapshot{src, 0})
		if end {
			send(a, "ctrl+end")
		}
	}
	steps := func(k string, end bool, got func() string, want ...string) {
		t.Helper()
		reset(end)
		for i, w := range want {
			send(a, k)
			if g := got(); g != w {
				t.Errorf("%s, press %d: got %q, want %q", k, i+1, g, w)
				return
			}
		}
	}
	offset := func() string { return strconv.Itoa(tb.Offset()) }
	for _, k := range []string{"alt+right", "ctrl+right", "alt+f"} {
		steps(k, false, offset, "2", "5", "9", "9")
	}
	for _, k := range []string{"alt+left", "ctrl+left", "alt+b"} {
		steps(k, true, offset, "7", "3", "1", "0", "0")
	}
	for _, k := range []string{"ctrl+shift+right", "alt+shift+right", "alt+shift+f"} {
		steps(k, false, tb.Selection, "\ta", "\ta\tbb", src)
	}
	for _, k := range []string{"ctrl+shift+left", "alt+shift+left", "alt+shift+b"} {
		steps(k, true, tb.Selection, "cc", "bb\n\tcc", "a\tbb\n\tcc", src)
	}
	for _, k := range []string{"alt+backspace", "ctrl+w", "ctrl+backspace"} {
		steps(k, true, tb.Text, "\ta\tbb\n\t", "\ta\tbb\n", "\ta\tbb", "\ta\t", "\t", "")
	}
	for _, k := range []string{"alt+delete", "alt+d", "ctrl+delete"} {
		steps(k, false, tb.Text, "\tbb\n\tcc", "\n\tcc", "\tcc", "")
	}
	reset(true)
	send(a, "ctrl+w", "ctrl+z")
	if tb.Text() != src || tb.Offset() != len(src) {
		t.Errorf("undo: %q %d", tb.Text(), tb.Offset())
	}
	tb.SetText("\tSELECT\tid,\tname")
	send(a, "ctrl+end", "ctrl+w")
	if tb.Text() != "\tSELECT\tid,\t" {
		t.Errorf("%q", tb.Text())
	}
}

// A file that comes late must not take the text that the user types.
func TestLateOpen(t *testing.T) {
	a, root := editorApp(t, "a.sql", map[string]string{"a.sql": "", "b.sql": "", "c.sql": "", "d.sql": ""})
	open := func(name string) tea.Cmd { return a.openFile(filepath.Join(root, name)) }
	active := func(want string, tabs int) {
		t.Helper()
		if filepath.Base(a.tab().file.Path) != want || len(a.tabs) != tabs {
			t.Fatal(a.tab().file.Path, len(a.tabs))
		}
	}
	late := open("b.sql")
	send(a, "x")
	settle(a, late)
	active("a.sql", 2)

	late = open("c.sql")
	paste(a, "y")
	a.focus = filesID
	settle(a, late)
	active("a.sql", 3)
	if a.focus != filesID {
		t.Fatal("the late file took the focus")
	}

	a.closeTab(a.tabs[2])
	first, second := open("c.sql"), open("d.sql")
	settle(a, second)
	settle(a, first)
	active("d.sql", 4)
}

func TestFilesCursorStays(t *testing.T) {
	a, _ := editorApp(t, "", map[string]string{"b.sql": "", "c.sql": ""})
	send(a, "end", "ctrl+n", "ctrl+s")
	typeText(a, "a")
	send(a, "enter")
	if r := a.files.rows()[a.files.cursor]; len(a.files.files) != 3 || r.path != "c.sql" {
		t.Fatal(a.files.files, r.path)
	}
}

func TestNewFileThroughLink(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	link := filepath.Join(root, "link")
	if runtime.GOOS == "windows" { // a junction needs no special right
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
	} else if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "q.sql"), "")
	write(t, filepath.Join(root, "sub", "r.sql"), "")
	a := start(t, load(t, root), "", "")
	for name, want := range map[string]string{
		"link/x": "Files panel", "link/deep/x": "Files panel", "sub/../link/x": "Files panel",
		"q.sql/x": "is a file",
	} {
		send(a, "ctrl+n", "ctrl+s")
		paste(a, name)
		send(a, "enter")
		if !a.tab().temp || a.dialog == nil || !strings.Contains(screen(a), want) {
			t.Fatalf("%q: no %q in\n%s", name, want, screen(a))
		}
		send(a, "esc", "alt+w")
	}
	// The root itself can be a link.
	a = start(t, load(t, link), "", "")
	send(a, "ctrl+n", "ctrl+s")
	paste(a, "new/x")
	send(a, "enter")
	if len(a.tabs) != 1 || a.tab().temp || a.dialog != nil {
		t.Fatal(screen(a))
	}
}

// ctrl+t is for the connection list, not for the text area.
func TestAppKeysDoNotEdit(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "ab"})
	send(a, "right", "ctrl+t", "ctrl+o", "ctrl+k", "ctrl+u", "ctrl+d")
	send(a, "ctrl+home", "alt+u", "ctrl+home", "alt+c", "ctrl+home", "alt+l")
	a.tab().SetText("Ab\nCd")
	send(a, "ctrl+home", "alt+l", "alt+u", "alt+c")
	if a.tab().Text() != "Ab\nCd" {
		t.Fatalf("%q", a.tab().Text())
	}
}

func TestBlockedFile(t *testing.T) {
	a, root := editorApp(t, "", map[string]string{"q.sql": "a\nb\r\nc"})
	send(a, "enter")
	if len(a.tabs) != 0 || a.focus != filesID {
		t.Fatal("the file is open")
	}
	for _, want := range []string{"mixed line endings", "Press r"} {
		if !strings.Contains(screen(a), want) {
			t.Errorf("no %q in\n%s", want, screen(a))
		}
	}
	// The last guard: the text area cannot keep this text.
	a.Update(openedMsg{path: filepath.Join(root, "x.sql"), file: &workspace.File{Path: "x.sql", Text: "a\x01b"}})
	if len(a.tabs) != 0 || !strings.Contains(a.msg, "Press r") {
		t.Error(len(a.tabs), a.msg)
	}
	settle(a, a.openFile(filepath.Join(root, "absent.sql")))
	if len(a.tabs) != 0 || !strings.Contains(a.msg, "Cannot open") {
		t.Error(a.msg)
	}
}

func TestCloseAndQuitAsk(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "", "r.sql": ""})
	typeText(a, "x")
	send(a, "alt+w")
	if a.dialog == nil || !strings.Contains(screen(a), "q.sql") || !strings.Contains(screen(a), "lost") {
		t.Fatal(screen(a))
	}
	send(a, "enter") // the default answer is no
	if len(a.tabs) != 1 || a.tab().Text() != "x" {
		t.Fatal("closed")
	}
	if send(a, "ctrl+q") || a.dialog == nil || !strings.Contains(screen(a), "q.sql") {
		t.Fatal("no question")
	}
	send(a, "n")
	if a.quitting {
		t.Fatal("quits")
	}
	// A small window shows no question, so it must not quit or ask.
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 15})
	if send(a, "ctrl+q") || a.dialog != nil || !strings.Contains(screen(a), "Unsaved text") {
		t.Fatal(screen(a))
	}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	settle(a, a.openFile(filepath.Join(a.w.Root, "r.sql")))
	typeText(a, "y")
	send(a, "ctrl+q")
	if !strings.Contains(screen(a), "2 files") {
		t.Fatal(screen(a))
	}
	send(a, "n", "alt+w", "y")
	if len(a.tabs) != 1 || a.tab().Text() != "x" {
		t.Fatal("wrong tab closed")
	}
	if !send(a, "ctrl+q", "y") {
		t.Error("no quit")
	}
}

func TestSaveAfterDiskChange(t *testing.T) {
	a, root := editorApp(t, "q.sql", map[string]string{"q.sql": "a"})
	path := filepath.Join(root, "q.sql")
	for i, change := range []func(){
		func() { write(t, path, "other") },
		func() { os.Remove(path) },
	} {
		typeText(a, "x")
		want := strings.Repeat("x", i+1) + "a"
		change()
		send(a, "ctrl+s")
		if a.dialog == nil {
			t.Fatal("no question")
		}
		send(a, "enter")
		if got, _ := os.ReadFile(path); string(got) == want || a.tab().Text() != want || !a.tab().Dirty() {
			t.Fatal("wrote after no")
		}
		send(a, "ctrl+s", "y")
		if disk(t, path) != want || a.tab().Dirty() {
			t.Fatal("not written")
		}
	}
}

func TestSaveError(t *testing.T) {
	a, root := editorApp(t, "q.sql", map[string]string{"q.sql": "a"})
	path := filepath.Join(root, "q.sql")
	typeText(a, "x")
	os.Remove(path)
	write(t, filepath.Join(path, "keep"), "") // a folder in the place of the file
	send(a, "ctrl+s")
	if a.tab().Text() != "xa" || !a.tab().Dirty() || !strings.Contains(screen(a), "Save failed") {
		t.Fatal(screen(a))
	}
}

func TestNewFile(t *testing.T) {
	a, root := editorApp(t, "", map[string]string{"q.sql": "a"})
	cases := map[string]string{
		"q": "exists", "../up": "outside", filepath.Join(root, "abs"): "outside",
		"": "name", ".hide/x": "Files panel", "node_modules/x": "Files panel",
	}
	// Only some file systems ignore the letter case.
	if _, err := os.Stat(filepath.Join(root, "Q.SQL")); err == nil {
		cases["Q.SQL"] = "exists"
	}
	send(a, "ctrl+n", "ctrl+s")
	paste(a, " copied.sql\r\n")
	if got := screen(a); a.dialog.value != "copied.sql" || !strings.Contains(got, "Save as") || strings.Contains(got, "Confirm") {
		t.Fatalf("%q\n%s", a.dialog.value, got)
	}
	send(a, "esc", "alt+w")
	for name, want := range cases {
		send(a, "ctrl+n", "ctrl+s")
		paste(a, name)
		send(a, "enter")
		if !a.tab().temp || a.dialog == nil || !strings.Contains(screen(a), want) {
			t.Fatalf("%q: no %q in\n%s", name, want, screen(a))
		}
		send(a, "esc", "alt+w")
	}
	send(a, "ctrl+n")
	typeText(a, "z")
	path := filepath.Join(root, "sub", "my file.sql")
	send(a, "ctrl+s")
	typeText(a, "sub/my filex")
	send(a, "backspace", "enter")
	if a.tab().temp || a.tab().Dirty() || disk(t, path) != "z" || !strings.Contains(screen(a), "my file.sql") || len(a.files.files) != 2 {
		t.Fatal(a.files.files, screen(a))
	}
	send(a, "ctrl+n", "ctrl+s")
	typeText(a, "sub/my file")
	send(a, "enter")
	if a.dialog == nil || disk(t, path) != "z" {
		t.Fatal("two tabs with one name")
	}
}

func TestOneTabForOneFile(t *testing.T) {
	a, root := editorApp(t, "q.sql", map[string]string{"q.sql": "a", "d/q.sql": "b"})
	typeText(a, "x")
	send(a, "ctrl+s") // the save replaces the file
	settle(a, a.openFile(filepath.Join(root, "d", "q.sql")))
	if err := os.Link(filepath.Join(root, "q.sql"), filepath.Join(root, "hard.sql")); err != nil {
		t.Fatal(err)
	}
	settle(a, a.openFile(filepath.Join(root, "hard.sql")))
	if len(a.tabs) != 2 || a.tab().Text() != "xa" {
		t.Fatal(len(a.tabs), screen(a))
	}
	first := a.openFile(filepath.Join(root, "d", "..", "q.sql"))
	settle(a, first)
	if len(a.tabs) != 2 {
		t.Fatal(len(a.tabs))
	}
	if a.active != 0 || !strings.Contains(screen(a), " q.sql ✕   d/q.sql ✕") {
		t.Fatal(screen(a))
	}
	send(a, "ctrl+pgdown")
	if a.active != 1 || !strings.Contains(screen(a), " q.sql ✕   d/q.sql ✕") {
		t.Fatal(screen(a))
	}
	send(a, "ctrl+pgdown")
	if a.tab().Text() != "xa" {
		t.Fatal("no wrap to the first tab")
	}
	send(a, "ctrl+pgup")
	if a.tab().Text() != "b" {
		t.Fatal(a.tab().Text())
	}
}

// enter in Files reads an open file again if a different program changed it.
func TestOpenReadsChangedFile(t *testing.T) {
	a, root := editorApp(t, "q.sql", map[string]string{"q.sql": "a\nb\nc\nd"})
	path := filepath.Join(root, "q.sql")
	open := func() { a.msg = ""; send(a, "alt+2", "enter") }
	send(a, "x", "ctrl+z") // there is a redo step
	a.tab().GoTo(3)
	open() // the same text
	if tb := a.tab(); a.focus != editorID || tb.Offset() != 4 || len(tb.redo) != 1 || a.msg != "" {
		t.Fatal(a.focus, tb.Offset(), tb.redo, a.msg)
	}

	write(t, path, "new\r\nbb\r\nccc\r\ndd\r\ne")
	open()
	tb := a.tab()
	if tb.Text() != "new\nbb\nccc\ndd\ne" || tb.Dirty() || len(a.tabs) != 1 {
		t.Fatalf("%q %d", tb.Text(), len(a.tabs))
	}
	if tb.Offset() != len("new\nbb\n") { // line 3
		t.Error("cursor", tb.Offset())
	}
	send(a, "ctrl+z", "ctrl+y")
	if tb.Dirty() {
		t.Errorf("the old history works on the new text: %q", tb.Text())
	}
	send(a, "x", "ctrl+s") // without a question, and with the new line ends
	if got := disk(t, path); a.dialog != nil || got != "new\r\nbb\r\nxccc\r\ndd\r\ne" {
		t.Fatalf("%q", got)
	}

	tb.GoTo(5)
	write(t, path, "short") // fewer lines
	open()
	if tb = a.tab(); tb.Text() != "short" || tb.Offset() != 0 {
		t.Errorf("%q %d", tb.Text(), tb.Offset())
	}
	write(t, path, "") // no text
	open()
	if tb = a.tab(); tb.Text() != "" {
		t.Errorf("%q", tb.Text())
	}

	// Unsaved text stays.
	typeText(a, "mine")
	open()
	if a.msg != "" {
		t.Error("the file did not change:", a.msg)
	}
	write(t, path, "theirs")
	open()
	if tb = a.tab(); tb.Text() != "mine" || len(tb.undo) == 0 {
		t.Errorf("%q", tb.Text())
	}
	shows(t, a, "q.sql is different on disk. The tab keeps your text.")
	send(a, "ctrl+s") // the save asks
	if a.dialog == nil {
		t.Error("no question")
	}
	send(a, "n")
	for tb.Dirty() {
		send(a, "ctrl+z")
	}

	// A read that ends after a save has the old text.
	late := a.openFile(path)
	msg := late()
	send(a, "ctrl+g", "z", "ctrl+s", "y")
	a.Update(msg)
	if a.tab().Text() != "z" || a.tab().Dirty() || disk(t, path) != "z" {
		t.Errorf("%q", a.tab().Text())
	}
	send(a, "ctrl+g", "backspace", "ctrl+s")

	// The editor cannot keep this file, so the old text stays.
	write(t, path, "a\r\nb\n")
	open()
	shows(t, a, "q.sql is different on disk", "mixed line endings")
	if a.tab().Text() != "" {
		t.Errorf("%q", a.tab().Text())
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	open()
	if a.msg == "" || len(a.tabs) != 1 {
		t.Error("no message for a file that is gone")
	}
}

func TestArgumentOpensTab(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "q.sql"), "SELECT 1")
	a := start(t, load(t, root), filepath.Join(root, "q.sql"), "")
	if a.tab() == nil || !strings.Contains(screen(a), "SELECT 1") {
		t.Fatal(screen(a))
	}
	typeText(a, "x") // the focus is in the editor
	if got := a.tab().Text(); got != "xSELECT 1" {
		t.Error(got)
	}
}

func TestEditorWidths(t *testing.T) {
	all := strings.Join(hard, "")
	files := map[string]string{}
	for i := range 8 {
		files[hard[i%len(hard)]+strconv.Itoa(i)+"-long-name.sql"] =
			"\t" + strings.Repeat(all, 8) + "\n\u202e\u2028x\n" + strings.Repeat("word ", 40)
	}
	a, root := editorApp(t, "", files)
	for name := range files {
		settle(a, a.openFile(filepath.Join(root, name)))
	}
	a.focus = editorID
	check := func(m ansi.Method) {
		t.Helper()
		for _, size := range [][2]int{{80, 20}, {100, 30}} {
			a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			for i := range 8 {
				send(a, "ctrl+pgdown")
				got := screen(a)
				if !strings.Contains(a.View().Content, th.tabOn+" "+a.label(a.active)) {
					t.Fatal("the active tab is not visible", got)
				}
				for _, line := range strings.Split(got, "\n") {
					if w := m.StringWidth(line); w != size[0] {
						t.Fatalf("tab %d: width %d: %q", i, w, line)
					}
				}
				if strings.ContainsAny(got, "\u202e\u2028") {
					t.Fatal("unsafe character on the screen")
				}
				send(a, "ctrl+g", "right")
			}
		}
	}
	check(ansi.WcWidth)
	a.Update(tea.ModeReportMsg{Mode: ansi.ModeUnicodeCore, Value: ansi.ModeReset})
	check(ansi.GraphemeWidth)
}

func TestScroll(t *testing.T) {
	var b strings.Builder
	for i := range 200 {
		b.WriteString("row" + strconv.Itoa(i+1) + ".\n")
	}
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": b.String()})
	if !strings.Contains(screen(a), "row1.") {
		t.Fatal(screen(a))
	}
	a.tab().GoTo(150)
	if !strings.Contains(screen(a), "row150.") {
		t.Fatal(screen(a))
	}
	send(a, "ctrl+home")
	if !strings.Contains(screen(a), "row1.") {
		t.Fatal(screen(a))
	}
}

// An update of the text area draws all lines, so the number of updates must not
// grow with the number of empty lines.
func TestWordKeyAcrossEmptyLines(t *testing.T) {
	keys := func(empty int) int {
		lines := strings.Repeat("x\n", 950)
		gap := strings.Repeat("\n", empty)
		text := lines + "one" + gap + "two\n" + lines
		a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": text})
		tb := a.tab()
		from, to := len(lines)+len("one"), len(lines)+len("one")+empty+len("two")
		tb.set(snapshot{text, from})
		send(a, "ctrl+right")
		if got := tb.Offset(); got != to {
			t.Fatalf("right: %d, want %d", got, to)
		}
		send(a, "ctrl+left", "ctrl+left")
		if got := tb.Offset(); got != len(lines) {
			t.Fatalf("left: %d, want %d", got, len(lines))
		}
		tb.set(snapshot{text, from})
		send(a, "ctrl+shift+right")
		if got := tb.Selection(); got != text[from:to] {
			t.Fatalf("select: %q", got)
		}
		send(a, "ctrl+shift+left")
		if got := tb.Selection(); got != gap {
			t.Fatalf("select back: %q", got)
		}
		return tb.updates
	}
	if few, many := keys(2), keys(100); few == 0 || many != few {
		t.Errorf("%d updates across 100 lines, %d across 2 lines", many, few)
	}
}

// A tab has a space after its arrow. The click, the wrap and the cursor use the
// same width.
func TestTabSpace(t *testing.T) {
	a := editApp(t)
	tb := a.tab()
	tb.SetText("\tid\tuuid,\n" + strings.Repeat("\tab", 80))
	exactSize(t, a)
	x, y := find(t, a, "→ id→ uuid,")
	for col, want := range map[int]int{0: 0, 2: 1, 3: 2, 4: 3, 6: 4, 9: 7} {
		clickAt(a, x+col, y)
		if got := tb.ta.Column(); tb.ta.Line() != 0 || got != want {
			t.Errorf("click at %d: column %d, want %d", col, got, want)
		}
	}
	if n := strings.Count(screen(a), "→"); n != 82 { // two are in the first line
		t.Error("the wrap loses text", n)
	}
	if tb.Text() != "\tid\tuuid,\n"+strings.Repeat("\tab", 80) {
		t.Error("the text changed")
	}
}
