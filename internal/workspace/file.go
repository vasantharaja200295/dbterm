package workspace

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const bom = "\ufeff"

// The limits of the text area that shows a file.
const (
	// TabMark is a tab in the editor. The text area measures it as two columns,
	// and the editor draws an arrow and a space in its place.
	TabMark  = '⿻'
	MaxLines = 10000 // the row limit of the Bubbles text area
)

// ErrChanged tells that the file on disk is not the file that the app read.
var ErrChanged = errors.New("the file changed on disk")

// File is a SQL file. Text uses LF and has no byte order mark. If EditBlock
// gives a reason, Text keeps the line endings of the file.
type File struct {
	Path, Text string

	bom, crlf bool
	isNew     bool // the file is not on disk
	hash      [sha256.Size]byte
	block     string
}

// NewFile returns a file that is not on disk yet.
func NewFile(path string) *File { return &File{Path: path, isNew: true} }

// ReadFile reads a SQL file.
func ReadFile(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f := &File{Path: path, hash: sha256.Sum256(data)}
	f.Text, f.bom = strings.CutPrefix(string(data), bom)
	f.block = editBlock(f.Text)
	if f.block == "" && strings.Contains(f.Text, "\r\n") {
		f.crlf = true
		f.Text = strings.ReplaceAll(f.Text, "\r\n", "\n")
	}
	return f, nil
}

// IsNew tells if the file is not on disk yet.
func (f *File) IsNew() bool { return f.isNew }

// Same tells if the two reads found the same bytes on disk.
func (f *File) Same(other *File) bool { return f.hash == other.hash }

// EditBlock returns the reason why the editor cannot keep the file exact, or "".
func (f *File) EditBlock() string { return f.block }

func editBlock(s string) string {
	if !utf8.ValidString(s) {
		return "the file is not valid UTF-8"
	}
	crlf, lf := strings.Count(s, "\r\n"), strings.Count(s, "\n")
	if strings.Count(s, "\r") != crlf || crlf != 0 && crlf != lf {
		return "the file has CR or mixed line endings"
	}
	// The text area removes or changes these characters.
	for _, r := range s {
		switch {
		case r == TabMark:
			return "the file contains the ⿻ character"
		case r == utf8.RuneError || unicode.IsControl(r) && !strings.ContainsRune("\t\r\n", r):
			return fmt.Sprintf("the file contains the character %U", r)
		}
	}
	// A final newline makes one more row in the text area.
	if lf >= MaxLines {
		return "the file has more than 10,000 lines"
	}
	return ""
}

// Write saves text, which uses LF, in the format of the file. If force is false
// and the file on disk changed, Write changes nothing and returns ErrChanged.
func (f *File) Write(text string, force bool) error {
	if f.block != "" {
		return fmt.Errorf("cannot save %s: %s", f.Path, f.block)
	}
	if !force {
		if err := f.checkDisk(); err != nil {
			return err
		}
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	out := text
	if f.crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if f.bom {
		out = bom + out
	}
	data := []byte(out)
	if err := writeFile(f.Path, data, modeOf(f.Path)); err != nil {
		return err
	}
	f.Text, f.hash, f.isNew = text, sha256.Sum256(data), false
	return nil
}

func (f *File) checkDisk() error {
	if f.isNew {
		// Lstat also finds a symbolic link that has no target.
		_, err := os.Lstat(f.Path)
		switch {
		case err == nil:
			return ErrChanged
		case errors.Is(err, fs.ErrNotExist):
			return nil
		}
		return err
	}
	data, err := os.ReadFile(f.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrChanged
	case err != nil:
		return err
	case sha256.Sum256(data) != f.hash:
		return ErrChanged
	}
	return nil
}

// modeOf returns the mode of the file at path, or 0644 for a new file.
func modeOf(path string) os.FileMode {
	if info, err := os.Stat(path); err == nil {
		return info.Mode().Perm()
	}
	return 0o644
}

// writeFile replaces the file at path with data.
func writeFile(path string, data []byte, mode os.FileMode) error {
	return Replace(path, mode, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// Replace replaces the file at path with the data that write gives. It writes a
// temporary file in the same folder and renames it, so a failure keeps the old
// file. If path is a symbolic link, Replace writes to its target.
func Replace(path string, mode os.FileMode, write func(io.Writer) error) error {
	if target, e := filepath.EvalSymlinks(path); e == nil {
		path = target
	} else if target, e := os.Readlink(path); e == nil { // the target does not exist
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".dbterm-*.tmp")
	if err != nil {
		return err
	}
	renamed := false
	// Also after a panic of write, no temporary file stays.
	defer func() {
		tmp.Close() // no effect after the Close below
		if !renamed {
			os.Remove(tmp.Name())
		}
	}()
	if err := write(tmp); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	err = os.Rename(tmp.Name(), path)
	renamed = err == nil
	return err
}
