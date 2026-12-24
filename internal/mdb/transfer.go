package mdb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Source is what an export reads.
type Source struct {
	Database, Coll string
	Query          Query
	Stages         bson.A // if it is not nil, the result of the pipeline
}

func (s Source) command() bson.D {
	if s.Stages != nil {
		return aggregate(s.Coll, s.Stages, s.Query)
	}
	return s.Query.find(s.Coll, 0, 0)
}

// Export writes all documents of the source as "json", "canonical" or "csv".
// fields are the columns or fields to write; nil means all.
func (c *Client) Export(ctx context.Context, w io.Writer, format string, s Source, fields []string) (int64, error) {
	if Writes(s.Stages) {
		return 0, errors.New("The export does not run a pipeline with $out or $merge")
	}
	each := func(f func(bson.D) error) error {
		var failed error
		err := c.Each(ctx, s.Database, s.command(), func(d bson.D) bool {
			failed = f(d)
			return failed == nil
		})
		return errors.Join(failed, err)
	}
	return WriteDocs(w, format, fields, each)
}

// WriteDocs writes the documents that each gives. For CSV it asks two times,
// because the first line needs the names of all columns.
func WriteDocs(w io.Writer, format string, fields []string, each func(func(bson.D) error) error) (n int64, err error) {
	b := bufio.NewWriterSize(w, 1<<16)
	if format == "csv" {
		if fields == nil {
			seen := map[string]bool{}
			if err := each(func(d bson.D) error {
				flatten(d, "", func(path string, _ any) {
					if !seen[path] {
						seen[path] = true
						fields = append(fields, path)
					}
				})
				return nil
			}); err != nil {
				return 0, err
			}
		}
		out := csv.NewWriter(b)
		out.Write(fields)
		row := make([]string, len(fields))
		err = each(func(d bson.D) error {
			clear(row)
			n++
			for i, f := range fields {
				if v, ok := lookup(d, f); ok {
					row[i] = csvText(v)
				}
			}
			return out.Write(row)
		})
		out.Flush()
		return n, errors.Join(err, out.Error(), b.Flush())
	}
	b.WriteString("[")
	err = each(func(d bson.D) error {
		if fields != nil {
			d = project(d, fields)
		}
		raw, err := bson.MarshalExtJSON(d, format == "canonical", false)
		if err != nil {
			return err
		}
		if n > 0 {
			b.WriteString(",")
		}
		n++
		b.WriteString("\n")
		_, err = b.Write(raw)
		return err
	})
	b.WriteString("\n]\n")
	return n, errors.Join(err, b.Flush())
}

// flatten gives each value that is not a document, with its path.
func flatten(d bson.D, prefix string, f func(path string, v any)) {
	for _, e := range d {
		if sub, ok := e.Value.(bson.D); ok && len(sub) > 0 {
			flatten(sub, prefix+e.Key+".", f)
		} else {
			f(prefix+e.Key, e.Value)
		}
	}
}

// lookup finds the value of a path. A name can have a dot itself.
func lookup(d bson.D, path string) (any, bool) {
	for _, e := range d {
		if e.Key == path {
			return e.Value, true
		}
		if rest, ok := strings.CutPrefix(path, e.Key+"."); ok {
			if sub, isDoc := e.Value.(bson.D); isDoc {
				if v, ok := lookup(sub, rest); ok {
					return v, true
				}
			}
		}
	}
	return nil, false
}

func project(d bson.D, fields []string) bson.D {
	out := bson.D{}
	for _, f := range fields {
		if v, ok := lookup(d, f); ok {
			out = put(out, f, v)
		}
	}
	return out
}

// put sets the value at a path, and makes the documents on the way.
func put(d bson.D, path string, v any) bson.D {
	name, rest, nested := strings.Cut(path, ".")
	if !nested || name == "" || rest == "" {
		return append(d, bson.E{Key: path, Value: v})
	}
	for i := range d {
		if sub, ok := d[i].Value.(bson.D); ok && d[i].Key == name {
			d[i].Value = put(sub, rest, v)
			return d
		}
	}
	return append(d, bson.E{Key: name, Value: put(bson.D{}, rest, v)})
}

func csvText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case bson.A, bson.D:
		raw, err := bson.MarshalExtJSON(bson.D{{Key: "v", Value: v}}, false, false)
		if err != nil {
			return Line(v)
		}
		return strings.TrimSuffix(strings.TrimPrefix(string(raw), `{"v":`), "}")
	}
	return Text(v)
}

