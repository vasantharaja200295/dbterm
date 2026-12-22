package ui

import (
	"strconv"
	"strings"
	"testing"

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
	lines := strings.Split(g.View(20, 3), "\n")
	if !strings.Contains(lines[1], dim+"NULL"+reset) || strings.Contains(lines[2], dim) {
		t.Errorf("%q", lines)
	}
	if row, col := g.Selected(); row != 0 || col != 0 {
		t.Error(row, col)
	}
}
