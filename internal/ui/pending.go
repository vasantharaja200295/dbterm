package ui

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"dbterm/internal/db"
)

// step is one edit of the user.
type step struct {
	kind     db.ChangeKind // Update sets a cell, Insert adds a row, Delete removes a row
	row, col int
	cell     db.Cell
}

// pending has the changes of one result that are not in the database. The new
// rows come after the rows of the database.
type pending struct {
	table db.Table
	names []string    // the table column of each result column; nil until the rows are editable
	rows  [][]db.Cell // from the database

	steps []step
	// The result of the steps.
	set     map[int]map[int]db.Cell // the new values by row and column
	deleted map[int]bool            // rows of the database
	added   int                     // new rows

	unknown bool // a write of these changes can be saved
}

func (p *pending) count() int { return len(p.rows) + p.added }

// Set gives a cell a new value.
func (p *pending) Set(row, col int, c db.Cell) { p.do(step{db.Update, row, col, c}) }

// Add makes a new row at the end.
func (p *pending) Add() { p.do(step{kind: db.Insert}) }

// Delete marks a row for deletion, or removes a new row.
func (p *pending) Delete(row int) { p.do(step{kind: db.Delete, row: row}) }

// do adds a step. A result without known columns has no changes.
func (p *pending) do(s step) {
	if p.names == nil {
		return
	}
	p.steps = append(p.steps, s)
	p.apply(s)
}

// Undo takes back the last step.
func (p *pending) Undo() {
	if len(p.steps) == 0 {
		return
	}
	steps, unknown := p.steps[:len(p.steps)-1], p.unknown
	p.forget()
	for _, s := range steps {
		p.do(s)
	}
	p.unknown = unknown && len(steps) > 0
}

// forget removes all steps.
func (p *pending) forget() { *p = pending{table: p.table, names: p.names, rows: p.rows} }

func (p *pending) apply(s step) {
	if p.set == nil {
		p.set, p.deleted = map[int]map[int]db.Cell{}, map[int]bool{}
	}
	saved := s.row < len(p.rows)
	switch {
	case s.kind == db.Insert:
		p.added++
	case s.kind == db.Delete && saved:
		p.deleted[s.row] = true
	case s.kind == db.Delete: // the new rows after it move up
		p.added--
		for row := s.row; row < p.count(); row++ {
			p.set[row] = p.set[row+1]
		}
		delete(p.set, p.count())
	case saved && p.rows[s.row][s.col] == s.cell:
		delete(p.set[s.row], s.col)
	default:
		if p.set[s.row] == nil {
			p.set[s.row] = map[int]db.Cell{}
		}
		p.set[s.row][s.col] = s.cell
	}
}

// cell returns the value on the screen. A deleted row shows the old values.
// known is false if the user gave no value for a cell of a new row.
func (p *pending) cell(row, col int) (c db.Cell, known bool) {
	if c, ok := p.set[row][col]; ok && !p.deleted[row] {
		return c, true
	}
	if row < len(p.rows) {
		return p.rows[row][col], true
	}
	return db.Cell{}, false
}

// changed tells if the cell has a new value in a row of the database.
func (p *pending) changed(row, col int) bool {
	_, ok := p.set[row][col]
	return ok && row < len(p.rows) && !p.deleted[row]
}

// Count returns the number of changes. A row is one change.
func (p *pending) Count() int {
	n := len(p.deleted) + p.added
	for row, cells := range p.set {
		if row < len(p.rows) && len(cells) > 0 && !p.deleted[row] {
			n++
		}
	}
	return n
}

// Changes returns the deletes, then the updates, then the inserts. A new row
// can then have the unique value of a deleted row.
func (p *pending) Changes() []db.Change {
	cs, _ := p.list()
	return cs
}

// list returns the changes and the row of each of them.
func (p *pending) list() (cs []db.Change, at []int) {
	keys := p.table.PrimaryKey()
	add := func(c db.Change, row int) {
		if c.Kind != db.Insert {
			c.Key = map[string]db.Cell{}
			for i, name := range p.names {
				if slices.Contains(keys, name) {
					c.Key[name] = p.rows[row][i]
				}
			}
		}
		cs, at = append(cs, c), append(at, row)
	}
	for _, row := range slices.Sorted(maps.Keys(p.deleted)) {
		old := map[string]db.Cell{}
		for i, c := range p.rows[row] {
			if !c.Binary {
				old[p.names[i]] = c
			}
		}
		add(db.Change{Kind: db.Delete, Old: old}, row)
	}
	for _, row := range slices.Sorted(maps.Keys(p.set)) {
		if row >= len(p.rows) || len(p.set[row]) == 0 || p.deleted[row] {
			continue
		}
		c := db.Change{Kind: db.Update, Old: map[string]db.Cell{}, New: map[string]db.Cell{}}
		for i, v := range p.set[row] {
			c.Old[p.names[i]], c.New[p.names[i]] = p.rows[row][i], v
		}
		add(c, row)
	}
	for row := len(p.rows); row < p.count(); row++ {
		c := db.Change{Kind: db.Insert, New: map[string]db.Cell{}}
		for i, v := range p.set[row] {
			c.New[p.names[i]] = v
		}
		add(c, row)
	}
	return cs, at
}

// allow makes the rows editable, or tells why they are not. anyCase tells that
// the letter case of a column name does not count.
func (p *pending) allow(t db.Table, columns []string, anyCase bool) string {
	key := t.PrimaryKey()
	switch {
	case t.View:
		return fmt.Sprintf("%q is a view", t.Name)
	case len(key) == 0:
		return "the table has no primary key"
	}
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		i := slices.IndexFunc(t.Columns, func(c db.Column) bool { return c.Name == column })
		if i < 0 && anyCase {
			i = slices.IndexFunc(t.Columns, func(c db.Column) bool { return strings.EqualFold(c.Name, column) })
		}
		switch {
		case i < 0:
			return fmt.Sprintf("the column %q is not in the table", column)
		case slices.Contains(names, t.Columns[i].Name):
			return fmt.Sprintf("the column %q is in the result two times", column)
		}
		names = append(names, t.Columns[i].Name)
	}
	for _, name := range key {
		if !slices.Contains(names, name) {
			return "the result has no primary key"
		}
	}
	p.table, p.names = t, names
	return ""
}

// keyProblem tells why the app cannot find the row again, or returns "".
func (p *pending) keyProblem(row int) string {
	if row >= len(p.rows) {
		return ""
	}
	key := p.table.PrimaryKey()
	for i, c := range p.rows[row] {
		if !slices.Contains(key, p.names[i]) {
			continue
		}
		switch {
		case c.Binary:
			return fmt.Sprintf("the key column %q has binary data", p.names[i])
		case c.Null:
			return fmt.Sprintf("the key column %q is NULL", p.names[i])
		}
	}
	return ""
}
