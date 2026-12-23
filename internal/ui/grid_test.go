package ui

import (
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"dbterm/internal/db"
)

func TestCleanCell(t *testing.T) {
	for in, want := range map[string]string{
		"a\nb": "a↵b", "a\r\nb": "a↵b", "a\tb": "a b",
		"\x1b[31mred": "␛[31mred", "\x07x\u009b": "␀x␀", "日本": "日本",
		"a\u202eb\u2066c\u200ed\u200f": "a␀b␀c␀d␀",
	} {
		if got := cleanCell(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestGridWidth(t *testing.T) {
	r := db.Result{}
	var row, nulls []db.Cell
	for i := range 40 {
		r.Columns = append(r.Columns, "列"+strconv.Itoa(i)+"\x1b[2J")
		text := []string{"日本語テキスト", strings.Repeat("long ", 1<<20), "a\nb\x07", "", "👩‍👩‍👧‍👦é"}[i%5]
		row = append(row, db.Cell{Text: text})
		nulls = append(nulls, db.Cell{Null: true})
	}
	r.Rows = [][]db.Cell{row, nulls, row}
	var g grid
	g.SetResult(r)
	defer func() { widths = ansi.WcWidth }()
	for _, method := range []ansi.Method{ansi.WcWidth, ansi.GraphemeWidth} {
		widths = method
		g.measureAll()
		for _, w := range []int{1, 7, 41, 74, 200} {
			for _, k := range []string{"home", "right", "right", "end", "left"} {
				g.key(k, 5)
				lines := strings.Split(g.View(w, 6), "\n")
				if len(lines) != 6 {
					t.Fatalf("w=%d: %d lines", w, len(lines))
				}
				for _, line := range lines {
					if got := method.StringWidth(line); got != w {
						t.Errorf("w=%d key=%s: width %d: %q", w, k, got, ansi.Strip(line))
					}
					if strings.Contains(line, "\x1b[2J") || strings.Contains(line, "\x07") {
						t.Errorf("raw control text: %q", line)
					}
				}
			}
		}
	}
	// The cursor column is on the screen.
	g.key("end", 5)
	if !strings.Contains(ansi.Strip(g.View(41, 6)), "列39") {
		t.Error("the last column is not visible")
	}
}

func TestGridNull(t *testing.T) {
	var g grid
	g.SetResult(db.Result{Columns: []string{"a", "b"}, Rows: [][]db.Cell{{{Text: "x"}, {Null: true}}, {{Text: "NULL"}, {Text: "NULL"}}}})
	lines := strings.Split(g.View(20, 4), "\n")
	if !strings.Contains(lines[2], dim+"NULL"+reset) || strings.Contains(lines[3], dim) {
		t.Errorf("%q", lines)
	}
	if g.row != 0 || g.col != 0 {
		t.Error(g.row, g.col)
	}
}

// The user can set the width of a column. It stays for the same columns.
func TestColumnWidth(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	g := &a.view().grid
	screen(a)
	x, y := a.areas().grid.x+g.markW+g.colW(0)+gapW, a.areas().grid.y+g.headH-2 // the names
	line := x + g.colW(1) + 1                                                   // the line after the column
	if got := strings.Split(screen(a), "\n"); []rune(got[y])[line] != '│' || []rune(got[y+1])[line] != '┼' || []rune(got[y+2])[line] != '│' {
		t.Fatal("no grid", screen(a))
	}
	w := g.colW(1)
	dragTo(a, line, y, line+9, y)
	if g.colW(1) != w+9 {
		t.Fatal(g.colW(1), w)
	}
	exactSize(t, a)
	dragTo(a, line+9, y+2, line-60, y+2) // also in a row, and never below the limit
	if g.colW(1) != minColW {
		t.Error(g.colW(1))
	}
	exactSize(t, a)

	// A double click fits the full value, also a long one.
	edit(a, 0, 1, strings.Repeat("long ", 20))
	screen(a) // the marks of the change take two columns
	line = x + len(noMark) + g.colW(1) + 1
	clickAt(a, line, y)
	a.Update(tea.MouseClickMsg{X: line, Y: y, Button: tea.MouseLeft})
	if g.colW(1) < 100 {
		t.Error("fit", g.colW(1))
	}
	send(a, "alt+4", "u")

	// The keys, and a new load of the same table.
	at(a, 0, 1)
	g.setW(1, 10)
	send(a, "+", "=", "-")
	if g.colW(1) != 12 {
		t.Error("keys", g.colW(1))
	}
	a.focus = schemaID
	rows(a, "orders")
	if g.colW(1) != 12 {
		t.Error("the width is lost", g.colW(1))
	}
	rows(a, "customers")
	if len(g.set) != 0 {
		t.Error("a different table has the width", g.set)
	}
}

// The grid is a closed box, and nothing is drawn after its right line.
func TestGridBox(t *testing.T) {
	r := db.Result{Columns: []string{"id", "name"}, Rows: [][]db.Cell{{{Text: "1"}, {Text: "Asha"}}, {{Text: "2"}, {Text: "Ravi"}}}}
	draw := func(g *grid, h int) string {
		var out []string
		for _, l := range strings.Split(g.View(24, h), "\n") {
			if i := strings.LastIndex(l, "│"); i >= 0 && strings.Contains(l[i:], "\x1b[48") {
				t.Errorf("a color after the grid: %q", l)
			}
			out = append(out, strings.TrimRight(ansi.Strip(l), " "))
		}
		return strings.TrimRight(strings.Join(out, "\n"), "\n")
	}
	var g grid
	g.SetResult(r)
	g.widths = []int{2, 4}
	if got, want := draw(&g, 9), "┌────┬──────┐\n│ id │ name │\n├────┼──────┤\n│ 1  │ Asha │\n├────┼──────┤\n│ 2  │ Ravi │\n└────┴──────┘"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// The box is also closed if there are more rows.
	for range 20 {
		r.Rows = append(r.Rows, r.Rows[0])
	}
	g.SetResult(r)
	g.widths = []int{2, 4}
	if got := draw(&g, 9); strings.Count(got, "\n") != 8 || !strings.HasSuffix(got, "└────┴──────┘") {
		t.Error(got)
	}
	r.Rows = nil
	g.SetResult(r)
	g.widths = []int{2, 4}
	if got, want := draw(&g, 9), "┌────┬──────┐\n│ id │ name │\n└────┴──────┘\nNo rows"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
