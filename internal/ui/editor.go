package ui

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"

	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

const (
	tabMark      = string(workspace.TabMark)
	tabDrawn     = "→ " // as wide as tabMark
	maxLines     = workspace.MaxLines
	maxUndo      = 200
	maxUndoBytes = 32 << 20
	limitText    = "No change: the limit is 10,000 lines"
	badCharText  = "No change: the text has a character that the editor cannot keep"
)

func toView(s string) string { return strings.ReplaceAll(s, "\t", tabMark) }
func toText(s string) string { return strings.ReplaceAll(s, tabMark, "\t") }

// snapshot is one undo step. The offset is the cursor as a byte position.
type snapshot struct {
	text   string
	offset int
}

// tab is one open file. The text area holds the text with ⿻ for each tab.
type tab struct {
	ta         textarea.Model
	file       *workspace.File
	connKey    string // the key in App.choices
	id         string // of a temporary tab, in the saved state
	undo, redo []snapshot

	// The text area draws all lines, which is slow for a large file. Keep the
	// lines until the text area or the size changes.
	shown   []string
	draw    drawState
	size    [2]int // of the last resize
	temp    bool   // there is no file yet; the first save asks for the name
	code    bool   // SQL with line numbers and colors, not the value of a cell
	dialect sqltext.Dialect
	pane    pane // the tab shows this and has no text; else nil
	bare    bool // no line numbers

	// The classes of the text for the colors.
	classText    string
	classDialect sqltext.Dialect
	classes      []class
	// updates counts the updates of the text area. Each of them draws all
	// lines, so a test limits their number.
	updates int
}

type drawState struct {
	w       int
	focused bool
	widths  ansi.Method
	dialect sqltext.Dialect
}

// gutterW is the width of the line numbers.
const gutterW = 6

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
	ta.KeyMap.CopySelection.SetEnabled(false)              // it would copy ⿻ for each tab
	// These edit text, and a user of a normal editor does not expect that.
	for _, b := range []*key.Binding{&ta.KeyMap.UppercaseWordForward, &ta.KeyMap.LowercaseWordForward,
		&ta.KeyMap.CapitalizeWordForward, &ta.KeyMap.DeleteAfterCursor, &ta.KeyMap.DeleteBeforeCursor} {
		b.SetEnabled(false)
	}
	ta.KeyMap.DeleteCharacterForward.SetKeys("delete") // not ctrl+d
	ta.KeyMap.CharacterBackward.SetKeys("left")        // ctrl+b is an app key
	ta.KeyMap.LineStart.SetKeys("home")
	ta.KeyMap.SelectAll.SetKeys("ctrl+a", "ctrl+g")
	ta.Focus()
	t := &tab{ta: ta, file: f}
	t.set(snapshot{f.Text, 0})
	return t
}

// editTab makes a tab, or tells why the editor cannot keep the file exact.
func editTab(f *workspace.File) (*tab, string) {
	if block := f.EditBlock(); block != "" {
		return nil, block
	}
	t := newTab(f)
	if t.Text() != f.Text {
		return nil, "the editor cannot keep the text exact"
	}
	t.code = true
	return t, ""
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
		return r == workspace.TabMark || r == utf8.RuneError || unicode.IsControl(r) && r != '\n' && r != '\t'
	})
}

