package workspace

import (
	"bytes"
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

// TempFile is a tab without a file on disk.
type TempFile struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Cursor int    `json:"cursor,omitempty"`
}

// State is what the app restores for one workspace. The paths are relative to
// the root, with "/". It has the text of the temporary tabs only.
type State struct {
	Temp      []TempFile        `json:"temp,omitempty"`
	OpenFiles []string          `json:"open_files,omitempty"`
	Active    int               `json:"active,omitempty"`
	Cursors   map[string]int    `json:"cursors,omitempty"` // byte offsets
	Conns     map[string]string `json:"connections,omitempty"`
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
}

// stateFile is the content of state.json. The newest workspace is first.
type stateFile struct {
	Workspaces []savedWorkspace `json:"workspaces"`
	Layout     Layout           `json:"layout,omitzero"`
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
	return f, nil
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
