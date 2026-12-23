package db

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func written(t *testing.T, format string, columns []string, rows ...[]Cell) string {
	t.Helper()
	var b bytes.Buffer
	if err := WriteRows(&b, format, columns, slices.Values(rows)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestWriteRows(t *testing.T) {
	text := func(s ...string) (row []Cell) {
		for _, v := range s {
			row = append(row, Cell{Text: v})
		}
		return row
	}
	binary := Cell{Text: "<binary 2 B>", Binary: true, Raw: "\x00\xff"}

	got := written(t, "csv", []string{"a", "b,c"},
		text("x,y", `say "hi"`), text("two\nlines", "cr\r\nlf"), []Cell{{Null: true}, binary}, text("\xff", "\x1b[2J é"))
	want := "a,\"b,c\"\n\"x,y\",\"say \"\"hi\"\"\"\n\"two\nlines\",\"cr\r\nlf\"\n,0x00FF\n0xFF,\x1b[2J é\n"
	if got != want {
		t.Errorf("csv %q, want %q", got, want)
	}
	// A reader skips an empty line.
	if got := written(t, "csv", []string{"a"}, []Cell{{Null: true}}, text("")); got != "a\n\"\"\n\"\"\n" {
		t.Errorf("one column: %q", got)
	}

	got = written(t, "json", []string{"id", "id", "id_2", "id"},
		[]Cell{{Text: "1"}, {Null: true}, {Text: "<&>\n"}, binary})
	want = "[\n{\"id\":\"1\",\"id_3\":null,\"id_2\":\"<&>\\n\",\"id_4\":\"0x00FF\"}\n]\n"
	if got != want {
		t.Errorf("json %q, want %q", got, want)
	}
	if got := written(t, "json", []string{"v", "v"}, text("a\xffb", "2"), text("3", "4")); got !=
		"[\n{\"v\":\"0x61FF62\",\"v_2\":\"2\"},\n{\"v\":\"3\",\"v_2\":\"4\"}\n]\n" {
		t.Errorf("json %q", got)
	}
	if got := written(t, "json", []string{"a"}); got != "[]\n" {
		t.Errorf("no rows: %q", got)
	}
	if got := written(t, "csv", []string{"a"}); got != "a\n" {
		t.Errorf("no rows: %q", got)
	}
	for _, format := range []string{"csv", "json"} {
		taken := 0
		var rows iter.Seq[[]Cell] = func(yield func([]Cell) bool) {
			for taken = range 100_000 {
				if !yield(text("row")) {
					return
				}
			}
		}
		err := WriteRows(failWriter{}, format, []string{"a"}, rows)
		if err == nil || !strings.Contains(err.Error(), "disk full") || taken > 10_000 {
			t.Errorf("%s: %v after %d rows", format, err, taken)
		}
	}
	if err := WriteRows(io.Discard, "xml", []string{"a"}, slices.Values([][]Cell{})); err == nil {
		t.Error("no error for an unknown format")
	}
}

// cancelWriter cancels at the first write.
type cancelWriter struct {
	cancel context.CancelFunc
	n      int
}

func (w *cancelWriter) Write(p []byte) (int, error) {
	w.cancel()
	w.n += len(p)
	return len(p), nil
}

// A late row of these SELECTs has an error.
var lateError = map[string]string{
	"sqlite":   "SELECT CASE WHEN x < 4000 THEN x ELSE abs(-9223372036854775807 - 1) END FROM exp",
	"postgres": "SELECT x / (x - 4000) FROM exp ORDER BY x",
	"mysql":    "SELECT IF(x < 4000, x, (SELECT x UNION SELECT x + 1)) FROM exp",
}

func testExport(t *testing.T, d *DB, q driverSQL) {
	ctx := context.Background()
	recreate(t, d, "exp", "x INTEGER PRIMARY KEY")
	mustRun(t, d, "INSERT INTO exp (x) SELECT 5001 - x FROM ("+q.numbers(5000)+") n")
	table := func(name string) Table {
		t.Helper()
		all, err := d.Tables(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range all {
			if x.Name == name {
				full, err := d.Table(ctx, x.Schema, name)
				if err != nil {
					t.Fatal(err)
				}
				return full
			}
		}
		t.Fatalf("no table %q", name)
		return Table{}
	}
	records := func(b *bytes.Buffer) [][]string {
		t.Helper()
		out, err := csv.NewReader(b).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	t.Run("all rows", func(t *testing.T) {
		var b bytes.Buffer
		n, err := d.Export(ctx, &b, "csv", "SELECT x FROM exp ORDER BY x")
		if out := records(&b); err != nil || n != 5000 || len(out) != 5001 || out[0][0] != "x" || out[5000][0] != "5000" {
			t.Fatalf("SELECT: %d rows, %d records, %v", n, len(out), err)
		}
		b.Reset()
		n, err = d.ExportTable(ctx, &b, "json", table("exp"))
		var out []map[string]*string
		if e := json.Unmarshal(b.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		if err != nil || n != 5000 || len(out) != 5000 || *out[0]["x"] != "1" || *out[4999]["x"] != "5000" {
			t.Fatalf("table: %d rows, %v", n, err)
		}
	})

	t.Run("values and odd names", func(t *testing.T) {
		id := d.dl.quoteIdent
		name := `Odd "name", x`
		mustRun(t, d, "DROP TABLE IF EXISTS "+id(name))
		mustRun(t, d, "CREATE TABLE "+id(name)+" ("+id("a,b")+" INTEGER PRIMARY KEY, "+id(`c"d`)+" VARCHAR(20), "+
			id("pic")+" "+q.blobType+")")
		mustRun(t, d, "INSERT INTO "+id(name)+" VALUES (2, NULL, NULL), (1, 'x', "+q.blob+")")
		want := [][]string{{"a,b", `c"d`, "pic"}, {"1", "x", "0x00FF"}, {"2", "", ""}}
		var b bytes.Buffer
		if _, err := d.ExportTable(ctx, &b, "csv", table(name)); err != nil {
			t.Fatal(err)
		}
		if got := records(&b); !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("table: %q", got)
		}
		b.Reset()
		if _, err := d.Export(ctx, &b, "csv", "SELECT * FROM "+id(name)+" ORDER BY 1"); err != nil {
			t.Fatal(err)
		}
		if got := records(&b); !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("SELECT: %q", got)
		}
		// Without rows, the file still has the columns.
		b.Reset()
		if n, err := d.Export(ctx, &b, "csv", "SELECT x FROM exp WHERE x < 0"); err != nil || n != 0 || b.String() != "x\n" {
			t.Errorf("no rows: %d %q %v", n, b.String(), err)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		for _, whole := range []bool{false, true} {
			short, cancel := context.WithCancel(ctx)
			w := &cancelWriter{cancel: cancel}
			var err error
			if whole {
				_, err = d.ExportTable(short, w, "csv", table("exp"))
			} else {
				_, err = d.Export(short, w, "csv", "SELECT x FROM exp")
			}
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrMayHaveChanged) || w.n == 0 {
				t.Errorf("table %v: %d bytes, %v", whole, w.n, err)
			}
			cancel()
			mustRun(t, d, "SELECT 1")
		}
	})

	t.Run("errors", func(t *testing.T) {
		var b bytes.Buffer
		if _, err := d.Export(ctx, &b, "csv", lateError[d.config.Driver]); err == nil || b.Len() == 0 {
			t.Errorf("late error: %d bytes, %v", b.Len(), err)
		}
		mustRun(t, d, "SELECT 1")
		mustRun(t, d, "DROP VIEW IF EXISTS late")
		mustRun(t, d, "CREATE VIEW late AS "+strings.TrimSuffix(lateError[d.config.Driver], " ORDER BY x"))
		defer mustRun(t, d, "DROP VIEW late")
		if _, err := d.ExportTable(ctx, io.Discard, "csv", table("late")); err == nil {
			t.Error("view: no error")
		}
		for _, whole := range []bool{false, true} {
			var err error
			if whole {
				_, err = d.ExportTable(ctx, failWriter{}, "csv", table("exp"))
			} else {
				_, err = d.Export(ctx, failWriter{}, "csv", "SELECT x FROM exp")
			}
			if err == nil || err.Error() != "disk full" {
				t.Errorf("table %v: %v", whole, err)
			}
		}
		if _, err := d.Export(ctx, io.Discard, "csv", "DELETE FROM exp"); err == nil {
			t.Error("the app ran a DELETE")
		}
		if got := count(t, d, "exp"); got != "5000" {
			t.Errorf("%s rows", got)
		}
	})

	t.Run("session", func(t *testing.T) {
		mustRun(t, d, "BEGIN")
		mustRun(t, d, "INSERT INTO exp VALUES (5001)")
		n, err := d.Export(ctx, io.Discard, "csv", "SELECT x FROM exp")
		if err != nil || n != 5001 || !d.TxOpen() {
			t.Errorf("in a transaction: %s rows, open %v, %v", strconv.FormatInt(n, 10), d.TxOpen(), err)
		}
		mustRun(t, d, "ROLLBACK")
		d.busy.Store(true)
		defer d.busy.Store(false)
		if _, err := d.Export(ctx, io.Discard, "csv", "SELECT 1"); err != ErrBusy {
			t.Errorf("busy: %v", err)
		}
	})
}

// The export has the stored text of the date columns.
func TestExportSQLiteDates(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	ctx := context.Background()
	mustRun(t, d, `CREATE TABLE d (id INTEGER, "a day" DATE, at DATETIME, ts TIMESTAMP)`)
	mustRun(t, d, `INSERT INTO d VALUES (1, '2024-01-02', '2024-01-02T03:04:05Z', X'00FF'), (2, NULL, 1704164645, '2024-1-5 7:00')`)
	// Duplicate names, the row order and a comment at the end.
	const query = "SELECT at, at, id AS \"x\"\"y\", \"a day\", ts, id + 1 FROM d ORDER BY id DESC -- the end"
	var b bytes.Buffer
	n, err := d.Export(ctx, &b, "csv", query)
	if err != nil {
		t.Fatal(err)
	}
	got, err := csv.NewReader(&b).ReadAll()
	want := [][]string{
		{"at", "at", `x"y`, "a day", "ts", "id + 1"},
		{"1704164645", "1704164645", "2", "", "2024-1-5 7:00", "3"},
		{"2024-01-02T03:04:05Z", "2024-01-02T03:04:05Z", "1", "2024-01-02", "0x00FF", "2"},
	}
	if err != nil || n != 2 || !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("%d rows, %q", n, got)
	}
	if r := mustRun(t, d, query); !r.AppDates {
		t.Error("a result with date columns")
	}
	if r := mustRun(t, d, "SELECT id FROM d"); r.AppDates {
		t.Error("a result without date columns")
	}
	table, err := d.Table(ctx, "", "d")
	if err != nil {
		t.Fatal(err)
	}
	if r := d.Browse(ctx, table, 0, 10); r.Err != nil || r.AppDates {
		t.Errorf("the table view has the stored text: %v", r.Err)
	}
}

// dateRows makes a table with a date column and many rows.
func dateRows(t *testing.T, d *DB, name string) {
	t.Helper()
	mustRun(t, d, "CREATE TABLE "+name+" (id INTEGER PRIMARY KEY, at DATETIME)")
	mustRun(t, d, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 20000) "+
		"INSERT INTO "+name+" SELECT i, '2024-01-02T03:04:05Z' FROM n")
}

// An export of date columns runs a second query. A cancel can come at any time.
func TestExportDatesCancel(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	dateRows(t, d, "d")
	const query = "SELECT at, id FROM d ORDER BY at, id"
	start := time.Now()
	if _, err := d.Export(context.Background(), io.Discard, "csv", query); err != nil {
		t.Fatal(err)
	}
	full := time.Since(start)
	for i := range 100 {
		ctx, cancel := context.WithCancel(context.Background())
		timer := time.AfterFunc(full*time.Duration(i)/100, cancel)
		if _, err := d.Export(ctx, io.Discard, "csv", query); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		timer.Stop()
		cancel()
	}
	mustRun(t, d, "SELECT 1")
}

func TestExportDatesWrapper(t *testing.T) {
	d := open(t, sqliteFile(t, "a.db"), "")
	ctx := context.Background()
	dateRows(t, d, "d")
	// The wrapper cannot end a comment that is open.
	if _, err := d.Export(ctx, io.Discard, "csv", "SELECT at FROM d /* open"); err == nil {
		t.Error("open comment: no error")
	}
	mustRun(t, d, "SELECT 1")
	// The wrapper does not use a name of the SELECT.
	dateRows(t, d, "dbterm_q")
	for _, query := range []string{"SELECT * FROM dbterm_q", `SELECT * FROM "DBTERM_Q"`} {
		var b bytes.Buffer
		n, err := d.Export(ctx, &b, "csv", query)
		if err != nil || n != 20000 || !strings.HasPrefix(b.String(), "id,at\n1,2024-01-02T03:04:05Z\n") {
			t.Errorf("%s: %d rows, %v", query, n, err)
		}
	}
}
