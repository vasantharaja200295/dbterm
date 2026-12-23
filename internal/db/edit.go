package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"dbterm/internal/sqltext"
)

// ChangeKind is the kind of a row change.
type ChangeKind int

const (
	Update ChangeKind = iota
	Insert
	Delete
)

// Change is the change of one row. The map keys are column names.
type Change struct {
	Kind ChangeKind
	Key  map[string]Cell // the primary key before the change
	// Old has the original values of the changed columns. For Delete, it has
	// the original values of all visible columns, without the binary cells. For
	// Update, an original value can be binary only if the new value is NULL.
	Old map[string]Cell
	New map[string]Cell
}

// ConflictError tells that a row is not as the user saw it. No change is saved.
type ConflictError struct {
	Index  int // of the change
	Reason string
}

func (e ConflictError) Error() string { return fmt.Sprintf("Change %d: %s", e.Index+1, e.Reason) }

// ErrCommitUnknown tells that the COMMIT of Apply has no clear answer. After
// all other errors of Apply, no change is saved.
var ErrCommitUnknown = errors.New("The changes may be saved. Check the data before you write again")

// appConn runs the statements of the app on one connection.
type appConn struct {
	d    *DB
	conn *sql.Conn
	lost bool // the connection cannot run a new statement
}

// run runs one statement. A cancel stops it and keeps the connection.
func (c *appConn) run(ctx context.Context, query string, args ...any) (Result, error) {
	r, lost := c.d.exec(ctx, c.conn, sqltext.Statement{Text: query}, 0, nil, nil, args...)
	c.lost = c.lost || lost
	return r, r.Err
}

// tableName returns the quoted name of the table, with the schema if the
// database has one.
func (d *DB) tableName(t Table) string {
	schema := t.Schema
	if d.Dialect() == sqltext.MySQL {
		schema = d.config.Database
	}
	if schema == "" {
		return d.dl.quoteIdent(t.Name)
	}
	return d.dl.quoteIdent(schema) + "." + d.dl.quoteIdent(t.Name)
}

// SessionTable returns the table that the name means in the session of the
// user. Call it directly after the SELECT, because each statement can change
// the meaning. Apply then reads and writes values with the settings of the
// session. The error tells why the rows of the table are not editable.
func (d *DB) SessionTable(ctx context.Context, schema, name string) (Table, error) {
	found, err := d.findTable(ctx, schema, name)
	if err != nil {
		return Table{}, err
	}
	t, err := d.Table(ctx, found.Schema, found.Name)
	if err != nil {
		return Table{}, err
	}
	if t.View {
		return Table{}, fmt.Errorf("%q is a view", name)
	}
	t.settings = found.settings
	return t, nil
}

func (d *DB) findTable(ctx context.Context, schema, name string) (Table, error) {
	if !d.busy.CompareAndSwap(false, true) {
		return Table{}, ErrBusy
	}
	defer d.busy.Store(false)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.life.Err() != nil { // Close was called
		return Table{}, sql.ErrConnDone
	}
	if d.conn == nil {
		return Table{}, errors.New("The session is new. Run the SELECT again")
	}
	ctx, done := d.join(ctx)
	defer done()
	c := &appConn{d: d, conn: d.conn}
	t, err := d.dl.sessionTable(ctx, c, schema, name)
	if err != nil {
		wait := ctx
		if ctx.Err() != nil {
			wait = d.life
		}
		if c.lost || d.life.Err() == nil && d.dl.lost(wait, d.conn) {
			err = d.drop(ctx, "", nil)
		}
	}
	return t, err
}

// Preview returns the SQL of the changes for the user. Apply does not run this
// text.
func (d *DB) Preview(t Table, cs []Change) []string {
	var out []string
	for _, c := range cs {
		out = append(out, d.statement(t, c,
			func(col Column) string { return d.literal(col, c.New[col.Name], c.Old[col.Name]) },
			func(col Column) string { return d.literal(col, c.Key[col.Name], c.Key[col.Name]) }))
	}
	return out
}

