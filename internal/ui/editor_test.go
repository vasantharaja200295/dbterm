package ui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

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
	if !strings.Contains(screen(a), "q.sql*") || !strings.Contains(screen(a), "xa⇥b") {
		t.Fatal(screen(a))
	}
	send(a, "ctrl+s")
	if got := disk(t, filepath.Join(root, "q.sql")); got != "\ufeffxa\tb\r\nc\r\n" {
		t.Fatalf("%q", got)
	}
	if a.tab().Dirty() || strings.Contains(screen(a), "q.sql*") {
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
	tb.SetText("\tz\r\ny")
	if tb.Text() != "\tz\ny" || tb.Selection() != "" || !tb.Dirty() {
		t.Errorf("%q %q", tb.Text(), tb.Selection())
	}
	tb.SetText("bad\x00")
	if tb.Text() != "\tz\ny" {
		t.Errorf("%q", tb.Text())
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
	for _, bad := range []string{"⇥", "\x00", "\x1b[2J", "\ufffd", "\xff", "\u0085"} {
		a.msg = ""
		send(a, "ctrl+g")
		a.Update(tea.PasteMsg{Content: "ok" + bad})
		if tb.Text() != "a\nb\nc\tdz" || a.msg == "" {
			t.Fatalf("%q: %q %q", bad, tb.Text(), a.msg)
		}
	}
	a.msg = ""
	send(a, "⇥")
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
	send(a, "shift+right", "shift+right", "ctrl+d")
	if tb.Text() != "a" {
		t.Fatalf("%q", tb.Text())
	}
}

// ctrl+t is for the connection list, not for the text area.
func TestAppKeysDoNotEdit(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "ab"})
	send(a, "right", "ctrl+t", "ctrl+o")
	if a.tab().Text() != "ab" {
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
	for name, want := range map[string]string{
		"q": "exists", "Q.SQL": "exists", "../up": "outside", filepath.Join(root, "abs"): "outside",
		"": "name", ".hide/x": "Files panel", "node_modules/x": "Files panel",
	} {
		send(a, "ctrl+n")
		paste(a, name)
		send(a, "enter")
		if len(a.tabs) != 0 || a.dialog == nil || !strings.Contains(screen(a), want) {
			t.Fatalf("%q: no %q in\n%s", name, want, screen(a))
		}
		send(a, "esc")
	}
	send(a, "ctrl+n")
	typeText(a, "sub/my filex")
	send(a, "backspace", "enter")
	tb := a.tab()
	if tb == nil || a.focus != editorID || tb.Dirty() {
		t.Fatal(screen(a))
	}
	path := filepath.Join(root, "sub", "my file.sql")
	if _, err := os.Stat(path); err == nil {
		t.Fatal("the file exists before the save")
	}
	send(a, "ctrl+n")
	typeText(a, "sub/my file")
	send(a, "enter")
	if a.dialog == nil {
		t.Fatal("two tabs with one name")
	}
	send(a, "esc")
	typeText(a, "z")
	send(a, "ctrl+s")
	if disk(t, path) != "z" || !strings.Contains(screen(a), "my file.sql") || len(a.files.files) != 2 {
		t.Fatal(a.files.files, screen(a))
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
	if !strings.Contains(screen(a), "▸q.sql │ d/q.sql") {
		t.Fatal(screen(a))
	}
	send(a, "ctrl+pgdown")
	if !strings.Contains(screen(a), "q.sql │ ▸d/q.sql") {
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

func TestArgumentOpensTab(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "q.sql"), "SELECT 1")
	a := start(t, load(t, root), filepath.Join(root, "q.sql"), "")
	if a.tab() == nil || !strings.Contains(screen(a), "SELECT 1") {
		t.Fatal(screen(a))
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
				if !strings.Contains(got, "▸"+a.label(a.active)) {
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