func lf(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// update gives the message to the text area and records the edit. It returns a
// message for the user if the edit is refused.
func (t *tab) update(msg tea.Msg) (tea.Cmd, string) {
	return t.updateFrom(t.ta.Line(), t.ta.Column(), msg)
}

// updateFrom is update for an edit that moved the cursor before msg. Undo goes
// back to row and col.
func (t *tab) updateFrom(row, col int, msg tea.Msg) (tea.Cmd, string) {
	old := t.ta.Value()
	t.shown = nil
	var cmd tea.Cmd
	t.updates++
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

// replace puts s in the place of Text()[from:to] as one edit, and the cursor
// after it. The part is on one line. No other text changes.
func (t *tab) replace(from, to int, s string) (note string) {
	text := t.Text()
	want := text[:from] + s + text[to:]
	switch {
	case badText(s):
		return badCharText
	case strings.Count(want, "\n") >= maxLines:
		return limitText
	}
	row, col := t.ta.Line(), t.ta.Column()
	line := strings.LastIndexByte(text[:from], '\n') + 1
	first := utf8.RuneCountInString(text[line:from])
	t.ta.ClearSelection()
	t.ta.SetCursorColumn(first)
	if to > from { // a selection keeps the scroll position
		t.arrow(true, true)
		t.ta.SetCursorColumn(first + utf8.RuneCountInString(text[from:to]) - 1)
		t.arrow(true, true)
	}
	t.updateFrom(row, col, tea.PasteMsg{Content: toView(s)})
	// The text area moves over a full character, so test the result.
	if t.Text() != want || t.Offset() != from+len(s) {
		t.set(snapshot{want, from + len(s)})
	}
	return ""
}

// paste puts s at the cursor, or in the place of the selection.
func (t *tab) paste(s string) string {
	s = lf(s)
	switch {
	case s == "": // the text area would delete the selection
		return ""
	case badText(s):
		return badCharText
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
		text, err := readClip()
		return clipMsg{t, text, err}
	}
}

// isSpace tells if r is between two words. ⿻ is a tab.
func isSpace(r rune) bool { return unicode.IsSpace(r) || r == workspace.TabMark }

func blank(line []rune) bool {
	return !slices.ContainsFunc(line, func(r rune) bool { return !isSpace(r) })
}

// wordEdge returns the column after the next word, or at the start of the
// word before col.
func wordEdge(line []rune, col int, forward bool) int {
	if forward {
		for col < len(line) && isSpace(line[col]) {
			col++
		}
		for col < len(line) && !isSpace(line[col]) {
			col++
		}
		return col
	}
	for col > 0 && isSpace(line[col-1]) {
		col--
	}
	for col > 0 && !isSpace(line[col-1]) {
		col--
	}
	return col
}

// The word functions of the text area do not see ⿻ as a space. The functions
// below find the column, and the text area moves, selects and deletes.

func (t *tab) line() []rune { return []rune(strings.Split(t.ta.Value(), "\n")[t.ta.Line()]) }

// arrow presses the left or right arrow, with shift to select.
func (t *tab) arrow(forward, shift bool) {
	k := tea.KeyPressMsg{Code: tea.KeyLeft}
	if forward {
		k.Code = tea.KeyRight
	}
	if shift {
		k.Mod = tea.ModShift
	}
	t.update(k)
}

// mark starts a selection at the cursor, or moves its end to the cursor.
func (t *tab) mark() {
	forward := t.ta.Column() < len(t.line()) || t.ta.Line() < t.ta.LineCount()-1
	t.arrow(forward, true)
	t.arrow(!forward, true)
}

// toWord moves the cursor over one word. It can cross lines.
func (t *tab) toWord(forward, selecting bool) {
	if !selecting || !t.ta.HasSelection() {
		t.ta.ClearSelection()
		if selecting {
			t.mark()
		}
	}
	// Find the target first. Each update of the text area draws all lines.
	lines := strings.Split(t.ta.Value(), "\n")
	row, col := t.ta.Line(), t.ta.Column()
	line := []rune(lines[row])
	for forward && row < len(lines)-1 && blank(line[col:]) {
		row++
		line, col = []rune(lines[row]), 0
	}
	for !forward && row > 0 && blank(line[:col]) {
		row--
		line = []rune(lines[row])
		col = len(line)
	}
	// These two do not draw, and they keep the start of a selection.
	for t.ta.Line() < row {
		t.ta.CursorDown()
	}
	for t.ta.Line() > row {
		t.ta.CursorUp()
	}
	t.ta.SetCursorColumn(wordEdge(line, col, forward))
	t.shown = nil
	if selecting {
		t.mark()
	} else {
		t.update(nil) // scroll to the cursor
	}
}

// deleteWord deletes one word. At the end of a line, and with a selection, the
// text area does the correct edit.
func (t *tab) deleteWord(forward bool, m tea.KeyPressMsg) (tea.Cmd, string) {
	line, row, col := t.line(), t.ta.Line(), t.ta.Column()
	if t.ta.HasSelection() || forward && col >= len(line) || !forward && col == 0 {
		return t.update(m)
	}
	from, to := col, wordEdge(line, col, forward)
	if !forward {
		from, to = to, col
	}
	t.ta.ClearSelection()
	t.ta.SetCursorColumn(from)
	t.arrow(true, true)
	t.ta.SetCursorColumn(to - 1)
	t.arrow(true, true)
	return t.updateFrom(row, col, tea.KeyPressMsg{Code: tea.KeyBackspace})
}

// key handles one key in the editor.
func (t *tab) key(m tea.KeyPressMsg) (tea.Cmd, string) {
	km := t.ta.KeyMap
	switch {
	case key.Matches(m, km.DeleteWordBackward):
		return t.deleteWord(false, m)
	case key.Matches(m, km.DeleteWordForward):
		return t.deleteWord(true, m)
	case key.Matches(m, km.WordForward, km.WordBackward):
		t.toWord(key.Matches(m, km.WordForward), false)
		return nil, ""
	case key.Matches(m, km.SelectWordForward, km.SelectWordBackward):
		t.toWord(key.Matches(m, km.SelectWordForward), true)
		return nil, ""
	}
	switch m.String() {
	case "ctrl+z":
		t.Undo()
	case "ctrl+y":
		t.Redo()
	case "ctrl+v", "ctrl+shift+v":
		return readClipboard(t), ""
	case "ctrl+c", "ctrl+shift+c":
		s, _ := t.toCopy()
		return copyText(s), ""
	case "ctrl+x":
		return t.cut()
	case "tab":
		return nil, t.paste("\t")
	case "delete":
		// The text area also removes the line break if it deletes the last
		// character of a line. It does not do that with a selection.
		row, col := t.ta.Line(), t.ta.Column()
		if !t.ta.HasSelection() && col < len(t.line()) {
			t.ta.ClearSelection()
			t.arrow(true, true)
		}
		return t.updateFrom(row, col, m)
	default:
		if badText(m.Text) {
			return nil, "No change: the editor cannot keep that character"
		}
		return t.update(m)
	}
	return nil, ""
}

// toCopy returns the selection, or the line of the cursor if there is none. rest
// is the text without that line.
func (t *tab) toCopy() (s string, rest snapshot) {
	if s = t.Selection(); s != "" {
		return s, rest
	}
	text, offset := t.Text(), t.Offset()
	from := strings.LastIndexByte(text[:offset], '\n') + 1
	to := len(text)
	if n := strings.IndexByte(text[from:], '\n'); n >= 0 {
		to = from + n + 1
	}
	s = strings.TrimSuffix(text[from:to], "\n") + "\n"
	if to == len(text) && from > 0 { // the last line: its line break is before it
		from--
	}
	return s, snapshot{text[:from] + text[to:], from}
}

// cut copies the selection or the line, and deletes it.
func (t *tab) cut() (tea.Cmd, string) {
	if t.Text() == "" {
		return nil, ""
	}
	s, rest := t.toCopy()
	if t.ta.HasSelection() {
		_, note := t.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
		return copyText(s), note
	}
	t.push(snapshot{t.Text(), t.Offset()})
	t.redo = nil
	t.set(rest)
	return copyText(s), ""
}

// gutter is the width of the line numbers.
func (t *tab) gutter() int {
	if t.code && !t.bare {
		return gutterW
	}
	return 0
}

func (t *tab) resize(w, h int) {
	t.shown, t.size = nil, [2]int{w, h}
	w -= t.gutter()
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

// skipStyled returns the line without its first n columns. It keeps all style
// codes, so the rest has the same style.
func skipStyled(s string, n int) string {
	var b strings.Builder
	for used := 0; len(s) > 0; {
		if s[0] == 0x1b {
			end := strings.IndexByte(s, 'm') + 1
			if end == 0 {
				end = len(s)
			}
			b.WriteString(s[:end])
			s = s[end:]
			continue
		}
		cluster, cw := ansi.FirstGraphemeCluster(s, widths)
		s = s[len(cluster):]
		if used >= n {
			b.WriteString(cluster)
		} else if used+cw > n { // a wide character that is partly covered
			b.WriteString(strings.Repeat(" ", used+cw-n))
		}
		used += cw
	}
	return b.String()
}

// view draws the visible lines in w columns.
func (t *tab) view(w int, focused bool) []string {
	d := drawState{w, focused, widths, t.dialect}
	if t.shown != nil && t.draw == d {
		return t.shown
	}
	t.shown, t.draw = t.lines(w, focused), d
	return t.shown
}

// wrapLine returns the end of each screen row of a line in w columns, as rune
// positions. The rows must be the rows of the text area, because that moves the
// cursor. So this is its function wrap, without the text.
func wrapLine(line []rune, w int) []int {
	if len(line) < w && !slices.ContainsFunc(line, func(r rune) bool { return r >= 0x80 }) {
		return []int{len(line)}
	}
	var ends []int
	at, word, start, rowW, wordW := 0, 0, 0, 0, 0 // positions and widths
	for g := uniseg.NewGraphemes(string(line)); g.Next(); {
		r := g.Runes()
		if len(r) == 1 && unicode.IsSpace(r[0]) {
			if rowW+wordW+1 > w {
				ends = append(ends, word)
				start, rowW = word, 0
			}
			at++
			rowW += wordW + 1
			word, wordW = at, 0
			continue
		}
		at += len(r)
		wordW = uniseg.StringWidth(string(line[word:at]))
		if wordW+g.Width() > w {
			if word > start {
				ends = append(ends, word)
				start, rowW = word, 0
			}
			rowW += wordW
			word, wordW = at, 0
		}
	}
	switch {
	case rowW+wordW > w:
		ends = append(ends, word)
	case rowW+wordW == w:
		ends = append(ends, at)
	}
	return append(ends, at)
}

// lines draws the rows on the screen: the line number, and the text with its
// colors, the selection and the cursor.
func (t *tab) lines(w int, focused bool) []string {
	top, h, textW := t.ta.ScrollYOffset(), t.ta.Height(), t.ta.Width()
	text := t.Text()
	var classes []class
	if t.code {
		if t.classText != text || t.classes == nil || t.classDialect != t.dialect {
			t.classText, t.classDialect, t.classes = text, t.dialect, classify(t.dialect, text)
		}
		classes = t.classes
	}
	start, end, selected := t.ta.Selection()
	info := t.ta.LineInfo()
	var out []string
	row, offset := 0, 0
	for n, raw := range strings.Split(t.ta.Value(), "\n") {
		if len(out) == h {
			break
		}
		line := []rune(raw)
		from := 0
		for i, to := range wrapLine(line, textW) {
			if row >= top && len(out) < h {
				number := ""
				if i == 0 {
					number = strconv.Itoa(n + 1)
				}
				out = append(out, t.row(rowPart{line: line, from: from, to: to, number: number, w: w,
					offset: offset, classes: classes, current: n == t.ta.Line(),
					cursor: cursorIn(focused && !selected && n == t.ta.Line() && i == info.RowOffset, from+info.ColumnOffset),
					marked: func(col int) bool {
						p := textarea.Position{Row: n, Col: col}
						return selected && !before(p, start) && before(p, end)
					}}))
			}
			from = to
			row++
		}
		offset += len(toText(raw)) + 1
	}
	for len(out) < h {
		out = append(out, strings.Repeat(" ", w))
	}
	return out
}

func cursorIn(here bool, col int) int {
	if here {
		return col
	}
	return -1
}

func before(p, q textarea.Position) bool { return p.Row < q.Row || p.Row == q.Row && p.Col < q.Col }

// rowPart is one screen row of the editor.
type rowPart struct {
	line     []rune
	from, to int
	number   string
	w        int
	offset   int // the byte position of the line in the text
	classes  []class
	current  bool
	cursor   int // the column of the cursor, or -1
	marked   func(col int) bool
}

func (t *tab) row(p rowPart) string {
	var b strings.Builder
	w := p.w
	if t.gutter() > 0 {
		style := th.lineNo
		if p.current {
			style = th.lineNoOn
		}
		fmt.Fprintf(&b, "%s%*s%s ", style, gutterW-1, p.number, reset)
		w -= gutterW
	}
	at := p.offset
	at += len(toText(string(p.line[:p.from])))
	base := ""
	if p.current && t.gutter() > 0 {
		base = th.current
	}
	last, used := "", 0
	b.WriteString(base)
	put := func(style, s string) {
		if style != last {
			b.WriteString(reset + base + style)
			last = style
		}
		b.WriteString(s)
		used += widths.StringWidth(s)
	}
	rest := string(p.line[p.from:p.to])
	for col := p.from; rest != ""; {
		cluster, _ := ansi.FirstGraphemeCluster(rest, ansi.GraphemeWidth)
		rest = rest[len(cluster):]
		style := ""
		if p.classes != nil {
			style = th.syntax[p.classes[at]]
		}
		next := col + utf8.RuneCountInString(cluster)
		switch {
		case p.cursor >= col && p.cursor < next:
			style = reverse
		case p.marked(col):
			style = th.marked
		}
		at += len(toText(cluster))
		col = next
		if cluster == tabMark {
			cluster = tabDrawn
			if style == "" {
				style = th.muted
			}
		}
		put(style, cluster)
	}
	if p.cursor == p.to {
		put(reverse, " ")
	}
	put("", "")
	if base != "" {
		put("", strings.Repeat(" ", max(w-used, 0)))
		b.WriteString(reset)
	}
	return fitMark(b.String(), p.w)
}

// fitMark is fitStyled with a mark at the end if a visible character is lost.
func fitMark(s string, w int) string {
	line, lost := fitStyled(s, w)
	if lost && w > 0 {
		line, _ = fitStyled(s, w-1)
		line += reset + "…"
	}
	return line
}

// openedMsg is the result of a file read.
type openedMsg struct {
	path  string
	file  *workspace.File
	focus bool
	input int // App.inputs at the start of the read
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

// openFile shows the file in a tab and moves the focus to the editor. It also
// reads a file with a tab, because a different program can have changed it.
func (a *App) openFile(path string) tea.Cmd {
	a.inputs++ // a read that started before must not take the focus
	if i := a.findTab(path); i >= 0 {
		a.active, a.focus = i, editorID
	}
	return a.readFile(path, true)
}

func (a *App) readFile(path string, focus bool) tea.Cmd {
	input := a.inputs
	return func() tea.Msg {
		f, err := workspace.ReadFile(path)
		return openedMsg{filepath.Clean(path), f, focus, input, err}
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
		a.note("Cannot open: " + reason(m.err))
		return
	}
	i := a.findTab(m.path) // a second enter can come before the first read ends
	if i < 0 {
		t, block := editTab(m.file)
		if block != "" {
			a.note("No edit: " + block + ". Press r in Files to run it.")
			return
		}
		t.connKey = a.choiceKey(t.file.Path)
		// A script cannot run on a default connection for SQL. It takes the
		// current one, if that fits.
		if c, _ := a.lookup(a.standard()); a.choices[t.connKey] == "" && wrongFile(c, t.file.Path) != "" {
			if now, ok := a.lookup(a.current()); ok && wrongFile(now, t.file.Path) == "" {
				a.choose(t.connKey, now.Name)
			}
		}
		// An empty temporary tab was only a place to type.
		a.tabs = slices.DeleteFunc(a.tabs, func(t *tab) bool { return t.temp && t.pane == nil && t.Text() == "" && len(t.undo) == 0 })
		a.active = max(min(a.active, len(a.tabs)-1), 0)
		a.tabs = append(a.tabs, t)
		i = len(a.tabs) - 1
		a.resize()
	} else if m.input == a.inputs && !a.tabs[i].file.Same(m.file) { // a late read can be older than a save
		a.readAgain(i, m.file)
	}
	// After a key, a paste or a newer open, the user works on something else.
	// The late file must not get the text.
	if m.input != a.inputs {
		return
	}
	a.active = i
	if m.focus {
		a.focus = editorID
	}
}

// readAgain puts the text on disk in the clean tab i. The history starts new,
// and the cursor stays near its line. Unsaved text stays.
func (a *App) readAgain(i int, f *workspace.File) {
	old, changed := a.tabs[i], filepath.Base(f.Path)+" is different on disk"
	if old.Dirty() {
		a.note(changed + ". The tab keeps your text.")
		return
	}
	t, block := editTab(f)
	if block != "" {
		a.note(changed + ". The tab stays, because " + block + ".")
		return
	}
	t.connKey = old.connKey
	t.GoTo(old.ta.Line() + 1)
	a.tabs[i] = t
	a.resize()
}

// resize gives the active tab the size of the editor panel. The other tabs get
// it when they show.
func (a *App) resize() {
	if a.width == 0 || a.small() {
		return
	}
	if r, t := a.areas().text, a.tab(); t != nil && t.pane == nil && t.size != [2]int{r.w, r.h} {
		t.resize(r.w, r.h)
	}
	if a.dialog != nil && a.dialog.edit != nil {
		a.dialog.edit.resize(a.width, a.height)
	}
}

// label returns the name of tab i. Two files with the same name get their path.
func (a *App) label(i int) string {
	if p := a.tabs[i].pane; p != nil {
		return cleanCell(p.name())
	}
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

func (a *App) editorKey(m tea.KeyPressMsg) tea.Cmd {
	t := a.tab()
	if t == nil {
		a.msg = "Open a file first"
		return nil
	}
	switch k := m.String(); k {
	case "ctrl+r", "ctrl+enter", "ctrl+l", "f5":
		return a.runEditor(k)
	case "ctrl+space":
		return a.openComplete()
	}
	cmd, note := t.key(m)
	a.msg = note
	return cmd
}

// save writes the tab to its file. It runs in Update, because Write changes the
// File.
func (a *App) save(t *tab, force bool) tea.Cmd {
	if t.pane != nil {
		return t.pane.key(a, keyPress("ctrl+s"), false)
	}
	if t.temp {
		a.askName(t, "", "")
		return nil
	}
	_, statErr := os.Lstat(t.file.Path)
	err := t.file.Write(t.Text(), force)
	switch {
	case errors.Is(err, workspace.ErrChanged):
		a.ask(filepath.Base(t.file.Path)+" changed or was deleted on disk. Replace it with your text?",
			func() tea.Cmd { return a.save(t, true) })
	case err != nil:
		a.note("Save failed: " + reason(err))
	case errors.Is(statErr, fs.ErrNotExist): // a new file
		return a.loadFiles()
	}
	return nil
}

func (a *App) closeTab(t *tab) {
	if t.pane != nil {
		t.pane.close()
		delete(a.choices, t.connKey)
	}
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
			func() tea.Cmd { a.closeTab(t); return nil })
	default:
		a.closeTab(t)
	}
}

// unsaved returns the names of the files with unsaved text.
func (a *App) unsaved() []string {
	var names []string
	for _, t := range a.tabs {
		if t.Dirty() && !(t.temp && a.kept) {
			names = append(names, filepath.Base(t.file.Path))
		}
	}
	return names
}

// quitReasons tells what a quit loses.
func (a *App) quitReasons() []string {
	var out []string
	if names := a.unsaved(); len(names) == 1 {
		out = append(out, "Unsaved text in "+names[0]+" will be lost.")
	} else if len(names) > 1 {
		out = append(out, fmt.Sprintf("Unsaved text in %d files will be lost.", len(names)))
	}
	var open, active, writes, exports []string
	for _, name := range slices.Sorted(maps.Keys(a.conns)) {
		s := a.conns[name]
		if lost := a.lost(name); lost != "" {
			out = append(out, lost)
		}
		if s.write != nil {
			writes = append(writes, name)
		}
		if s.db != nil && s.db.TxOpen() {
			open = append(open, name)
		}
		if s.export != nil {
			exports = append(exports, name)
		}
		if s.running() {
			active = append(active, name)
		}
	}
	for _, t := range a.tabs {
		if p, ok := t.pane.(*collPane); ok && p.imp != nil {
			out = append(out, "The import into "+p.ns()+" will stop.")
		}
	}
	if len(writes) > 0 {
		out = append(out, "The active write on "+strings.Join(writes, ", ")+" will stop. Check later if it is saved.")
	}
	if len(open) > 0 {
		out = append(out, "The open transaction on "+strings.Join(open, ", ")+" will roll back.")
	}
	if len(active) > 0 {
		out = append(out, "The active query on "+strings.Join(active, ", ")+" will stop.")
	}
	if len(exports) > 0 {
		out = append(out, "The export on "+strings.Join(exports, ", ")+" will stop.")
	}
	return out
}

// keepTemp saves the text of the temporary tabs before the question of a quit, so
// that the question does not name them.
func (a *App) keepTemp() {
	a.kept = a.store != nil && a.saveTemps() == nil
}

func (a *App) askQuit() tea.Cmd {
	a.keepTemp()
	reasons := a.quitReasons()
	switch {
	case a.quitting || len(reasons) == 0:
		return a.quit()
	case a.width > 0 && a.small(): // the question is not visible
		return nil
	}
	a.ask("Quit? "+strings.Join(reasons, " "), a.quit)
	return nil
}

// tempTab makes a tab without a file. The path is only a name, so it is the same
// in all workspaces and it is never the path of a file that the app shows.
func (a *App) tempTab(name string) *tab {
	t := newTab(workspace.NewFile(name))
	t.temp, t.code, t.connKey, t.id = true, true, name, rand.Text()
	return t
}

// tempName returns the name, or a new one if a temporary tab has it.
func (a *App) tempName(name string) string {
	for i := 1; slices.ContainsFunc(a.tabs, func(t *tab) bool { return t.temp && t.file.Path == name }); i++ {
		name = "untitled-" + strconv.Itoa(i)
	}
	return name
}

// newTemp opens a new temporary tab. The user can run SQL in it, and give it a
// name with a save.
func (a *App) newTemp() {
	conn := a.current()
	t := a.tempTab(a.tempName("untitled-1"))
	delete(a.choices, t.connKey)            // of an old tab with this name
	if conn != "" && conn != a.standard() { // the user stays on the connection
		a.choose(t.connKey, conn)
	}
	a.tabs = append(a.tabs, t)
	a.active, a.focus = len(a.tabs)-1, editorID
	a.resize()
}

// firstTab gives the user a place to type if no file is open.
func (a *App) firstTab() {
	if a.Auto && len(a.tabs) == 0 {
		a.newTemp()
	}
}

// askName asks for the file name of a temporary tab. note tells why the last
// name failed.
func (a *App) askName(t *tab, value, note string) {
	a.dialog = &dialog{title: "Save as", question: "File name, in the folder " + safe(filepath.Base(a.w.Root), 40) + ":\n" + note, value: value,
		done: func(value string) tea.Cmd { return a.saveAs(t, value) }}
}

const hiddenFolder = "The Files panel does not show that folder."

// checkFolders tells why a new file cannot be in the folders of name, or "".
// name is a clean local path.
func (a *App) checkFolders(name string) string {
	parts := strings.Split(filepath.ToSlash(name), "/")
	dir := a.w.Root // the root can be a link
	for i, part := range parts[:len(parts)-1] {
		if workspace.SkipFolder(strings.Join(parts[:i+1], "/")) {
			return hiddenFolder
		}
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist): // the save makes it
		case err != nil:
			return reason(err)
		// A link can go out of the workspace. A junction is irregular.
		case info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0:
			return hiddenFolder
		case !info.IsDir():
			return part + " is a file, not a folder."
		}
	}
	return ""
}

// saveAs gives a temporary tab its file, and saves it.
func (a *App) saveAs(t *tab, value string) tea.Cmd {
	name := strings.TrimSpace(value)
	ext := ".sql"
	if c, _ := a.lookup(a.choices[t.connKey]); c.Driver == "mongodb" {
		ext = ".js"
	} else if d, _ := a.lookup(a.standard()); a.choices[t.connKey] == "" && d.Driver == "mongodb" {
		ext = ".js"
	}
	if name != "" && !strings.EqualFold(filepath.Ext(name), ".sql") && !workspace.IsScript(name) {
		name += ext
	}
	note := ""
	switch {
	case name == "" || filepath.Ext(name) == filepath.Base(name) || cleanCell(name) != name:
		note = "Give a file name."
	case !filepath.IsLocal(name):
		note = "The path is outside the workspace."
	default:
		note = a.checkFolders(filepath.Clean(name))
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
		a.askName(t, value, note)
		return nil
	}
	t.file, t.temp = workspace.NewFile(path), false
	key := a.choiceKey(path)
	if name, ok := a.choices[t.connKey]; ok { // the connection stays
		a.choices[key] = name
		delete(a.choices, t.connKey)
	}
	t.connKey = key
	return a.save(t, false)
}