// literal returns the SQL text of a value that replaces the value old.
func (d *DB) literal(c Column, v, old Cell) string {
	switch {
	case v.Null:
		return "NULL"
	case v.Binary && d.Dialect() == sqltext.Postgres:
		return fmt.Sprintf(`'\x%x'`, v.Raw)
	case v.Binary:
		return fmt.Sprintf("X'%X'", v.Raw)
	}
	class := ""
	if d.Dialect() == sqltext.SQLite {
		class = likelyClass(c, old)
	}
	value, err := d.dl.value(c, v, class)
	if err != nil { // Apply refuses this value
		value = v.Text
	}
	switch value := value.(type) {
	case string:
		return d.dl.quoteText(value)
	case float64:
		text := number(value, 64)
		if !strings.ContainsAny(text, ".e") { // SQLite would store an integer
			text += ".0"
		}
		return text
	}
	return fmt.Sprint(value)
}

// statement returns the SQL of a change. value and key return the SQL text of
// a new value and of a key value. The calls come in the order of the text.
func (d *DB) statement(t Table, c Change, value, key func(Column) string) string {
	table := d.tableName(t)
	// A rule such as ON CONFLICT REPLACE in a SQLite table would delete a
	// different row, or change a NULL. Without such a rule, OR ABORT would
	// only replace the rules inside the triggers.
	abort := ""
	if t.conflict {
		abort = "OR ABORT "
	}
	where := func() string {
		var out []string
		for _, col := range t.keyColumns() {
			out = append(out, d.dl.quoteIdent(col.Name)+" = "+key(col))
		}
		return " WHERE " + strings.Join(out, " AND ")
	}
	if c.Kind == Delete {
		return "DELETE FROM " + table + where()
	}
	var names, values, sets []string
	for _, col := range t.Columns {
		if _, ok := c.New[col.Name]; ok {
			name, v := d.dl.quoteIdent(col.Name), value(col)
			names, values, sets = append(names, name), append(values, v), append(sets, name+" = "+v)
		}
	}
	switch {
	case c.Kind == Update:
		return "UPDATE " + abort + table + " SET " + strings.Join(sets, ", ") + where()
	case len(names) == 0 && d.Dialect() != sqltext.MySQL:
		return "INSERT " + abort + "INTO " + table + " DEFAULT VALUES"
	}
	return "INSERT " + abort + "INTO " + table + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(values, ", ") + ")"
}

// Apply writes all changes in one transaction, in their order. If a row is not
// as the user saw it, the error is a ConflictError. After an error no change
// is saved, except after ErrCommitUnknown.
//
// For a table from SessionTable, the settings and the limits of the session
// count. For a table from Table, and thus for the rows of Browse, only the
// settings of the connection count, also if the session is read-only.
func (d *DB) Apply(ctx context.Context, t Table, cs []Change) error {
	if err := d.check(t, cs); err != nil || len(cs) == 0 {
		return err
	}
	ctx, done := d.join(ctx)
	defer done()
	conn, err := d.pool.Conn(ctx)
	if err != nil {
		return err
	}
	c := &appConn{d: d, conn: conn}
	// The settings of this connection are different, so it does not go back
	// to the pool. The end of the connection also ends the transaction.
	defer discard(conn)
	if err := c.write(ctx, t, cs); err != nil {
		if !c.lost { // release the locks before the return
			limited, cancel := context.WithTimeout(context.Background(), cancelLimit)
			defer cancel()
			conn.ExecContext(limited, "ROLLBACK")
		}
		return err
	}
	return nil
}

// check finds the errors that need no SQL.
func (d *DB) check(t Table, cs []Change) error {
	key := t.PrimaryKey()
	switch {
	case d.config.ReadOnly:
		return errors.New("The connection is read-only")
	case t.View:
		return fmt.Errorf("%q is a view", t.Name)
	case len(key) == 0:
		return fmt.Errorf("The table %q has no primary key", t.Name)
	case d.busy.Load():
		return ErrBusy
	case d.tx.Load():
		return errors.New("Commit or roll back the open transaction first")
	}
	for i, c := range cs {
		if err := d.checkChange(t, key, c); err != nil {
			return fmt.Errorf("Change %d: %w", i+1, err)
		}
	}
	return nil
}

