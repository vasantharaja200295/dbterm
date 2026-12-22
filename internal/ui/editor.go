package ui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"dbterm/internal/workspace"
)

const (
	tabMark      = "⇥"   // the text area shows a tab as this character
	maxLines     = 10000 // the row limit of the text area
	maxUndo      = 200
	maxUndoBytes = 32 << 20
	limitText    = "No change: the limit is 10,000 lines"
)

func toView(s string) string { return strings.ReplaceAll(s, "\t", tabMark) }
func toText(s string) string { return strings.ReplaceAll(s, tabMark, "\t") }

// snapshot is one undo step. The offset is the cursor as a byte position.
type snapshot struct {
	text   string
	offset int
}

// tab is one open file. The text area holds the text with ⇥ for each tab.
type tab struct {
	ta         textarea.Model
	file       *workspace.File
	undo, redo []snapshot

	// The text area draws all lines, which is slow for a large file. Keep the
	// lines until the text area or the size changes.
	shown []string
	draw  drawState
}

type drawState struct {
	w       int
	focused bool
	widths  ansi.Method
}

// newTab makes a tab with the text of the file and the cursor at the start. The
// caller must compare Text() with the text of the file before an edit.
func newTab(f *workspace.File) *tab {
	ta := textarea.New()
	ta.MaxHeight, ta.MaxWidth, ta.CharLimit = 0, 0, 0
	ta.ShowLineNumbers, ta.Prompt = false, ""
	plain := textarea.StyleState{Selection: lipgloss.NewStyle().Reverse(true)}
	ta.SetStyles(textarea.Styles{Focused: plain, Blurred: plain,
		Cursor: textarea.CursorStyle{Color: lipgloss.Color("7")}}) // no blink
	ta.KeyMap.Paste.SetEnabled(false)                      // the app pastes, so it can check the text
	ta.KeyMap.TransposeCharacterBackward.SetEnabled(false) // ctrl+t is an app key
	ta.KeyMap.CopySelection.SetEnabled(false)              // it would copy ⇥ for each tab
	ta.Focus()
	t := &tab{ta: ta, file: f}
	t.set(snapshot{f.Text, 0})
	return t
}

// Text returns the text with real tabs and LF line endings.
func (t *tab) Text() string { return toText(t.ta.Value()) }

// Selection returns the selected text, or "".
func (t *tab) Selection() string { return toText(t.ta.SelectedText()) }

// Offset returns the cursor as a byte position in Text().
func (t *tab) Offset() int { return byteOffset(t.Text(), t.ta.Line(), t.ta.Column()) }

// byteOffset changes a row and a rune column to a byte position.
func byteOffset(text string, row, col int) int {
	i := 0
	for range row {
		j := strings.IndexByte(text[i:], '\n')
		if j < 0 {
			break
		}
		i += j + 1
	}
	for ; col > 0 && i < len(text) && text[i] != '\n'; col-- {
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
	}
	return i
}

// GoTo moves the cursor to the start of the line. The first line is 1.
func (t *tab) GoTo(line int) {
	text := t.Text()
	t.set(snapshot{text, byteOffset(text, max(line-1, 0), 0)})
}

// Dirty tells if the text is different from the file that was read or saved.
func (t *tab) Dirty() bool { return t.Text() != t.file.Text }

// set replaces the text and puts the cursor at the offset.
func (t *tab) set(s snapshot) {
	t.shown = nil
	// The text area has no function that moves the cursor to a row. An insert
	// leaves the cursor after the inserted text.
	t.ta.SetValue(toView(s.text[s.offset:]))
	t.ta.MoveToBegin()
	t.ta.InsertString(toView(s.text[:s.offset]))
	t.ta, _ = t.ta.Update(nil) // scroll to the cursor
}

// push adds an undo step.
// ponytail: each step is a full copy, so large files get fewer steps. Keep only
// the changed lines if that is not enough.
func (t *tab) push(s snapshot) {
	t.undo = append(t.undo, s)
	size := 0
	for _, u := range t.undo {
		size += len(u.text)
	}
	for len(t.undo) > 1 && (len(t.undo) > maxUndo || size > maxUndoBytes) {
		size -= len(t.undo[0].text)
		t.undo = slices.Delete(t.undo, 0, 1)
	}
}

// Undo takes back the last edit.
func (t *tab) Undo() {
	if n := len(t.undo); n > 0 {
		s := t.undo[n-1]
		t.undo = t.undo[:n-1]
		t.redo = append(t.redo, snapshot{t.Text(), t.Offset()})
		t.set(s)
	}
}

