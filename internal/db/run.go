package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/sqltext"
)

// Cell is one value of a result.
type Cell struct {
	Text         string
	Null, Binary bool
	Raw          string // the bytes of a binary value
}

// Result is the result of one statement.
type Result struct {
	SQL      string
	Line     int
	Columns  []string
	Rows     [][]Cell
	HasRows  bool
	More     bool // the statement has more rows than Rows
	Affected int64
	Elapsed  time.Duration
	Err      error
	// Docs and Text are the output of the MongoDB shell.
	Docs    []bson.D
	HasDocs bool
	Text    string
	// AppDates tells that a date column has the format of the app, not the
	// stored text.
	AppDates bool
}

// Run runs one statement in the session. maxRows of 0 or less means no limit.
func (d *DB) Run(ctx context.Context, s sqltext.Statement, maxRows int) Result {
	if !d.busy.CompareAndSwap(false, true) {
		return Result{SQL: s.Text, Line: s.Line, Err: ErrBusy}
	}
	defer d.busy.Store(false)
	return d.run(ctx, s, maxRows, true, "", nil)
}

// RunAll runs the statements in order and stops at the first error. each gets
// the result of each statement that ran.
func (d *DB) RunAll(ctx context.Context, ss []sqltext.Statement, maxRows int, each func(i int, r Result)) error {
	if !d.busy.CompareAndSwap(false, true) {
		return ErrBusy
	}
	defer d.busy.Store(false)
	defer d.settle()
	before := d.tx.Load()
	for i, s := range ss {
		next := ""
		if i+1 < len(ss) {
			next = ss[i+1].Text
		}
		r := d.run(ctx, s, maxRows, i == 0, next, nil)
		if r.Err != nil && !before && d.TxFailed() {
			r.Err = d.rollBackFailed(r.Err)
		}
		each(i, r)
		if r.Err != nil {
			return r.Err
		}
	}
	return nil
}

// rolledBack is the error of a statement, after a rollback by the app.
type rolledBack struct{ error }

func (e rolledBack) Error() string { return e.error.Error() + ". The transaction is rolled back." }
func (e rolledBack) Unwrap() error { return e.error }

// rollBackFailed ends the transaction that this script started and that failed.
// It has nothing to save, and it would refuse the next run. If an earlier run
// started it, it stays: a later statement of the user must not run outside of
// the transaction.
func (d *DB) rollBackFailed(cause error) error {
	ctx, cancel := context.WithTimeout(d.life, connectLimit)
	defer cancel()
	if r := d.run(ctx, sqltext.Statement{Text: "ROLLBACK"}, 0, false, "", nil); r.Err != nil {
		return cause
	}
	return rolledBack{cause}
}

// settle asks the session what the last statement of a script left open. The
// statement after it did not run then.
func (d *DB) settle() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn == nil || d.life.Err() != nil {
		return
	}
	if d.unsure {
		d.tx.Store(d.dl.txOpen(d.conn))
		d.unsure = false
	}
	if d.asks {
		d.ask()
	}
}

