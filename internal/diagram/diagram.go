// Package diagram places tables on a plane and draws the lines of their
// relations. All sizes are in characters.
package diagram

import (
	"cmp"
	"fmt"
	"html"
	"slices"
	"strings"
)

// Field is one row of a box.
type Field struct {
	Name, Type string
	Key        bool
}

// Box is a table. Layout sets the place and the size.
type Box struct {
	Title      string
	Fields     []Field
	X, Y, W, H int
	NameW      int // the width of the names
}

// Link is a relation from a field of a box to a field of a different one, or of
// the same one. The numbers are the places in the lists; a field of -1 is the
// title. Many tells that the end can have more than one row.
type Link struct {
	From, FromField  int
	To, ToField      int
	ManyFrom, ManyTo bool

	points [][2]int
}

// Diagram is the result of Layout.
type Diagram struct {
	Boxes []Box
	Links []Link
	W, H  int
	cells map[[2]int]cell
}

// cell has the directions of the lines at a place, or a letter.
type cell struct {
	lines byte
	text  rune
	links []int
}

const (
	up = 1 << iota
	down
	left
	right
)

// The characters for each set of directions.
var lineRunes = [16]rune{' ', '│', '│', '│', '─', '┘', '┐', '┤', '─', '└', '┌', '├', '─', '┴', '┬', '┼'}

const (
	maxNameW  = 26
	maxTypeW  = 18
	gapY      = 1
	laneW     = 2
	minGapX   = 8
	looseCols = 130 // the width for the boxes without a relation
)

// Layout places the boxes. A box and the boxes with a relation to it are in
// columns next to each other, so a line never crosses a box.
func Layout(boxes []Box, links []Link, width func(string) int) *Diagram {
	d := &Diagram{Boxes: slices.Clone(boxes), Links: slices.Clone(links), cells: map[[2]int]cell{}}
	for i := range d.Boxes {
		b := &d.Boxes[i]
		typeW := 0
		b.NameW = 1
		for _, f := range b.Fields {
			b.NameW = max(b.NameW, min(width(f.Name), maxNameW))
			typeW = max(typeW, min(width(f.Type), maxTypeW))
		}
		b.W = max(b.NameW+typeW+6, min(width(b.Title), maxNameW+maxTypeW)+6)
		b.H = len(b.Fields) + 2
	}
	next := make([][]int, len(boxes))
	for _, l := range d.Links {
		if l.From != l.To {
			next[l.From] = append(next[l.From], l.To)
			next[l.To] = append(next[l.To], l.From)
		}
	}
	self := map[int]bool{}
	for _, l := range d.Links {
		self[l.From] = self[l.From] || l.From == l.To
	}

	// Each group of boxes with relations has its own part of the plane.
	order := make([]int, len(boxes))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return len(next[b]) - len(next[a]) })
	seen := make([]bool, len(boxes))
	y := 0
	var loose []int
	for _, root := range order {
		if seen[root] {
			continue
		}
		if len(next[root]) == 0 && !self[root] {
			loose = append(loose, root)
			continue
		}
		seen[root] = true
		columns := [][]int{{root}}
		for at := columns[0]; len(at) > 0; {
			var more []int
			for _, b := range at {
				for _, n := range next[b] {
					if !seen[n] {
						seen[n] = true
						more = append(more, n)
					}
				}
			}
			if len(more) > 0 {
				columns = append(columns, more)
			}
			at = more
		}
		y = d.place(columns, next, y) + 2
	}
	// The other boxes fill rows below.
	slices.SortFunc(loose, func(a, b int) int { return strings.Compare(d.Boxes[a].Title, d.Boxes[b].Title) })
	x, rowH := 0, 0
	for _, i := range loose {
		b := &d.Boxes[i]
		if x > 0 && x+b.W > max(looseCols, d.W) {
			x, y, rowH = 0, y+rowH+gapY, 0
		}
		b.X, b.Y = x, y
		x += b.W + 3
		rowH = max(rowH, b.H)
	}
	for _, b := range d.Boxes {
		d.W, d.H = max(d.W, b.X+b.W), max(d.H, b.Y+b.H)
	}
	return d
}

