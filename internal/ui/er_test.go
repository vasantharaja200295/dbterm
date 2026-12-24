package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/workspace"
)

func TestDiagram(t *testing.T) {
	root := t.TempDir()
	makeDB(t, filepath.Join(root, "local.db"),
		"CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT, boss INTEGER REFERENCES users(id))",
		"CREATE TABLE products (id INTEGER PRIMARY KEY, title TEXT)",
		"CREATE TABLE orders (id INTEGER PRIMARY KEY, user_id INTEGER REFERENCES users(id), product_id INTEGER REFERENCES products(id), note TEXT)",
		"CREATE TABLE profile (user_id INTEGER PRIMARY KEY REFERENCES users(id))",
		"CREATE TABLE alone (x TEXT)", "CREATE VIEW v AS SELECT 1")
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), "default = \"local\"\n[[connection]]\nname = \"local\"\ndriver = \"sqlite\"\npath = \"local.db\"\n")
	a := New(load(t, root), "", "", workspace.OpenStore(t.TempDir()))
	a.Update(tea.WindowSizeMsg{Width: 140, Height: 45})
	a.Auto = true
	settle(a, a.Init())
	t.Cleanup(func() { a.dialog = nil; send(a, "ctrl+q") })
	send(a, "alt+1", "m")
	p, _ := a.pane().(*erPane)
	if p == nil || p.d == nil {
		t.Fatal(a.msg + "\n" + screen(a))
	}
	shows(t, a, "5 tables  4 relations", "╭─ users", "╭─ orders", "╭─ alone", "├─n─", "1─┤", "Save as SVG")
	hides(t, a, "╭─ v ")
	t.Log("\n" + screen(a))

	pick := func(name string) {
		t.Helper()
		send(a, "/")
		typeText(a, name)
		send(a, "enter")
		if p.tables[p.sel].Name != name {
			t.Fatal(p.tables[p.sel].Name)
		}
	}
	pick("orders")
	send(a, "enter")
	shows(t, a, "Structure of orders", "product_id")
	send(a, "esc")
	before := p.sel
	send(a, "right")
	send(a, "left")
	if p.sel == before && len(p.d.Boxes) > 1 {
		send(a, "left")
	}
	pick("alone")
	send(a, "a", "enter")
	typeText(a, "products")
	send(a, "enter", "enter")
	shows(t, a, "5 relations", "database did not change")
	send(a, "d", "enter")
	shows(t, a, "4 relations")
	send(a, "x")
	shows(t, a, "local.svg")
	send(a, "enter")
	data, err := os.ReadFile(filepath.Join(root, "local.svg"))
	if err != nil || !strings.HasPrefix(string(data), "<svg") {
		t.Error(err)
	}
	send(a, "x", "enter")
	shows(t, a, "Replace it?")
	send(a, "n")

	// A scrolled diagram in a small window keeps the size of the screen.
	for _, size := range [][2]int{{80, 20}, {100, 30}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, k := range []string{"shift+right", "shift+down", "pgdown", "shift+left", "home", "f", "down", "right"} {
			send(a, k)
			lines := strings.Split(screen(a), "\n")
			if len(lines) != size[1] {
				t.Fatalf("%v %s: %d lines", size, k, len(lines))
			}
			for _, line := range lines {
				if w := widths.StringWidth(line); w != size[0] {
					t.Fatalf("%v %s: width %d %q", size, k, w, line)
				}
			}
		}
	}
	send(a, "alt+w")
	if a.pane() != nil {
		t.Error("the tab did not close")
	}
}

func TestMongoDiagram(t *testing.T) {
	a := mongoApp(t, "ui_er", `const u = [ObjectId(), ObjectId()]; db.users.insertMany(u.map((_id) => ({ _id, name: "a" }))); db.products.insertMany([{ _id: 1, title: "x" }]);
		db.orders.insertMany([{ user: u[0], items: [{ product_id: 1 }] }, { user: u[1] }])`)
	s := &a.view().schema
	for i, n := range s.rows() {
		if n.text == "ui_er" {
			s.cursor = i
		}
	}
	send(a, "alt+1", "m")
	shows(t, a, "3 collections  2 relations", "items.product_id", "╭─ users", "├─n─", "n─┤", "1─┤")
	t.Log("\n" + screen(a))
	send(a, "enter")
	if p, ok := a.pane().(*collPane); !ok || p.coll == "" {
		t.Error("enter does not open the collection")
	}
}