// Redo does the last undone edit again.
func (t *tab) Redo() {
	if n := len(t.redo); n > 0 {
		s := t.redo[n-1]
		t.redo = t.redo[:n-1]
		t.push(snapshot{t.Text(), t.Offset()})
		t.set(s)
	}
}

// badText tells if the text area would remove or change a character of s.
func badText(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return r == '⇥' || r == utf8.RuneError || unicode.IsControl(r) && r != '\n' && r != '\t'
	})
}

func lf(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// SetText replaces the whole text as one edit. It changes nothing if the editor
// cannot keep s exact.
func (t *tab) SetText(s string) {
	s = lf(s)
	if badText(s) || strings.Count(s, "\n") >= maxLines || s == t.Text() {
		return
	}
	old := snapshot{t.Text(), t.Offset()}
	t.push(old)
	t.redo = nil
	offset := min(old.offset, len(s))
	for offset > 0 && offset < len(s) && !utf8.RuneStart(s[offset]) {
		offset--
	}
	t.set(snapshot{s, offset})
}

// update gives the message to the text area and records the edit. It returns a
// message for the user if the edit is refused.
func (t *tab) update(msg tea.Msg) (tea.Cmd, string) {
	old, row, col := t.ta.Value(), t.ta.Line(), t.ta.Column()
	t.shown = nil
	var cmd tea.Cmd
	t.ta, cmd = t.ta.Update(msg)
	if t.ta.Value() == old {
		return cmd, ""
	}
	t.ta.ClearSelection() // the old positions are not correct now
	text := toText(old)
	before := snapshot{text, byteOffset(text, row, col)}
	if t.ta.LineCount() > maxLines {
		t.set(before)
		return nil, limitText
	}
	t.push(before)
	t.redo = nil
	return cmd, ""
}

// paste puts s at the cursor, or in the place of the selection.
func (t *tab) paste(s string) string {
	s = lf(s)
	switch {
	case s == "": // the text area would delete the selection
		return ""
	case badText(s):
		return "No change: the text has a character that the editor cannot keep"
	// The text area cuts text after the limit and gives no error.
	case t.ta.LineCount()-strings.Count(t.ta.SelectedText(), "\n")+strings.Count(s, "\n") > maxLines:
		return limitText
	}
	_, note := t.update(tea.PasteMsg{Content: toView(s)})
	return note
}

type clipMsg struct {
	tab  *tab
	text string
	err  error
}

func readClipboard(t *tab) tea.Cmd {
	return func() tea.Msg {
		// The message types of textarea.Paste are private: an error or a string.
		m := textarea.Paste()
		if err, ok := m.(error); ok {
			return clipMsg{tab: t, err: err}
		}
		return clipMsg{tab: t, text: fmt.Sprint(m)}
	}
}

// key handles one key in the editor.
func (t *tab) key(m tea.KeyPressMsg) (tea.Cmd, string) {
	switch m.String() {
	case "ctrl+z":
		t.Undo()
	case "ctrl+y":
		t.Redo()
	case "ctrl+v":
		return readClipboard(t), ""
	case "tab":
		return nil, t.paste("\t")
	case "delete", "ctrl+d":
		// The text area also removes the line break if it deletes the last
		// character of a line. It does not do that with a selection.
		line := strings.Split(t.ta.Value(), "\n")[t.ta.Line()]
		if !t.ta.HasSelection() && t.ta.Column() < utf8.RuneCountInString(line) {
			t.ta.ClearSelection()
			t.update(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})
		}
		return t.update(m)
	default:
		if badText(m.Text) {
			return nil, "No change: the editor cannot keep that character"
		}
		return t.update(m)
	}
	return nil, ""
}

func (t *tab) resize(w, h int) {
	t.shown = nil
	t.ta.SetWidth(w)
	t.ta.SetHeight(h)
	t.ta, _ = t.ta.Update(nil) // scroll to the cursor
}

// fitStyled cuts or fills a line of the text area to exactly w columns, with
// the width method of the app. It keeps the style codes. lost tells that a
// visible character did not fit.
func fitStyled(s string, w int) (line string, lost bool) {
	var b strings.Builder
	used, full := 0, false
	for len(s) > 0 {
		if s[0] == 0x1b { // a style code: the text itself has no control characters
			end := strings.IndexByte(s, 'm') + 1
			if end == 0 {
				end = len(s)
			}
			b.WriteString(s[:end])
			s = s[end:]
			continue
		}
		cluster, _ := ansi.FirstGraphemeCluster(s, widths)
		s = s[len(cluster):]
		c := cleanCell(cluster)
		if cw := widths.StringWidth(c); !full && used+cw <= w {
			b.WriteString(c)
			used += cw
		} else {
			full = true
			lost = lost || c != " "
		}
	}
	return b.String() + strings.Repeat(" ", w-used), lost
}