// place sets the places of one group, from the row y. It returns the last row.
func (d *Diagram) place(columns [][]int, next [][]int, y int) int {
	middle := func(i int) float64 { b := d.Boxes[i]; return float64(b.Y) + float64(b.H)/2 }
	stack := func(col []int) int {
		at := y
		for _, i := range col {
			d.Boxes[i].Y = at
			at += d.Boxes[i].H + gapY
		}
		return at - gapY - y
	}
	inside := make([]map[int]bool, len(columns))
	for c, col := range columns {
		inside[c] = map[int]bool{}
		for _, i := range col {
			inside[c][i] = true
		}
		stack(col)
	}
	// Put each box near the boxes that it has a line to.
	sortBy := func(c, other int) {
		mean := map[int]float64{}
		for _, i := range columns[c] {
			sum, n := 0.0, 0.0
			for _, o := range next[i] {
				if inside[other][o] {
					sum, n = sum+middle(o), n+1
				}
			}
			if mean[i] = middle(i); n > 0 {
				mean[i] = sum / n
			}
		}
		slices.SortStableFunc(columns[c], func(a, b int) int { return cmp.Compare(mean[a], mean[b]) })
		stack(columns[c])
	}
	for range 3 {
		for c := 1; c < len(columns); c++ {
			sortBy(c, c-1)
		}
		for c := len(columns) - 2; c >= 0; c-- {
			sortBy(c, c+1)
		}
	}
	tallest := 0
	heights := make([]int, len(columns))
	for c, col := range columns {
		heights[c] = stack(col)
		tallest = max(tallest, heights[c])
	}
	x := 0
	for c, col := range columns {
		w := 0
		for _, i := range col {
			d.Boxes[i].X = x
			d.Boxes[i].Y += (tallest - heights[c]) / 2
			w = max(w, d.Boxes[i].W)
		}
		// The lines between this column and the next one, and in this column.
		var here []int
		for i, l := range d.Links {
			if inside[c][l.From] && (inside[c][l.To] || c+1 < len(columns) && inside[c+1][l.To]) ||
				inside[c][l.To] && c+1 < len(columns) && inside[c+1][l.From] {
				here = append(here, i)
			}
		}
		x += w + d.lanes(here, x+w, c+1 < len(columns), inside[c], w, columns, c)
	}
	d.W = max(d.W, x)
	return y + tallest
}

// row is the screen row of an end of a link.
func (d *Diagram) row(box, field int) int { return d.Boxes[box].Y + 1 + field }

// lanes gives each link of one channel a vertical line, and draws it. Links to
// the same field share one. It returns the width of the channel.
func (d *Diagram) lanes(links []int, from int, more bool, inside map[int]bool, w int, columns [][]int, c int) int {
	if len(links) == 0 {
		if more {
			return minGapX
		}
		return 0
	}
	// The next column does not have its place yet, so set the rows first.
	if more {
		h := 0
		for _, i := range columns[c+1] {
			h += d.Boxes[i].H + gapY
		}
		tallest := 0
		for _, col := range columns {
			t := -gapY
			for _, i := range col {
				t += d.Boxes[i].H + gapY
			}
			tallest = max(tallest, t)
		}
		shift := (tallest - (h - gapY)) / 2
		for _, i := range columns[c+1] {
			d.Boxes[i].Y += shift
		}
		defer func() {
			for _, i := range columns[c+1] {
				d.Boxes[i].Y -= shift
			}
		}()
	}
	type group struct {
		links  []int
		lo, hi int
		lane   int
	}
	var groups []*group
	index := map[[2]int]*group{}
	for _, i := range links {
		l := d.Links[i]
		key := [2]int{l.To, l.ToField}
		g := index[key]
		a, b := d.row(l.From, l.FromField), d.row(l.To, l.ToField)
		if g == nil {
			g = &group{lo: min(a, b), hi: max(a, b)}
			index[key] = g
			groups = append(groups, g)
		}
		g.links = append(g.links, i)
		g.lo, g.hi = min(g.lo, a, b), max(g.hi, a, b)
	}
	slices.SortStableFunc(groups, func(a, b *group) int { return cmp.Or((a.hi-a.lo)-(b.hi-b.lo), a.lo-b.lo) })
	var lanes [][]*group
	for _, g := range groups {
		g.lane = -1
		for i, lane := range lanes {
			if !slices.ContainsFunc(lane, func(o *group) bool { return g.lo <= o.hi && o.lo <= g.hi }) {
				g.lane = i
				break
			}
		}
		if g.lane < 0 {
			g.lane = len(lanes)
			lanes = append(lanes, nil)
		}
		lanes[g.lane] = append(lanes[g.lane], g)
	}
	channel := max(len(lanes)*laneW+6, minGapX)
	for _, g := range groups {
		x := from + 3 + g.lane*laneW
		for _, i := range g.links {
			l := &d.Links[i]
			end := func(box, field int) [2]int {
				b := d.Boxes[box]
				if inside[box] {
					return [2]int{b.X + b.W, d.row(box, field)}
				}
				return [2]int{from + channel - 1, d.row(box, field)}
			}
			a, b := end(l.From, l.FromField), end(l.To, l.ToField)
			l.points = [][2]int{a, {x, a[1]}, {x, b[1]}, b}
			d.draw(i)
		}
	}
	if !more {
		return channel - 2
	}
	return channel
}

func (d *Diagram) add(x, y int, lines byte, link int) {
	c := d.cells[[2]int{x, y}]
	c.lines |= lines
	if !slices.Contains(c.links, link) {
		c.links = append(slices.Clip(c.links), link)
	}
	d.cells[[2]int{x, y}] = c
}

