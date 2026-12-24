package workspace

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	maxRecent     = 20
	maxHistorySQL = 1 << 20
)

// TempFile is a tab without a file on disk. All workspaces have the same ones.
type TempFile struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Text   string `json:"text"`
	Cursor int    `json:"cursor,omitempty"`
	Conn   string `json:"connection,omitempty"`
}

// State is what the app restores for one workspace. The paths are relative to
// the root, with "/". Active counts the open files, and then the temporary tabs.
type State struct {
	OpenFiles []string          `json:"open_files,omitempty"`
	Active    int               `json:"active,omitempty"`
	Cursors   map[string]int    `json:"cursors,omitempty"` // byte offsets
	Conns     map[string]string `json:"connections,omitempty"`
	Default   string            `json:"default,omitempty"` // takes the place of the global default
}

// HistoryEntry is one statement that ran.
type HistoryEntry struct {
	Time   time.Time `json:"time"`
	Conn   string    `json:"connection"`
	SQL    string    `json:"sql"`
	Millis int64     `json:"millis"`
	Error  string    `json:"error,omitempty"`
}

// Store keeps the saved state and the history in one folder of the user.
type Store struct{ dir string }

// OpenStore returns the store in dir. It creates no file.
func OpenStore(dir string) *Store { return &Store{dir} }

type savedWorkspace struct {
	Root string `json:"root"`
	State
	OldTemp []TempFile `json:"temp,omitempty"` // of versions that had them in the workspace
}

// stateFile is the content of state.json. The newest workspace is first.
type stateFile struct {
	Workspaces []savedWorkspace `json:"workspaces"`
	Layout     Layout           `json:"layout,omitzero"`
	Temp       []TempFile       `json:"temporary,omitempty"`
}

// Layout has the sizes of the panels. 0 is the default size.
type Layout struct {
	Side   int `json:"side,omitempty"`   // the columns of the side bar
	Schema int `json:"schema,omitempty"` // the percent of the side bar
	Editor int `json:"editor,omitempty"` // the percent of the height
}

// SameRoot tells if two paths name one workspace. Windows ignores the letter
// case of a path.
func SameRoot(a, b string) bool { return rootKey(a) == rootKey(b) }

func rootKey(root string) string {
	root = filepath.Clean(root)
	if runtime.GOOS == "windows" {
		root = strings.ToLower(root)
	}
	return root
}

func (f *stateFile) index(root string) int {
	return slices.IndexFunc(f.Workspaces, func(w savedWorkspace) bool { return SameRoot(w.Root, root) })
}

func (s *Store) statePath() string { return filepath.Join(s.dir, "state.json") }

// read reads state.json. It renames a file that is not valid to state.json.bad.
func (s *Store) read() (stateFile, error) {
	var f stateFile
	data, err := os.ReadFile(s.statePath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return f, nil
	case err != nil:
		return f, err
	}
	if json.Unmarshal(data, &f) != nil {
		return stateFile{}, os.Rename(s.statePath(), s.statePath()+".bad")
	}
	for i := range f.Workspaces {
		w := &f.Workspaces[i]
		for _, t := range w.OldTemp {
			t.ID, t.Conn = oldID(w.Root, t.Name), w.Conns[t.Name]
			delete(w.Conns, t.Name)
			f.Temp = append(f.Temp, t)
		}
		w.OldTemp = nil
	}
	return f, nil
}

// oldID is the same for each read, until a write moves the tab.
func oldID(root, name string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(rootKey(root)+"\x00"+name)))[:26]
}

// Temps returns the temporary tabs.
func (s *Store) Temps() []TempFile {
	f, _ := s.read()
	return f.Temp
}

// SaveTemps writes the temporary tabs of this window. was has the tabs as the
// window last read or wrote them. A different window can have changed the file:
// its new tabs and its new text stay. If both changed one tab, both texts stay,
// and SaveTemps gives the tab in now a new ID.
func (s *Store) SaveTemps(was, now []TempFile) error {
	if len(was) == 0 && len(now) == 0 {
		return nil
	}
	f, err := s.read()
	if err != nil {
		return err
	}
	index := func(list []TempFile, id string) int {
		return slices.IndexFunc(list, func(t TempFile) bool { return t.ID == id })
	}
	for _, old := range was {
		if i := index(f.Temp, old.ID); i >= 0 && index(now, old.ID) < 0 && f.Temp[i].Text == old.Text {
			f.Temp = slices.Delete(f.Temp, i, i+1) // the user closed it
		}
	}
	for n := range now {
		i, o := index(f.Temp, now[n].ID), index(was, now[n].ID)
		same := o >= 0 && was[o].Text == now[n].Text // this window did not change it
		switch {
		case i < 0 && same: // a different window closed it
		case i < 0:
			f.Temp = append(f.Temp, now[n])
		case o >= 0 && f.Temp[i].Text == was[o].Text || f.Temp[i].Text == now[n].Text:
			f.Temp[i] = now[n]
		case !same:
			now[n].ID = rand.Text()
			f.Temp = append(f.Temp, now[n])
		}
	}
	return s.write(f)
}

// ConnectionsFile returns the path of the connections of all workspaces.
func (s *Store) ConnectionsFile() string { return filepath.Join(s.dir, "connections.toml") }