// run runs a statement in the session and records the transaction state.
// first tells that no statement of the same script is before it. next is the
// statement after it, or "". out gets the rows if it is not nil, and then the
// result has no rows.
func (d *DB) run(ctx context.Context, s sqltext.Statement, maxRows int, first bool, next string, out *exporter) (r Result) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer func() { d.fail.Store(d.conn != nil && d.tx.Load() && d.dl.txFailed(d.conn)) }()
	// A panic can leave a lock in the driver, so a new session takes the place
	// of this one, and nothing waits for its end.
	defer func() {
		if p := recover(); p != nil {
			text := fmt.Sprintf("Internal error: %v. Session restarted.", p)
			if d.tx.Load() {
				text += " Open transaction is lost."
			}
			if conn := d.conn; conn != nil {
				go discard(conn)
			}
			d.forget()
			r = Result{SQL: s.Text, Line: s.Line, Err: lostError{text: text + lostCheck}}
		}
	}()
	failed := func(err error) Result { return Result{SQL: s.Text, Line: s.Line, Err: err} }
	if d.life.Err() != nil { // Close was called
		return failed(sql.ErrConnDone)
	}
	ctx, done := d.join(ctx)
	defer done()
	dia := d.dl.sql()
	if sqltext.NeedsClientData(dia, s.Text) {
		return failed(errors.New("The app cannot send the data that this statement reads"))
	}
	if sqltext.CopiesToClient(dia, s.Text) {
		return failed(errors.New("The app does not show the data of COPY. Run a SELECT, or export the result"))
	}
	// The test comes before the statement, so that the user knows if the
	// statement ran. It changes ROW_COUNT() in MySQL.
	if d.conn != nil && ctx.Err() == nil {
		closed := d.conn.Raw(func(any) error { return nil }) != nil
		if closed || first && !sqltext.ReadsDiagnostics(dia, s.Text) && d.dl.lost(ctx, d.conn) {
			return failed(d.drop(ctx, "", nil))
		}
	}
	if d.conn == nil {
		conn, err := d.pool.Conn(ctx)
		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			return failed(err)
		}
		d.conn = conn
		d.newSession()
	}

	open := d.tx.Load()
	// A cancel can undo a write, or end a transaction.
	mayCancel := func() bool { return !open && !d.unsure && !d.dl.canWrite(ctx, d.pool, s.Text) }
	sent := ctx.Err() == nil // after a cancel, the driver sends nothing
	r, lost := d.exec(ctx, d.conn, s, maxRows, mayCancel, out)
	if r.Err != nil {
		wait := ctx
		if ctx.Err() != nil { // the cancel is complete, so only Close stops the test
			wait = d.life
		}
		if lost || d.life.Err() == nil && d.dl.lost(wait, d.conn) {
			ran := s.Text
			if !sent {
				ran = ""
			}
			r.Err = d.drop(ctx, ran, r.Err)
			return r
		}
	}

	kw, effect := sqltext.FirstKeyword(dia, s.Text), sqltext.Tx(dia, s.Text)
	// After an error, the database can roll back a transaction by itself.
	// A cancelled BEGIN can have started one.
	unsure := d.unsure || d.dl.txUnsure(kw, open) || r.Err != nil && (open || effect == sqltext.TxBegin)
	// txOpen changes what the next statement reads, so it runs after that. An
	// error ends the script.
	d.unsure = unsure && r.Err == nil && !lost && sqltext.ReadsDiagnostics(dia, next)
	switch {
	case d.unsure:
	// After a loss, the server can be gone. The end of a COMMIT is certain.
	case unsure && !(lost && effect == sqltext.TxEnd):
		d.tx.Store(d.dl.txOpen(d.conn))
	case effect == sqltext.TxBegin:
		d.tx.Store(true)
	case effect == sqltext.TxEnd:
		d.tx.Store(false)
	}
	d.asks = d.asks || sqltext.MovesSession(dia, s.Text)
	if d.asks && !lost && (r.Err != nil || !sqltext.ReadsDiagnostics(dia, next)) {
		d.ask()
	}
	if sent && ctx.Err() != nil && r.Err == ctx.Err() {
		if kind := d.cancelKind(s.Text, open); kind != nil {
			r.Err = cancelError{kind, r.Err}
		}
	}
	if lost { // the statement ended correctly before the loss
		if d.tx.Load() {
			r.Err = d.drop(ctx, s.Text, nil)
		} else {
			discard(d.conn) // the next run tells the user
		}
	}
	return r
}

// cancelKind tells what a cancel of a sent statement did to the data, or
// returns nil. open is the transaction state before the statement.
func (d *DB) cancelKind(stmt string, open bool) error {
	dia := d.dl.sql()
	switch {
	case d.tx.Load(): // the transaction keeps the change back
	case !open:
		if !sqltext.PlainRead(dia, stmt) {
			return ErrMayHaveChanged
		}
	case sqltext.Commits(dia, stmt), // the COMMIT can have worked
		dia == sqltext.MySQL: // an implicit commit saves the statements before
		return ErrMayHaveChanged
	case dia == sqltext.SQLite:
		return ErrCancelRolledBack
	}
	return nil
}