func (d *DB) checkChange(t Table, key []string, c Change) error {
	for _, values := range []map[string]Cell{c.Key, c.Old, c.New} {
		for name, v := range values {
			i := slices.IndexFunc(t.Columns, func(c Column) bool { return c.Name == name })
			if i < 0 {
				return fmt.Errorf("The table has no column %q", name)
			}
			// An update can only set a binary value to NULL.
			if v.Binary && !(c.Kind == Update && c.New[name].Null) {
				return fmt.Errorf("The column %q has binary data", name)
			}
		}
	}
	for _, col := range t.Columns {
		for _, values := range []map[string]Cell{c.Key, c.New} {
			if v, ok := values[col.Name]; ok && !v.Null {
				if _, err := d.dl.value(col, v, ""); err != nil {
					return err
				}
			}
		}
	}
	if c.Kind == Insert {
		return nil
	}
	for _, name := range key {
		if v, ok := c.Key[name]; !ok || v.Null {
			return fmt.Errorf("The key column %q has no value", name)
		}
		if v, ok := c.New[name]; ok && v.Null {
			return fmt.Errorf("The key column %q cannot be NULL", name)
		}
	}
	for name := range c.Key {
		if !slices.Contains(key, name) {
			return fmt.Errorf("The column %q is not in the primary key", name)
		}
	}
	if c.Kind == Update && len(c.New) == 0 {
		return errors.New("There is no new value")
	}
	for name := range c.New {
		_, old := c.Old[name]
		if _, inKey := c.Key[name]; c.Kind == Update && !old && !inKey {
			return fmt.Errorf("The column %q has no original value", name)
		}
	}
	return nil
}

// write runs the transaction.
func (c *appConn) write(ctx context.Context, t Table, cs []Change) error {
	d := c.d
	if err := d.dl.begin(ctx, c, t); err != nil {
		return err
	}
	// The transaction uses the table from here, so its definition cannot
	// change any more.
	if _, err := c.run(ctx, "SELECT 1 FROM "+d.tableName(t)+" WHERE 1 = 0"); err != nil {
		return err
	}
	now, err := d.dl.table(ctx, c.conn, t.Schema, t.Name)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if now.View || !slices.Equal(now.Columns, t.Columns) {
		return fmt.Errorf("The definition of the table %q changed. Load the table again", t.Name)
	}
	t.conflict = now.conflict
	// This comes after the comparison, because the settings also change the
	// text of a default value.
	if err := d.dl.useSettings(ctx, c, t); err != nil {
		return err
	}
	for i, change := range cs {
		conflict, err := c.change(ctx, t, change)
		if conflict != "" {
			return ConflictError{i, conflict}
		}
		if err != nil {
			return fmt.Errorf("Change %d: %w", i+1, err)
		}
	}
	return c.commit(ctx)
}

// change writes one change. conflict tells why the row is not as the user saw
// it, or is "".
func (c *appConn) change(ctx context.Context, t Table, change Change) (conflict string, err error) {
	d := c.d
	var row map[string]stored
	if change.Kind != Insert {
		if row, conflict, err = c.lock(ctx, t, change); conflict != "" || err != nil {
			return conflict, err
		}
	}
	var args []any
	param := func(col Column, v Cell) string {
		value, bad := d.value(col, v, row[col.Name].class)
		err = errors.Join(err, bad)
		args = append(args, value)
		return d.dl.placeholder(len(args))
	}
	query := d.statement(t, change,
		func(col Column) string { return param(col, change.New[col.Name]) },
		func(col Column) string { return param(col, row[col.Name].cell) })
	if err != nil {
		return "", err
	}
	r, err := c.run(ctx, query, args...)
	if err != nil {
		return "", err
	}
	if r.Affected != 1 {
		return "", fmt.Errorf("The database changed %d rows, not 1. A trigger or a rule can be the reason", r.Affected)
	}
	return "", d.dl.written(ctx, c, change)
}

// value returns the parameter for a value.
func (d *DB) value(c Column, v Cell, class string) (any, error) {
	if v.Null {
		return nil, nil
	}
	return d.dl.value(c, v, class)
}

// stored is a value in the database. class is its storage class in SQLite.
type stored struct {
	cell  Cell
	class string
}

