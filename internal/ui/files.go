package ui

import (
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// list is the cursor and scroll position of a list of rows.
type list struct {
	cursor, top int
	free        bool // the wheel moved the rows, so the cursor can be out of view
}

// key moves the cursor in a list of n rows.
func (l *list) key(k string, n, page int) {
	switch k {
	case "up":
		l.cursor--
	case "down":
		l.cursor++
	case "pgup":
		l.cursor -= page
	case "pgdown":
		l.cursor += page
	case "home":
		l.cursor = 0
	case "end":
		l.cursor = n - 1
	}
	l.free = false
	l.cursor = max(min(l.cursor, n-1), 0)
}

// view draws the rows that are visible. text gives the text of row i. It can
// have style codes, so the text from outside must be clean.
func (l *list) view(n, w, h int, focused bool, text func(i int) string) []string {
	l.cursor = max(min(l.cursor, n-1), 0)
	if l.free {
		l.top = max(min(l.top, n-h), 0)
	} else {
		l.top = max(min(l.top, l.cursor, n-h), l.cursor-h+1, 0)
	}
	var out []string
	for i := l.top; i < min(n, l.top+h); i++ {
		line := fitMark(text(i), w)
		if i == l.cursor {
			style := th.selectedOff
			if focused {
				style = th.selected
			}
			line = paint(style, ansi.Strip(line))
		}
		out = append(out, line)
	}
	return out
}

func marker(open bool) string {
	if open {
		return "▾ "
	}
	return "▸ "
}

// maxOpenFiles is the number of files that the app shows in open folders.
const maxOpenFiles = 40

type filesPanel struct {
	list
	files   []string // relative to the root, with "/"
	closed  map[string]bool
	loading bool
	err     string
	want    string // the file to select after the load
}

type fileRow struct {
	depth      int
	name, path string
	dir, open  bool
}

type filesMsg struct {
	files []string
	err   error
}

func (a *App) loadFiles() tea.Cmd {
	a.files.loading, a.files.err = true, ""
	w := a.w
	return func() tea.Msg {
		files, err := w.SQLFiles()
		return filesMsg{files, err}
	}
}

func (a *App) filesLoaded(m filesMsg) {
	p := &a.files
	p.loading = false
	if m.err != nil {
		p.err = m.err.Error()
		return
	}
	// Keep the cursor on its path, also if the list has new files.
	if rows := p.rows(); p.want == "" && p.cursor < len(rows) {
		p.want = rows[p.cursor].path
	}
	p.files = m.files
	if p.closed == nil && len(p.files) > maxOpenFiles {
		// A long tree hides its top folders, so start with closed folders.
		p.closed = map[string]bool{}
		for _, file := range p.files {
			for i, c := range file {
				if c == '/' && !strings.HasPrefix(p.want, file[:i+1]) {
					p.closed[file[:i]] = true
				}
			}
		}
	}
	if p.want == "" {
		return
	}
	// The argument can have a different letter case than the file.
	for i, r := range p.rows() {
		if r.path == p.want {
			p.cursor = i
			break
		}
		if strings.EqualFold(r.path, p.want) {
			p.cursor = i
		}
	}
	p.want = ""
}

// rows makes the visible tree from the sorted file list.
func (p *filesPanel) rows() []fileRow {
	var rows []fileRow
	seen := map[string]bool{}
next:
	for _, file := range p.files {
		parts := strings.Split(file, "/")
		for depth := range len(parts) - 1 {
			dir := strings.Join(parts[:depth+1], "/")
			if !seen[dir] {
				seen[dir] = true
				rows = append(rows, fileRow{depth, parts[depth], dir, true, !p.closed[dir]})
			}
			if p.closed[dir] {
				continue next
			}
		}
		rows = append(rows, fileRow{depth: len(parts) - 1, name: parts[len(parts)-1], path: file})
	}
	return rows
}

func (a *App) filesKey(k string) tea.Cmd {
	p := &a.files
	rows := p.rows()
	p.key(k, len(rows), a.areas().files.h)
	if k == "f5" && !p.loading {
		return a.loadFiles()
	}
	if k == "r" && !p.loading && p.err == "" && len(rows) > 0 && !rows[p.cursor].dir {
		path := rows[p.cursor].path
		return a.readRun(filepath.Join(a.w.Root, filepath.FromSlash(path)), path)
	}
	if k != "enter" || p.loading {
		return nil
	}
	if p.err != "" || len(rows) == 0 {
		return a.loadFiles()
	}
	if r := rows[p.cursor]; r.dir {
		if p.closed == nil {
			p.closed = map[string]bool{}
		}
		p.closed[r.path] = r.open
	} else {
		return a.openFile(filepath.Join(a.w.Root, filepath.FromSlash(r.path)))
	}
	return nil
}

func (a *App) filesView(w, h int) []string {
	p := &a.files
	switch {
	case p.err != "":
		return wrap(p.err+"\nClick or press enter to try again", w, h)
	case p.loading:
		return wrap("Loading…", w, h)
	case len(p.files) == 0:
		return wrap("No .sql or .js files here.\nctrl+n makes a new file.\nctrl+o opens a folder.", w, h)
	}
	rows := p.rows()
	return p.view(len(rows), w, h, a.focus == filesID, func(i int) string {
		r := rows[i]
		mark, icon := "  ", paint(th.file, icons.file)
		if r.dir {
			mark, icon = marker(r.open), paint(th.folder, icons.folder)
			if r.open {
				icon = paint(th.folder, icons.folderOpen)
			}
		}
		return strings.Repeat("  ", r.depth) + mark + icon + safe(r.name, w)
	})
}