// ImportConnections copies the connections of older versions, which had them in
// the workspaces, to the file of all workspaces. It does this only while that
// file does not exist, and it does not change the old files. It reads the
// workspace at root and the recent ones. The text is for the user.
func (s *Store) ImportConnections(root string) (string, error) {
	if _, err := os.Stat(s.ConnectionsFile()); !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	f, err := s.read()
	if err != nil {
		return "", err
	}
	all := &Workspace{MaxRows: defaultMaxRows, path: s.ConnectionsFile()}
	var renamed, failed []string
	roots := []string{root}
	for _, w := range f.Workspaces {
		if !SameRoot(w.Root, root) {
			roots = append(roots, w.Root)
		}
	}
	for _, root := range roots {
		w, err := Load(root, OldFile(root))
		if err != nil {
			failed = append(failed, OldFile(root))
			continue
		}
		names := map[string]string{} // the new names
		for _, c := range w.Connections {
			if c.Driver == "sqlite" && c.Path != "" && !filepath.IsAbs(c.Path) {
				c.Path = filepath.Join(w.Root, filepath.FromSlash(c.Path))
			}
			old := c.Name
			// Two folders often have the same connection with a different name.
			if i := slices.IndexFunc(all.Connections, func(o Connection) bool { o.Name = c.Name; return o == c }); i >= 0 {
				names[old] = all.Connections[i].Name
				continue
			}
			for i := 1; ; i++ {
				other, used := all.Find(c.Name)
				if !used {
					all.Connections = append(all.Connections, c)
				}
				if !used || other == c {
					break
				}
				c.Name = old + " (" + filepath.Base(w.Root) + ")"
				if i > 1 {
					c.Name = fmt.Sprintf("%s (%s %d)", old, filepath.Base(w.Root), i)
				}
			}
			if names[old] = c.Name; c.Name != old {
				renamed = append(renamed, c.Name)
			}
		}
		// The files of the workspace keep their connection.
		standard := names[w.Default]
		if len(all.Connections) > 0 && all.Default == "" {
			all.Default, all.MaxRows = standard, w.MaxRows
		}
		if i := f.index(root); i >= 0 {
			state := &f.Workspaces[i].State
			for file, name := range state.Conns {
				state.Conns[file] = cmp.Or(names[name], name)
			}
			for t := range f.Temp {
				if temp := &f.Temp[t]; temp.ID == oldID(root, temp.Name) {
					temp.Conn = cmp.Or(names[temp.Conn], temp.Conn, standard)
				}
			}
			if standard != all.Default {
				state.Default = standard
			}
		}
	}
	text := ""
	if len(failed) > 0 {
		text = " Not valid, so not copied: " + strings.Join(failed, ", ") + "."
	}
	if len(all.Connections) == 0 {
		return strings.TrimSpace(text), nil
	}
	if len(renamed) > 0 {
		text = " New names: " + strings.Join(renamed, ", ") + "." + text
	}
	if err := all.Save(); err != nil {
		return "", err
	}
	return "All workspaces now have the same connections." + text, s.write(f)
}

// Load returns the state of the workspace. It is empty if there is none, or if
// the app cannot read it.
func (s *Store) Load(root string) State {
	f, err := s.read()
	if i := f.index(root); err == nil && i >= 0 {
		return f.Workspaces[i].State
	}
	return State{}
}

// Save writes the state of the workspace and makes it the newest one.
func (s *Store) Save(root string, state State) error { return s.put(root, &state) }

// Visit makes the workspace the newest one and keeps its state.
func (s *Store) Visit(root string) error { return s.put(root, nil) }

// put reads the file directly before the write, so it keeps the changes of
// other programs.
func (s *Store) put(root string, state *State) error {
	f, err := s.read()
	if err != nil {
		return err
	}
	w := savedWorkspace{Root: root}
	if i := f.index(root); i >= 0 {
		w.State = f.Workspaces[i].State
		f.Workspaces = slices.Delete(f.Workspaces, i, i+1)
	}
	if state != nil {
		w.State = *state
	}
	f.Workspaces = slices.Insert(f.Workspaces, 0, w)
	f.Workspaces = f.Workspaces[:min(len(f.Workspaces), maxRecent)]
	return s.write(f)
}

// Layout returns the saved sizes of the panels.
func (s *Store) Layout() Layout {
	f, _ := s.read()
	return f.Layout
}

// SaveLayout writes the sizes of the panels for all workspaces.
func (s *Store) SaveLayout(l Layout) error {
	f, err := s.read()
	if err != nil {
		return err
	}
	f.Layout = l
	return s.write(f)
}

func (s *Store) write(f stateFile) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	return writeFile(s.statePath(), data, 0o600)
}

// Recent returns the roots of the workspaces, the newest first.
func (s *Store) Recent() []string {
	f, _ := s.read()
	var roots []string
	for _, w := range f.Workspaces {
		roots = append(roots, w.Root)
	}
	return roots
}

func (s *Store) historyPath(root string) string {
	sum := sha256.Sum256([]byte(rootKey(root)))
	return filepath.Join(s.dir, "history", fmt.Sprintf("%x.jsonl", sum[:8]))
}

// AddHistory adds one line with one write. An entry with very long SQL is not
// kept. A line that an old write did not end stays alone.
func (s *Store) AddHistory(root string, e HistoryEntry) error {
	if len(e.SQL) > maxHistorySQL {
		return nil
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	path := s.historyPath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(appendLine(f, line), f.Close())
}

func appendLine(f *os.File, line []byte) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if size := info.Size(); size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err = f.Write(append(line, '\n'))
	return err
}

// History returns limit entries at most, the newest first. It skips damaged
// lines.
func (s *Store) History(root string, limit int) ([]HistoryEntry, error) {
	// ponytail: reads the whole file. Read blocks from the end if a large
	// history opens slowly.
	data, err := os.ReadFile(s.historyPath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(data, []byte("\n"))
	var out []HistoryEntry
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		var e HistoryEntry
		if json.Unmarshal(lines[i], &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}