// lock locks the row of the change and compares its values with the values
// that the user saw. row has the columns of the change.
func (c *appConn) lock(ctx context.Context, t Table, change Change) (row map[string]stored, conflict string, err error) {
	d, sqlite := c.d, c.d.Dialect() == sqltext.SQLite
	table := d.tableName(t)
	var cols []Column
	var list, where []string
	for _, col := range t.Columns {
		_, old := change.Old[col.Name]
		_, new := change.New[col.Name]
		if col.PK == 0 && !old && !new {
			continue
		}
		// Run and Browse can show a value in different ways.
		ref := table + "." + d.dl.quoteIdent(col.Name)
		class := "''"
		if sqlite {
			class = "typeof(" + ref + ")"
		}
		cols = append(cols, col)
		list = append(list, ref, d.dl.selectColumn(col, ref), class)
	}
	var args []any
	param := func(v any) string {
		args = append(args, v)
		return d.dl.placeholder(len(args))
	}
	for _, col := range t.keyColumns() {
		ref := table + "." + d.dl.quoteIdent(col.Name)
		if sqlite {
			where = append(where, sqliteKeyFilter(col, ref, change.Key[col.Name].Text, param))
			continue
		}
		v, err := d.value(col, change.Key[col.Name], "")
		if err != nil {
			return nil, "", err
		}
		where = append(where, ref+" = "+param(v))
	}
	query := "SELECT " + strings.Join(list, ", ") + " FROM " + table + " WHERE " + strings.Join(where, " AND ")
	if !sqlite { // SQLite has one lock for the file
		query += " FOR UPDATE"
	}
	r, err := c.run(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}

	// differs returns the first column with a value that is not in seen.
	differs := func(cells []Cell, seen map[string]Cell) (Column, Cell, bool) {
		for i, col := range cols {
			if v, ok := seen[col.Name]; ok && !same(cells[3*i], v) && !same(cells[3*i+1], v) {
				return col, cells[3*i+1], true
			}
		}
		return Column{}, Cell{}, false
	}
	rows := r.Rows
	if sqlite { // the filter also finds other rows
		rows = slices.DeleteFunc(rows, func(cells []Cell) bool {
			_, _, other := differs(cells, change.Key)
			return other
		})
	}
	switch len(rows) {
	case 0:
		return nil, "The row is gone", nil
	case 1:
	default:
		return nil, "", errors.New("The table has more than one row with this key")
	}
	for _, seen := range []map[string]Cell{change.Key, change.Old} {
		if col, now, ok := differs(rows[0], seen); ok {
			return nil, fmt.Sprintf("The column %q is now %s", col.Name, short(now)), nil
		}
	}
	row = map[string]stored{}
	for i, col := range cols {
		s := stored{rows[0][3*i], rows[0][3*i+2].Text}
		if s.class == "text" { // the driver changes the text of a date
			s.cell = rows[0][3*i+1]
		}
		row[col.Name] = s
	}
	return row, "", nil
}

// same tells if the user saw the value v as seen.
func same(v, seen Cell) bool {
	return v.Null == seen.Null && v.Binary == seen.Binary && (v.Null || v.Text == seen.Text && v.Raw == seen.Raw)
}

// short returns the value for an error.
func short(v Cell) string {
	if v.Null {
		return "NULL"
	}
	if r := []rune(v.Text); len(r) > 40 {
		v.Text = string(r[:40]) + "…"
	}
	return fmt.Sprintf("%q", v.Text)
}

// commit ends the transaction. A cancel before the COMMIT saves nothing.
func (c *appConn) commit(ctx context.Context) error {
	// A connection that is already lost gives a clear answer here.
	c.lost = c.d.dl.lost(ctx, c.conn)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if c.lost {
		return errors.New("The connection is lost. No change is saved")
	}
	query, _, done := c.d.dl.cancel(ctx, c.conn)
	if err := query.Err(); err != nil { // the COMMIT is not sent
		done()
		return err
	}
	_, err := c.conn.ExecContext(query, "COMMIT")
	c.lost = done()
	switch {
	case err == nil:
		return nil
	case !c.d.dl.notSaved(c.conn, err):
		return fmt.Errorf("%w (%v)", ErrCommitUnknown, err)
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return err
}
