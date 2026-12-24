// Package workspace owns the files of a workspace folder, the connections and
// the saved state.
package workspace

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

const defaultMaxRows = 1000

// Connection is one database connection. It has no password.
type Connection struct {
	Name     string `toml:"name"`
	Driver   string `toml:"driver"`
	Host     string `toml:"host,omitempty"`
	Port     int    `toml:"port,omitzero"`
	User     string `toml:"user,omitempty"`
	Database string `toml:"database,omitempty"`
	Path     string `toml:"path,omitempty"`
	TLS      string `toml:"tls,omitempty"`
	ReadOnly bool   `toml:"read_only,omitempty"`
	// These are only for MongoDB. URI has no login.
	URI    string `toml:"uri,omitempty"`
	SSH    string `toml:"ssh,omitempty"` // user@host:port
	SSHKey string `toml:"ssh_key,omitempty"`
	Proxy  string `toml:"proxy,omitempty"`
}

// Workspace is a folder with SQL files, and the connections. All workspaces
// have the same connections: they are in one file of the user.
type Workspace struct {
	Root        string       `toml:"-"`
	Default     string       `toml:"default,omitempty"`
	MaxRows     int          `toml:"max_rows"`
	Connections []Connection `toml:"connection"`

	path string            // the file with the connections; "" without a config folder
	hash [sha256.Size]byte // of the file at the load or the save; zero without a file
}

// File returns the path of the file with the connections.
func (w *Workspace) File() string { return w.path }

// OldFile returns the path of the connections in versions that had them in the
// workspace.
func OldFile(root string) string {
	return filepath.Join(root, ".dbterm", "workspace.toml")
}

// Load opens the workspace at root with the connections of the file at path. It
// creates no file.
func Load(root, path string) (*Workspace, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	w := &Workspace{Root: root, MaxRows: defaultMaxRows, path: path}
	if path == "" {
		return w, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return w, nil
	}
	if err != nil {
		return nil, err
	}
	w.hash = sha256.Sum256(data)
	meta, err := toml.Decode(string(data), w)
	if err != nil {
		// The message of the library can quote a password. Report only the line.
		var pe toml.ParseError
		if errors.As(err, &pe) {
			return nil, fmt.Errorf("%s: line %d: not valid", path, pe.Position.Line)
		}
		// A type error starts with the line and the key. The value comes after.
		if where, _, ok := strings.Cut(err.Error(), "): "); ok {
			return nil, fmt.Errorf("%s: %s): the value is not valid", path, where)
		}
		return nil, fmt.Errorf("%s: a value is not valid", path)
	}
	// Save removes unknown keys, so do not accept them.
	if keys := meta.Undecoded(); len(keys) > 0 {
		return nil, fmt.Errorf("%s: unknown key %q", path, keys[0].String())
	}
	if err := w.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return w, nil
}

func (w *Workspace) check() error {
	if w.MaxRows < 1 {
		return errors.New("max_rows must be 1 or more")
	}
	seen := map[string]bool{}
	for i, c := range w.Connections {
		switch {
		case c.Name == "":
			return fmt.Errorf("connection %d has no name", i+1)
		case seen[c.Name]:
			return fmt.Errorf("two connections have the name %q", c.Name)
		case c.Driver != "postgres" && c.Driver != "mysql" && c.Driver != "sqlite" && c.Driver != "mongodb":
			return fmt.Errorf("connection %q: unknown driver %q", c.Name, c.Driver)
		case strings.Contains(c.URI, "@"):
			return fmt.Errorf("connection %q: uri must not have a login. Write the name in user, and type the password in the app", c.Name)
		}
		seen[c.Name] = true
	}
	if w.Default != "" && !seen[w.Default] {
		return fmt.Errorf("default names the unknown connection %q", w.Default)
	}
	return nil
}