// draw puts a link in the cells.
func (d *Diagram) draw(i int) {
	l := d.Links[i]
	for n := 1; n < len(l.points); n++ {
		a, b := l.points[n-1], l.points[n]
		switch {
		case a[1] == b[1] && a[0] != b[0]:
			for x := min(a[0], b[0]); x < max(a[0], b[0]); x++ {
				d.add(x, a[1], right, i)
				d.add(x+1, a[1], left, i)
			}
		case a[0] == b[0] && a[1] != b[1]:
			for y := min(a[1], b[1]); y < max(a[1], b[1]); y++ {
				d.add(a[0], y, down, i)
				d.add(a[0], y+1, up, i)
			}
		}
	}
	mark := func(end, second [2]int, many bool) {
		x := end[0] + 1
		if second[0] < end[0] {
			x = end[0] - 1
		}
		c := d.cells[[2]int{x, end[1]}]
		if c.text = '1'; many {
			c.text = 'n'
		}
		d.cells[[2]int{x, end[1]}] = c
	}
	last := len(l.points) - 1
	mark(l.points[0], l.points[1], l.ManyFrom)
	mark(l.points[last], l.points[last-1], l.ManyTo)
}

// Ends returns the rows of a box that have a line at the left and at the right.
func (d *Diagram) Ends(box int) (leftRows, rightRows map[int]bool) {
	leftRows, rightRows = map[int]bool{}, map[int]bool{}
	b := d.Boxes[box]
	for _, l := range d.Links {
		if len(l.points) == 0 {
			continue
		}
		for _, e := range []struct {
			box int
			at  [2]int
		}{{l.From, l.points[0]}, {l.To, l.points[len(l.points)-1]}} {
			if e.box != box {
				continue
			}
			if e.at[0] >= b.X+b.W {
				rightRows[e.at[1]-b.Y] = true
			} else {
				leftRows[e.at[1]-b.Y] = true
			}
		}
	}
	return leftRows, rightRows
}

// Line returns the characters between two columns of a row. on tells if one of
// the links of the box runs there.
func (d *Diagram) Line(y, from, to, box int, f func(r rune, on bool)) {
	for x := from; x < to; x++ {
		c := d.cells[[2]int{x, y}]
		r := lineRunes[c.lines]
		if c.text != 0 {
			r = c.text
		}
		f(r, slices.ContainsFunc(c.links, func(i int) bool { return d.Links[i].From == box || d.Links[i].To == box }))
	}
}

// SVG draws the diagram as a picture.
func (d *Diagram) SVG() string {
	const cw, ch, pad = 8, 18, 20
	x := func(v int) int { return v*cw + pad }
	y := func(v int) int { return v*ch + pad }
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" font-family="Consolas, Menlo, monospace" font-size="13">`+"\n", d.W*cw+2*pad, d.H*ch+2*pad)
	fmt.Fprintf(&b, `<rect width="100%%" height="100%%" fill="#282c34"/>`+"\n")
	for _, l := range d.Links {
		if len(l.points) == 0 {
			continue
		}
		var path []string
		for i, p := range l.points {
			px := x(p[0]) + cw/2
			// The ends touch the boxes.
			if box := map[int]int{0: l.From, len(l.points) - 1: l.To}; i == 0 || i == len(l.points)-1 {
				if e := d.Boxes[box[i]]; p[0] >= e.X+e.W {
					px = x(e.X + e.W)
				} else {
					px = x(e.X)
				}
			}
			path = append(path, fmt.Sprintf("%d,%d", px, y(p[1])+ch/2))
		}
		fmt.Fprintf(&b, `<polyline points="%s" fill="none" stroke="#98c379" stroke-width="1.5"/>`+"\n", strings.Join(path, " "))
		last := len(l.points) - 1
		for _, e := range []struct {
			box  int
			at   [2]int
			many bool
		}{{l.From, l.points[0], l.ManyFrom}, {l.To, l.points[last], l.ManyTo}} {
			text, px := "1", x(e.at[0])+cw/2
			if e.many {
				text = "n"
			}
			if box := d.Boxes[e.box]; e.at[0] < box.X+box.W {
				px = x(box.X) - 10
			}
			fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#e5c07b" font-size="11">%s</text>`+"\n", px, y(e.at[1])+ch/2-4, text)
		}
	}
	for _, t := range d.Boxes {
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="6" fill="#21252b" stroke="#61afef"/>`+"\n", x(t.X), y(t.Y), t.W*cw, t.H*ch)
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#61afef" font-weight="bold">%s</text>`+"\n", x(t.X)+10, y(t.Y)+14, html.EscapeString(clip(t.Title, t.W-3)))
		for i, f := range t.Fields {
			color := "#abb2bf"
			if f.Key {
				color = "#e5c07b"
			}
			row := y(t.Y+1+i) + 14
			fmt.Fprintf(&b, `<text x="%d" y="%d" fill="%s">%s</text><text x="%d" y="%d" fill="#7f848e">%s</text>`+"\n", x(t.X)+10, row, color, html.EscapeString(clip(f.Name, t.NameW)), x(t.X+t.NameW+3), row, html.EscapeString(clip(f.Type, t.W-t.NameW-4)))
		}
	}
	return b.String() + "</svg>\n"
}

func clip(s string, w int) string {
	r := []rune(strings.Map(func(r rune) rune {
		if r < ' ' {
			return ' '
		}
		return r
	}, s))
	if len(r) > max(w, 1) {
		return string(r[:max(w, 1)-1]) + "…"
	}
	return string(r)
}
