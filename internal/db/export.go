package db

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"dbterm/internal/sqltext"
)

// exporter writes one result as CSV or JSON, row by row.
type exporter struct {
	out     *bufio.Writer
	csv     *csv.Writer // nil for JSON
	keys    []string    // the JSON name of each column, with quotes and the colon
	started bool
	rows    int64
}

func newExporter(w io.Writer, format string) (*exporter, error) {
	e := &exporter{out: bufio.NewWriter(w)}
	switch format {
	case "csv":
		e.csv = csv.NewWriter(e.out) // it uses e.out as its buffer
	case "json":
	default:
		return nil, fmt.Errorf("unknown format %q", format)
	}
	return e, nil
}

// exportText is the text of a value that is not NULL. Binary data, and text
// that is not UTF-8, show as hexadecimal digits, so no byte changes.
func exportText(c Cell) string {
	switch {
	case c.Binary:
		return fmt.Sprintf("0x%X", c.Raw)
	case !utf8.ValidString(c.Text):
		return fmt.Sprintf("0x%X", c.Text)
	}
	return c.Text
}

func jsonText(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(s) // a string has no error
	return strings.TrimSuffix(b.String(), "\n")
}

// uniqueNames gives a second column with the same name the end _2, then _3. A
// new name is never the name of a different column.
func uniqueNames(columns []string) []string {
	names := make([]string, len(columns))
	for i, c := range columns {
		names[i] = exportText(Cell{Text: c})
	}
	out := slices.Clone(names)
	used := map[string]bool{}
	for i, name := range names {
		for n := 2; used[out[i]] || out[i] != name && slices.Contains(names, out[i]); n++ {
			out[i] = name + "_" + strconv.Itoa(n)
		}
		used[out[i]] = true
	}
	return out
}

func (e *exporter) start(columns []string) error {
	e.started = true
	if e.csv != nil {
		header := make([]string, len(columns))
		for i, c := range columns {
			header[i] = exportText(Cell{Text: c})
		}
		return e.record(header)
	}
	for _, name := range uniqueNames(columns) {
		e.keys = append(e.keys, jsonText(name)+":")
	}
	_, err := e.out.WriteString("[")
	return err
}

func (e *exporter) record(fields []string) error {
	// The package writes an empty line for one empty field, and a reader skips
	// that line.
	if len(fields) == 1 && fields[0] == "" {
		e.csv.Flush()
		_, err := e.out.WriteString("\"\"\n")
		return errors.Join(e.csv.Error(), err)
	}
	return e.csv.Write(fields)
}

func (e *exporter) row(row []Cell) error {
	e.rows++
	if e.csv != nil {
		fields := make([]string, len(row))
		for i, c := range row {
			if !c.Null {
				fields[i] = exportText(c)
			}
		}
		return e.record(fields)
	}
	sep := ",\n{"
	if e.rows == 1 {
		sep = "\n{"
	}
	e.out.WriteString(sep)
	for i, c := range row {
		if i > 0 {
			e.out.WriteByte(',')
		}
		e.out.WriteString(e.keys[i])
		value := "null"
		if !c.Null {
			value = jsonText(exportText(c))
		}
		e.out.WriteString(value)
	}
	// The buffer keeps the first error.
	_, err := e.out.WriteString("}")
	return err
}

// end writes the rest of the file.
func (e *exporter) end() error {
	if !e.started {
		return errors.New("The result has no columns")
	}
	if e.csv != nil {
		e.csv.Flush()
		return e.csv.Error()
	}
	if e.rows > 0 {
		e.out.WriteString("\n")
	}
	e.out.WriteString("]\n")
	return e.out.Flush()
}

// WriteRows writes the columns and the rows as "csv" or "json".
func WriteRows(w io.Writer, format string, columns []string, rows iter.Seq[[]Cell]) error {
	e, err := newExporter(w, format)
	if err != nil {
		return err
	}
	if err := e.start(columns); err != nil {
		return err
	}
	for row := range rows {
		if err := e.row(row); err != nil {
			return err
		}
	}
	return e.end()
}

// isDate tells if the SQLite driver reads the texts of the column as times.
func isDate(t *sql.ColumnType) bool {
	switch strings.ToUpper(t.DatabaseTypeName()) {
	case "DATE", "DATETIME", "TIMESTAMP":
		return true
	}
	return false
}

// storedText wraps a SQLite SELECT, so that its date columns have the stored
// text. The names, the duplicate names and the order stay. The new lines end a
// comment in the SELECT. The name of the wrapper is not in the SELECT, so it
// does not hide a table of the user.
//
// ponytail: the SELECT starts two times, one time to learn the column types.
func (d *DB) storedText(stmt string, types []*sql.ColumnType) string {
	wrapper := "dbterm_q"
	for strings.Contains(strings.ToLower(stmt), wrapper) {
		wrapper += "_"
	}
	names, columns := make([]string, len(types)), make([]string, len(types))
	for i, t := range types {
		names[i] = "c" + strconv.Itoa(i+1)
		ref := wrapper + "." + names[i]
		column := d.dl.selectColumn(Column{Name: t.Name(), Type: t.DatabaseTypeName()}, ref)
		if column == ref {
			column += " AS " + d.dl.quoteIdent(t.Name())
		}
		columns[i] = column
	}
	return "WITH " + wrapper + "(" + strings.Join(names, ", ") + ") AS (\n" + stmt + "\n) SELECT " +
		strings.Join(columns, ", ") + " FROM " + wrapper
}

// Export runs a SELECT in the session of the user without a row limit, and
// writes the rows as they come. It returns the number of rows.
func (d *DB) Export(ctx context.Context, w io.Writer, format, stmt string) (int64, error) {
	// Only a SELECT can run a second time.
	if sqltext.FirstKeyword(d.Dialect(), stmt) != "SELECT" {
		return 0, errors.New("The app runs only a SELECT again")
	}
	e, err := newExporter(w, format)
	if err != nil {
		return 0, err
	}
	if !d.busy.CompareAndSwap(false, true) {
		return 0, ErrBusy
	}
	defer d.busy.Store(false)
	if r := d.run(ctx, sqltext.Statement{Text: stmt, Line: 1}, 0, true, "", e); r.Err != nil {
		return e.rows, r.Err
	}
	return e.rows, e.end()
}

// ExportTable writes all rows of the table, in the order and with the texts of
// Browse. t comes from Table. It does not use the session of the user.
func (d *DB) ExportTable(ctx context.Context, w io.Writer, format string, t Table) (int64, error) {
	e, err := newExporter(w, format)
	if err != nil {
		return 0, err
	}
	if r := d.browse(ctx, t, e, ""); r.Err != nil {
		return e.rows, r.Err
	}
	return e.rows, e.end()
}