// Save writes the connections. It does not keep the comments of the old file.
// If the file on disk is not the file of the load, Save changes nothing and
// returns ErrChanged.
func (w *Workspace) Save() error {
	path := w.path
	if path == "" {
		return errors.New("there is no config folder")
	}
	if err := w.check(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(w); err != nil {
		return err
	}
	old := File{Path: path, hash: w.hash, isNew: w.hash == [sha256.Size]byte{}}
	if err := old.checkDisk(); err != nil {
		return err
	}
	if err := writeFile(path, buf.Bytes(), modeOf(path)); err != nil {
		return err
	}
	w.hash = sha256.Sum256(buf.Bytes())
	return nil
}

// Find returns the connection with the name.
func (w *Workspace) Find(name string) (Connection, bool) {
	i := slices.IndexFunc(w.Connections, func(c Connection) bool { return c.Name == name })
	if i < 0 {
		return Connection{}, false
	}
	return w.Connections[i], true
}

func isSQL(path string) bool { return strings.EqualFold(filepath.Ext(path), ".sql") }

// IsScript tells if the file has text for the MongoDB shell.
func IsScript(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".js" || ext == ".mongodb"
}

// shellText finds text for the MongoDB shell.
var shellText = regexp.MustCompile(`(?m)^[ \t]*(use[ \t]+["']?\w|show[ \t]+(dbs|databases|collections))|\bdb\s*\.\s*(\w+\s*\.\s*)?(aggregate|bulkWrite|count|create|delete|distinct|drop|find|get|insert|replace|runCommand|update)|@conn\b`)

// isShell reads the start of a .js file. Most of them belong to programs and web
// pages, and the list must not show these. A file that is empty is new.
func isShell(fsys fs.FS, path string) bool {
	f, err := fsys.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	start, err := io.ReadAll(io.LimitReader(f, 32<<10))
	return err == nil && (len(bytes.TrimSpace(start)) == 0 || shellText.Match(start))
}

// clearly tells that the name of the file is only for MongoDB.
func clearly(path string) bool {
	path = strings.ToLower(path)
	return strings.HasSuffix(path, ".mongodb") || strings.HasSuffix(path, ".mongodb.js") || strings.HasSuffix(path, ".mongo.js")
}

// SkipFolder tells if the app does not show the folder. path is relative to the
// root, with "/". These folders have the files of programs, not of the user.
func SkipFolder(path string) bool {
	name := path[strings.LastIndexByte(path, '/')+1:]
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "$") || strings.EqualFold(name, "node_modules") ||
		strings.EqualFold(name, "AppData") || strings.EqualFold(path, "go/pkg") || strings.HasSuffix(strings.ToLower(path), "/go/pkg")
}

// SQLFiles returns the .sql files and the MongoDB scripts of the workspace,
// relative to the root, with "/". It skips the folders of SkipFolder, and
// folders that it cannot read. It also skips a .js file without a command for
// MongoDB. Below a package.json, a .js file is a part of a
// program, so it needs a name that is only for MongoDB.
func (w *Workspace) SQLFiles() ([]string, error) {
	// WalkDir on a DirFS follows a root that is a link or a junction.
	return sqlFiles(w.Root, os.DirFS(w.Root))
}

func sqlFiles(root string, fsys fs.FS) ([]string, error) {
	var files, programs []string
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path != "." {
				return fs.SkipDir
			}
			return err
		}
		if path == "." && !d.IsDir() {
			return fmt.Errorf("%s is not a folder", root)
		}
		if d.IsDir() {
			if path != "." && SkipFolder(path) {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() == "package.json" {
			programs = append(programs, strings.TrimSuffix(path, d.Name()))
		}
		if !isSQL(path) && !IsScript(path) {
			return nil
		}
		if IsScript(path) && !clearly(path) && !isShell(fsys, path) {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if info, err := fs.Stat(fsys, path); err != nil || info.IsDir() {
				return nil
			}
		}
		files = append(files, path)
		return nil
	})
	files = slices.DeleteFunc(files, func(path string) bool {
		return IsScript(path) && !clearly(path) && slices.ContainsFunc(programs, func(dir string) bool { return strings.HasPrefix(path, dir) })
	})
	slices.Sort(files)
	return files, err
}

// ResolveArg reads the command line argument. It returns the workspace root
// and, if the argument is a file, the SQL file to open or the SQLite database.
// All paths are absolute.
func ResolveArg(arg string) (root, openFile, sqlitePath string, err error) {
	path, err := filepath.Abs(arg) // "" gives the current folder
	if err != nil {
		return "", "", "", err
	}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		return "", "", "", err
	case info.IsDir():
		return path, "", "", nil
	case info.Mode().IsRegular() && (isSQL(path) || IsScript(path)):
		return filepath.Dir(path), path, "", nil
	case info.Mode().IsRegular():
		ok, err := isSQLite(path)
		if err != nil {
			return "", "", "", err
		}
		if ok {
			cwd, err := os.Getwd()
			if err != nil {
				return "", "", "", err
			}
			return cwd, "", path, nil
		}
	}
	return "", "", "", fmt.Errorf("%s is not a folder, a .sql or .js file, or a SQLite database", path)
}

func isSQLite(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	const header = "SQLite format 3\x00"
	buf := make([]byte, len(header))
	if _, err := io.ReadFull(f, buf); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return false, err
	}
	return string(buf) == header, nil
}