func (t *tab) view(w int, focused bool) []string {
	d := drawState{w, focused, widths}
	if t.shown != nil && t.draw == d {
		return t.shown
	}
	ta := t.ta
	if !focused {
		ta.Blur() // no cursor
	}
	lines := strings.Split(ta.View(), "\n")
	for i, s := range lines {
		line, lost := fitStyled(s, w)
		// ponytail: the text area wraps with its own widths, so a rare line with
		// joined emoji can be too long. It gets a mark. Draw the text in the app
		// if that occurs often.
		if lost {
			line, _ = fitStyled(s, w-1)
			line += "…"
		}
		lines[i] = line
	}
	t.shown, t.draw = lines, d
	return lines
}

// openedMsg is the result of a file read.
type openedMsg struct {
	path  string
	file  *workspace.File
	focus bool
	err   error
}

// tab returns the active tab, or nil.
func (a *App) tab() *tab {
	if len(a.tabs) == 0 {
		return nil
	}
	return a.tabs[a.active]
}

// findTab returns the tab of the file at path, or -1.
func (a *App) findTab(path string) int {
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	for i, t := range a.tabs {
		if t.file.Path == path {
			return i
		}
		if err != nil {
			continue
		}
		// A save replaces the file, so read the data of the file again.
		if other, e := os.Stat(t.file.Path); e == nil && os.SameFile(info, other) {
			return i
		}
	}
	return -1
}

// openFile shows the file in a tab and moves the focus to the editor.
func (a *App) openFile(path string) tea.Cmd {
	if i := a.findTab(path); i >= 0 {
		a.active, a.focus = i, editorID
		return nil
	}
	return readFile(path, true)
}

func readFile(path string, focus bool) tea.Cmd {
	return func() tea.Msg {
		f, err := workspace.ReadFile(path)
		return openedMsg{filepath.Clean(path), f, focus, err}
	}
}

// reason returns the cause of an error without the long path.
func reason(err error) string {
	for errors.Unwrap(err) != nil {
		err = errors.Unwrap(err)
	}
	return err.Error()
}

func (a *App) opened(m openedMsg) {
	if m.err != nil {
		a.msg = "Cannot open: " + reason(m.err)
		return
	}
	i := a.findTab(m.path) // a second enter can come before the first read ends
	if i < 0 {
		block := m.file.EditBlock()
		var t *tab
		if block == "" {
			if t = newTab(m.file); t.Text() != m.file.Text {
				block = "the editor cannot keep the text exact"
			}
		}
		if block != "" {
			a.msg = "No edit: " + block + ". Press r in Files to run it."
			return
		}
		a.tabs = append(a.tabs, t)
		i = len(a.tabs) - 1
		a.resize()
	}
	a.active = i
	if m.focus {
		a.focus = editorID
	}
}

// resize gives all tabs the size of the editor panel.
func (a *App) resize() {
	if a.width == 0 || a.small() {
		return
	}
	_, _, _, rightW, editorH, _ := a.layout()
	for _, t := range a.tabs {
		t.resize(rightW-2, editorH-2)
	}
}

// label returns the name of tab i. Two files with the same name get their path.
func (a *App) label(i int) string {
	path := a.tabs[i].file.Path
	name := filepath.Base(path)
	for j, t := range a.tabs {
		if j != i && strings.EqualFold(filepath.Base(t.file.Path), name) {
			rel, err := filepath.Rel(a.w.Root, path)
			if err != nil || !filepath.IsLocal(rel) {
				return cleanCell(path)
			}
			return cleanCell(filepath.ToSlash(rel))
		}
	}
	return cleanCell(name)
}

// cutLeft keeps the end of s in w columns.
func cutLeft(s string, w int) string {
	if widths.StringWidth(s) <= w {
		return s
	}
	for s != "" && widths.StringWidth(s) > w-1 {
		cluster, _ := ansi.FirstGraphemeCluster(s, widths)
		s = s[len(cluster):]
	}
	return "…" + s
}

// editorTitle shows the tabs in w columns. The active tab is always visible.
func (a *App) editorTitle(w int) string {
	if len(a.tabs) == 0 {
		return "Editor"
	}
	mark := func(i int) string {
		if a.tabs[i].Dirty() {
			return "*"
		}
		return ""
	}
	name := func(i int) string {
		if i == a.active {
			return "▸" + a.label(i) + mark(i)
		}
		return a.label(i) + mark(i)
	}
	lo, hi := a.active, a.active+1
	join := func(lo, hi int) string {
		var names []string
		if lo > 0 {
			names = append(names, "…")
		}
		for i := lo; i < hi; i++ {
			names = append(names, name(i))
		}
		if hi < len(a.tabs) {
			names = append(names, "…")
		}
		return strings.Join(names, " │ ")
	}
	if widths.StringWidth(join(lo, hi)) > w {
		return "▸" + cutLeft(a.label(a.active), w-1-len(mark(a.active))) + mark(a.active)
	}
	for {
		switch {
		case hi < len(a.tabs) && widths.StringWidth(join(lo, hi+1)) <= w:
			hi++
		case lo > 0 && widths.StringWidth(join(lo-1, hi)) <= w:
			lo--
		default:
			return join(lo, hi)
		}
	}
}