const lostCheck = " The statement may have changed data. Check it first."

// forget clears the state of a session that is closed.
func (d *DB) forget() {
	d.tx.Store(false)
	d.conn, d.unsure, d.asks = nil, false, false
	d.moved.Store(nil)
}

// drop closes a lost session and returns the error for the user. The next run
// opens a new session. ran is the statement that the server has, or "". cause
// is its error, or nil.
func (d *DB) drop(ctx context.Context, ran string, cause error) error {
	discard(d.conn)
	open, unsure := d.tx.Load(), d.unsure
	d.forget()
	commit := (open || unsure) && sqltext.Commits(d.dl.sql(), ran)
	text := "Session restarted. "
	switch {
	case commit:
		text += "The COMMIT may have worked. Check the data first."
	case unsure:
		text += "An open transaction can be lost."
	case open:
		text += "Open transaction is lost."
	default:
		text += "Run the SQL again."
	}
	if ctx.Err() != nil {
		if !open && !unsure {
			// The server can continue the statement.
			if ran != "" && !sqltext.PlainRead(d.dl.sql(), ran) {
				return cancelError{ErrMayHaveChanged, ctx.Err()}
			}
			return ctx.Err()
		}
		return lostError{"Cancelled. " + text, ctx.Err()}
	}
	if cause != nil {
		if !commit {
			text += lostCheck
		}
		text += fmt.Sprintf(" (%v)", cause)
	}
	return lostError{text: text}
}

// exec runs a statement on conn. mayCancel tells if a cancel of a SELECT after
// the row limit is safe. lost tells that the session cannot run a new statement.
func (d *DB) exec(ctx context.Context, conn *sql.Conn, s sqltext.Statement, maxRows int, mayCancel func() bool, out *exporter, args ...any) (r Result, lost bool) {
	r = Result{SQL: s.Text, Line: s.Line}
	start := time.Now()
	query, stop, done := d.dl.cancel(ctx, conn)
	ended := false
	defer func() {
		if !ended { // a panic: a late cancel must not reach the closed session
			done()
		}
	}()
	r.Err = d.read(query, stop, conn, &r, maxRows, mayCancel, out, args)
	ended = true
	lost = done()
	// The driver can report a cancel as its own error. A cancel can also end
	// the rows without an error, for example with SLEEP in MySQL.
	if ctx.Err() != nil && (r.Err != nil || r.HasRows) {
		r.Err = ctx.Err()
	}
	r.Elapsed = time.Since(start)
	return r, lost
}