// ImportColumn is a column of a CSV file. The type "skip" leaves it out.
type ImportColumn struct{ Name, Type string }

// ImportTypes are the types that the user can give to a column.
var ImportTypes = []string{"string", "number", "int", "long", "double", "decimal", "boolean", "date", "objectId", "json", "skip"}

// Import tells how to read a file.
type Import struct {
	Path         string
	CSV          bool
	Delimiter    rune
	Columns      []ImportColumn
	IgnoreEmpty  bool // an empty cell makes no field
	StopOnErrors bool
}

// ImportResult counts the documents.
type ImportResult struct {
	Inserted, Failed int64
	Errors           []string // the first ones
}

func (r *ImportResult) fail(n int64, err error) {
	r.Failed += n
	if len(r.Errors) < 10 {
		r.Errors = append(r.Errors, err.Error())
	}
}

// Inspect finds the format of a file, and the types of the CSV columns.
func Inspect(path string) (Import, error) {
	m := Import{Path: path, IgnoreEmpty: true, StopOnErrors: true}
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<16)
	skipBOM(r)
	start, _ := r.Peek(1 << 15)
	whole := start
	if len(start) == 1<<15 { // the cut can be in a character
		whole = start[:bytes.LastIndexFunc(start, func(r rune) bool { return r < utf8.RuneSelf })+1]
	}
	if !utf8.Valid(whole) {
		return m, errors.New("The file is not UTF-8 text")
	}
	text := bytes.TrimLeft(start, " \t\r\n")
	if len(text) == 0 {
		return m, errors.New("The file is empty")
	}
	if text[0] == '{' || text[0] == '[' {
		return m, nil
	}
	m.CSV, m.Delimiter = true, ','
	first, _, _ := strings.Cut(string(start), "\n")
	for _, d := range ";\t|" {
		if strings.Count(first, string(d)) > strings.Count(first, string(m.Delimiter)) {
			m.Delimiter = d
		}
	}
	return m, m.Detect()
}

