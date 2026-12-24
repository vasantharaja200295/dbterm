package diagram

import (
	"encoding/xml"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

func draw(d *Diagram) string {
	grid := make([][]rune, d.H)
	for y := range grid {
		d.Line(y, 0, d.W+2, 0, func(r rune, _ bool) { grid[y] = append(grid[y], r) })
	}
	for i, b := range d.Boxes {
		l, r := d.Ends(i)
		for y := range b.H {
			for x := range b.W {
				c := ' '
				switch {
				case y == 0 || y == b.H-1:
					c = '-'
				case x == 0 && l[y] || x == b.W-1 && r[y]:
					c = '+'
				case x == 0 || x == b.W-1:
					c = '|'
				}
				if s := []rune(b.Title); y == 0 && x > 0 && x <= len(s) {
					c = s[x-1]
				}
				grid[b.Y+y][b.X+x] = c
			}
		}
	}
	var out []string
	for _, row := range grid {
		out = append(out, strings.TrimRight(string(row), " "))
	}
	return strings.Join(out, "\n")
}

func box(title string, fields int) Box {
	b := Box{Title: title}
	for i := range fields {
		b.Fields = append(b.Fields, Field{Name: fmt.Sprint("f", i), Type: "int"})
	}
	return b
}

func TestLayout(t *testing.T) {
	d := Layout([]Box{box("orders", 3), box("users", 1), box("products", 2), box("alone", 1)},
		[]Link{{From: 0, FromField: 1, To: 1, ToField: 0, ManyFrom: true}, {From: 0, FromField: 2, To: 2, ToField: 0, ManyFrom: true, ManyTo: true}}, utf8.RuneCountInString)
	got := draw(d)
	t.Log("\n" + got)
	for _, part := range []string{"orders", "users", "products", "alone", "+─n─", "1─+", "n─+", "┐", "└"} {
		if !strings.Contains(got, part) {
			t.Errorf("no %q in\n%s", part, got)
		}
	}
}

// In all diagrams, a box must not touch a different box or a line that does not
// end at it, and each line must reach both ends.
func TestLayoutRandom(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for n := range 300 {
		var boxes []Box
		for i := range 1 + r.IntN(14) {
			boxes = append(boxes, box(strings.Repeat("t", 1+r.IntN(12))+fmt.Sprint(i), 1+r.IntN(6)))
		}
		var links []Link
		for range r.IntN(18) {
			a, b := r.IntN(len(boxes)), r.IntN(len(boxes))
			links = append(links, Link{From: a, FromField: r.IntN(len(boxes[a].Fields)+1) - 1, To: b, ToField: r.IntN(len(boxes[b].Fields)+1) - 1})
		}
		d := Layout(boxes, links, utf8.RuneCountInString)
		owner := map[[2]int]int{}
		for i, b := range d.Boxes {
			for y := b.Y; y < b.Y+b.H; y++ {
				for x := b.X; x < b.X+b.W; x++ {
					if o, used := owner[[2]int{x, y}]; used {
						t.Fatalf("%d: the boxes %d and %d are at the same place\n%s", n, o, i, draw(d))
					}
					owner[[2]int{x, y}] = i
				}
			}
		}
		for at := range d.cells {
			if o, used := owner[at]; used {
				t.Fatalf("%d: a line crosses the box %d\n%s", n, o, draw(d))
			}
		}
		for i, l := range d.Links {
			if len(l.points) != 4 {
				t.Fatalf("%d: the link %d has no line", n, i)
			}
			for e, b := range map[int]int{0: l.From, 3: l.To} {
				p, box := l.points[e], d.Boxes[b]
				if p[0] != box.X-1 && p[0] != box.X+box.W || p[1] < box.Y || p[1] >= box.Y+box.H {
					t.Fatalf("%d: the link %d does not reach its box\n%s", n, i, draw(d))
				}
			}
		}
		dec := xml.NewDecoder(strings.NewReader(d.SVG()))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestSVG(t *testing.T) {
	d := Layout([]Box{{Title: "a<b>&\x01", Fields: []Field{{Name: `"x"`, Type: "<script>"}}}}, nil, utf8.RuneCountInString)
	if s := d.SVG(); strings.Contains(s, "<script>") || strings.Contains(s, "\x01") || !strings.Contains(s, "a&lt;b&gt;&amp;") {
		t.Error(s)
	}
}