// editorView draws the lines of the editor panel.
func (a *App) editorView(w, h int) []string {
	t := a.tab()
	if t == nil {
		return []string{fit("Open a file with enter", w)}
	}
	return t.view(w, a.focus == editorID)
}

func (a *App) editorKey(m tea.KeyPressMsg) tea.Cmd {
	t := a.tab()
	if t == nil {
		return nil
	}
	cmd, note := t.key(m)
	a.msg = note
	return cmd
}

// save writes the tab to its file. It runs in Update, because Write changes the
// File.
func (a *App) save(t *tab, force bool) tea.Cmd {
	_, statErr := os.Lstat(t.file.Path)
	err := t.file.Write(t.Text(), force)
	switch {
	case errors.Is(err, workspace.ErrChanged):
		a.ask(filepath.Base(t.file.Path)+" changed or was deleted on disk. Replace it with your text?",
			func() tea.Msg { return forceSaveMsg{t} })
	case err != nil:
		a.msg = "Save failed: " + reason(err)
	case errors.Is(statErr, fs.ErrNotExist): // a new file
		return a.loadFiles()
	}
	return nil
}

type (
	forceSaveMsg struct{ tab *tab }
	closeMsg     struct{ tab *tab }
	quitMsg      struct{}
)

func (a *App) closeTab(t *tab) {
	if i := slices.Index(a.tabs, t); i >= 0 {
		a.tabs = slices.Delete(a.tabs, i, i+1)
		if a.active > i || a.active == len(a.tabs) {
			a.active = max(a.active-1, 0)
		}
	}
}

func (a *App) askClose() {
	t := a.tab()
	switch {
	case t == nil:
	case t.Dirty():
		a.ask("Close "+filepath.Base(t.file.Path)+"? Unsaved text will be lost.",
			func() tea.Msg { return closeMsg{t} })
	default:
		a.closeTab(t)
	}
}

// unsaved returns the names of the files with unsaved text.
func (a *App) unsaved() []string {
	var names []string
	for _, t := range a.tabs {
		if t.Dirty() {
			names = append(names, filepath.Base(t.file.Path))
		}
	}
	return names
}

func (a *App) askQuit() tea.Cmd {
	names := a.unsaved()
	switch {
	case a.quitting || len(names) == 0:
		return a.quit()
	case a.width > 0 && a.small(): // the question is not visible
		return nil
	}
	what := names[0]
	if len(names) > 1 {
		what = fmt.Sprintf("%d files", len(names))
	}
	a.ask("Quit? Unsaved text in "+what+" will be lost.", func() tea.Msg { return quitMsg{} })
	return nil
}

// askName asks for the name of a new file. note tells why the last name failed.
func (a *App) askName(value, note string) {
	a.dialog = &dialog{question: "New file name\n" + note, value: value, done: a.newFile}
}

// newFile opens a tab for a file that is not on disk yet.
func (a *App) newFile(value string) {
	name := strings.TrimSpace(value)
	if name != "" && !strings.EqualFold(filepath.Ext(name), ".sql") {
		name += ".sql"
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(name)), "/")
	note := ""
	switch {
	case name == "" || strings.EqualFold(filepath.Base(name), ".sql") || cleanCell(name) != name:
		note = "Give a file name."
	case !filepath.IsLocal(name):
		note = "The path is outside the workspace."
	case slices.ContainsFunc(parts[:len(parts)-1], func(p string) bool {
		return strings.HasPrefix(p, ".") || p == "node_modules"
	}):
		note = "The Files panel does not show that folder."
	}
	path := filepath.Join(a.w.Root, name)
	if note == "" {
		_, err := os.Lstat(path)
		open := slices.ContainsFunc(a.tabs, func(t *tab) bool { return strings.EqualFold(t.file.Path, path) })
		switch {
		case err == nil || open:
			note = "That file exists."
		case !errors.Is(err, fs.ErrNotExist):
			note = reason(err)
		}
	}
	if note != "" {
		a.askName(value, note)
		return
	}
	a.tabs = append(a.tabs, newTab(workspace.NewFile(path)))
	a.active, a.focus = len(a.tabs)-1, editorID
	a.resize()
}