// Detect reads the names and the types of the columns with the delimiter.
func (m *Import) Detect() error {
	f, err := os.Open(m.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	rows, names, err := m.csv(f)
	if err != nil {
		return err
	}
	m.Columns = nil
	kinds := make([]string, len(names))
	for range 1000 {
		row, err := rows.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		for i, cell := range row[:min(len(row), len(names))] {
			if cell == "" {
				continue
			}
			kind := guess(cell)
			switch {
			case kinds[i] == "" || kinds[i] == kind:
				kinds[i] = kind
			default:
				kinds[i] = "string"
			}
		}
	}
	for i, name := range names {
		if kinds[i] == "" {
			kinds[i] = "string"
		}
		m.Columns = append(m.Columns, ImportColumn{name, kinds[i]})
	}
	return nil
}

var (
	plainNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
	isoDate     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})?)?$`)
	hexID       = regexp.MustCompile(`^[0-9a-f]{24}$`)
)

func guess(s string) string {
	switch {
	case hexID.MatchString(s):
		return "objectId"
	case plainNumber.MatchString(s):
		if strings.Trim(s, "-0123456789") == "" {
			if _, err := strconv.ParseInt(s, 10, 64); err != nil {
				return "string" // a double would lose digits
			}
		}
		return "number"
	case s == "true" || s == "false":
		return "boolean"
	case isoDate.MatchString(s):
		return "date"
	case s[0] == '{' || s[0] == '[':
		if json.Valid([]byte(s)) {
			return "json"
		}
	}
	return "string"
}

func skipBOM(r *bufio.Reader) {
	if b, _ := r.Peek(3); bytes.Equal(b, []byte("\xef\xbb\xbf")) {
		r.Discard(3)
	}
}

func (m *Import) csv(f io.Reader) (*csv.Reader, []string, error) {
	b := bufio.NewReader(f)
	skipBOM(b)
	r := csv.NewReader(b)
	r.Comma, r.FieldsPerRecord = m.Delimiter, -1
	names, err := r.Read()
	if err != nil {
		return nil, nil, err
	}
	names = slices.Clone(names)
	for i, name := range names {
		if name == "" || slices.Contains(names[:i], name) {
			return nil, nil, fmt.Errorf("Column %d needs its own name in the first line", i+1)
		}
	}
	return r, names, nil
}

// cell changes the text of a CSV cell to a value.
func cell(kind, s string) (any, error) {
	wrong := fmt.Errorf("%q is not a %s", s, kind)
	switch kind {
	case "string":
		return s, nil
	case "number":
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			if int64(int32(n)) == n {
				return int32(n), nil
			}
			return n, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, wrong
		}
		return f, nil
	case "boolean":
		switch strings.ToLower(s) {
		case "true", "1", "yes":
			return true, nil
		case "false", "0", "no":
			return false, nil
		}
		return nil, wrong
	case "json":
		return Parse(s)
	}
	name := map[string]string{"int": "Int32", "long": "Long", "double": "Double", "decimal": "Decimal128", "date": "ISODate", "objectId": "ObjectId"}[kind]
	v, err := Make(name, []any{s})
	if err != nil {
		return nil, wrong
	}
	return v, nil
}

// Import inserts the documents of a file. progress gets the counts after each
// part. The counts are correct also after an error.
func (c *Client) Import(ctx context.Context, database, coll string, m Import, progress func(ImportResult)) (res ImportResult, err error) {
	f, err := os.Open(m.Path)
	if err != nil {
		return res, err
	}
	defer f.Close()
	next, err := m.reader(f)
	if err != nil {
		return res, err
	}
	var batch []bson.D
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		n, err := c.Insert(ctx, database, coll, batch, m.StopOnErrors)
		res.Inserted += n
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if m.StopOnErrors {
				res.fail(1, err)
				return err
			}
			res.fail(int64(len(batch))-n, err)
		}
		batch, size = nil, 0
		progress(res)
		return nil
	}
	for {
		d, n, err := next()
		if err == io.EOF {
			return res, flush()
		}
		var one rowError
		switch {
		case errors.As(err, &one) && !m.StopOnErrors:
			res.fail(1, err)
			continue
		case err != nil:
			if flushErr := flush(); flushErr != nil {
				return res, flushErr
			}
			res.fail(1, err)
			return res, err
		}
		batch = append(batch, d)
		if size += n; len(batch) == insertBatch || size > 16<<20 {
			if err := flush(); err != nil {
				return res, err
			}
		}
	}
}

// rowError is an error of one document. The next one can be good.
type rowError struct{ error }

func (e rowError) Unwrap() error { return e.error }

// reader returns a function that gives the next document and its size.
func (m *Import) reader(f io.Reader) (func() (bson.D, int, error), error) {
	if m.CSV {
		rows, names, err := m.csv(f)
		if err != nil {
			return nil, err
		}
		if len(names) != len(m.Columns) {
			return nil, errors.New("The columns of the file changed")
		}
		return func() (bson.D, int, error) {
			row, err := rows.Read()
			if err != nil {
				return nil, 0, err
			}
			line, _ := rows.FieldPos(0)
			if len(row) > len(names) {
				return nil, 0, rowError{fmt.Errorf("Line %d has too many values", line)}
			}
			d, size := bson.D{}, 0
			for i, s := range row {
				col := m.Columns[i]
				if size += len(s) + len(col.Name); col.Type == "skip" || s == "" && m.IgnoreEmpty {
					continue
				}
				var v any = s
				if s != "" {
					if v, err = cell(col.Type, s); err != nil {
						return nil, 0, rowError{fmt.Errorf("Line %d, %s: %w", line, col.Name, err)}
					}
				}
				d = put(d, col.Name, v)
			}
			return d, size, nil
		}, nil
	}
	b := bufio.NewReaderSize(f, 1<<16)
	skipBOM(b)
	dec, array := json.NewDecoder(b), false
	for {
		c, err := b.Peek(1)
		if err != nil {
			return nil, err
		}
		if !bytes.ContainsAny(c, " \t\r\n") {
			if array = c[0] == '['; array {
				dec.Token()
			}
			break
		}
		b.Discard(1)
	}
	count := 0
	return func() (bson.D, int, error) {
		if array && !dec.More() {
			if _, err := dec.Token(); err != nil {
				return nil, 0, fmt.Errorf("After document %d: the file ends too early", count)
			}
			return nil, 0, io.EOF
		}
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if err == io.EOF {
			return nil, 0, err
		}
		if count++; err != nil {
			return nil, 0, fmt.Errorf("Document %d: %w", count, err)
		}
		var d bson.D
		if len(raw) == 0 || raw[0] != '{' {
			return nil, 0, rowError{fmt.Errorf("Document %d is not a document", count)}
		}
		if err := bson.UnmarshalExtJSON(raw, false, &d); err != nil {
			return nil, 0, rowError{fmt.Errorf("Document %d: %w", count, err)}
		}
		return d, len(raw), nil
	}, nil
}