func (d *DB) read(ctx context.Context, stop context.CancelFunc, conn *sql.Conn, r *Result, maxRows int, mayCancel func() bool, out *exporter, args []any) error {
	dia := d.dl.sql()
	kw := sqltext.FirstKeyword(dia, r.SQL)
	if !sqltext.ReturnsRows(dia, r.SQL) {
		res, err := conn.ExecContext(ctx, r.SQL, args...)
		if err != nil {
			return err
		}
		// Other statements can report the count of an earlier write.
		switch kw {
		case "INSERT", "UPDATE", "DELETE", "REPLACE":
			r.Affected, err = res.RowsAffected()
		}
		return err
	}

	rows, types, dates, err := d.query(ctx, conn, r.SQL, out != nil, args)
	if err != nil {
		return err
	}
	defer rows.Close()
	r.AppDates = dates && out == nil
	names := make([]string, len(types))
	values := make([]any, len(types))
	ptrs := make([]any, len(types))
	for i, t := range types {
		r.Columns = append(r.Columns, t.Name())
		names[i] = strings.ToUpper(t.DatabaseTypeName())
		ptrs[i] = &values[i]
	}
	r.HasRows = len(types) > 0
	if out != nil && r.HasRows {
		if err := out.start(r.Columns); err != nil {
			return err
		}
	}
	for rows.Next() {
		if maxRows > 0 && len(r.Rows) == maxRows {
			// If a cancel is not safe, read and discard the other rows.
			if !r.More && kw == "SELECT" && mayCancel() {
				r.More = true
				stop()
				return nil
			}
			r.More = true
			continue
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row := make([]Cell, len(values))
		for i, v := range values {
			row[i] = cell(v, names[i], d.dl.binary(names[i]))
		}
		if out == nil {
			r.Rows = append(r.Rows, row)
		} else if err := out.row(row); err != nil {
			if mayCancel() { // do not read the other rows
				stop()
			}
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	// A cancel can end the rows without an error.
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.HasRows && kw == "WITH" {
		r.Affected, err = d.dl.withAffected(ctx, conn)
	}
	return err
}

// query runs a statement that returns rows. types are the column types of the
// statement. dates tells that SQLite changes the text of a column. For an
// export, a second query then casts these columns. After an error, rows is nil.
func (d *DB) query(ctx context.Context, conn *sql.Conn, stmt string, export bool, args []any) (rows *sql.Rows, types []*sql.ColumnType, dates bool, err error) {
	first, err := conn.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, nil, false, err
	}
	if types, err = first.ColumnTypes(); err != nil {
		first.Close()
		return nil, nil, false, err
	}
	dates = d.dl.sql() == sqltext.SQLite && slices.ContainsFunc(types, isDate)
	if !dates || !export {
		return first, types, dates, nil
	}
	if err := first.Close(); err != nil {
		return nil, nil, false, err
	}
	second, err := conn.QueryContext(ctx, d.storedText(stmt, types), args...)
	if err != nil {
		return nil, nil, false, err
	}
	return second, types, dates, nil
}

// cell makes the text of a value. columnType is in upper case.
func cell(v any, columnType string, binary bool) Cell {
	switch v := v.(type) {
	case nil:
		return Cell{Null: true}
	case []byte:
		if !binary && columnType == "BIT" {
			return Cell{Text: new(big.Int).SetBytes(v).String()}
		}
		if !binary && utf8.Valid(v) {
			return Cell{Text: string(v)}
		}
		return Cell{Text: "<binary " + size(len(v)) + ">", Binary: true, Raw: string(v)}
	case string:
		return Cell{Text: v}
	case float64:
		return Cell{Text: number(v, 64)}
	case float32:
		return Cell{Text: number(float64(v), 32)}
	case time.Time:
		return Cell{Text: timeText(v, columnType)}
	}
	if columnType == "YEAR" && !binary {
		return Cell{Text: fmt.Sprintf("%04d", v)}
	}
	return Cell{Text: fmt.Sprint(v)} // integers and booleans
}

// timeText shows all data of the value: a time of day and an offset that are
// not zero stay, also in a type that does not have them.
func timeText(t time.Time, columnType string) string {
	_, offset := t.Zone()
	zone := offset != 0 || strings.Contains(columnType, "TZ") || strings.Contains(columnType, "WITH TIME ZONE")
	h, m, s := t.Clock()
	layout := "2006-01-02 15:04:05.999999"
	if columnType == "DATE" && !zone && h == 0 && m == 0 && s == 0 && t.Nanosecond() == 0 {
		layout = time.DateOnly
	}
	if zone {
		layout += "-07:00"
	}
	return t.Format(layout)
}

// number shows a number in full if it has no more than 15 digits.
func number(f float64, bits int) string {
	format := byte('g')
	if a := math.Abs(f); a == 0 || a >= 1e-15 && a < 1e15 {
		format = 'f'
	}
	return strconv.FormatFloat(f, format, -1, bits)
}

func size(n int) string {
	switch {
	case n < 1024:
		return strconv.Itoa(n) + " B"
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}
