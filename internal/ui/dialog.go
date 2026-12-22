package ui

import (
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

// dialog asks a yes or no question, or for a line of text if done is set, or
// for one of the items if pick is set.
type dialog struct {
	question string
	yes      tea.Cmd
	onYes    bool // the selected answer; no is the default

	value string
	done  func(value string) // runs in Update

	list
	title  string // of a list
	items  []string
	pick   func(i int) tea.Cmd // runs in Update
	search []string            // if set, typed text filters the items by this lower case text
	shown  []int               // the items that match
}

// filter finds the items that match the typed text.
func (d *dialog) filter() {
	want := strings.ToLower(d.value)
	d.shown = d.shown[:0]
	for i := range d.items {
		if d.search == nil || strings.Contains(d.search[i], want) {
			d.shown = append(d.shown, i)
		}
	}
}

// rows returns the number of list rows on a screen with this height.
func (d *dialog) rows(height int) int {
	if d.search != nil {
		return height - 9 // one row shows the typed text
	}
	return height - 8
}

// ask shows the question. yes runs only if the user answers yes.
func (a *App) ask(question string, yes tea.Cmd) {
	a.dialog = &dialog{question: question, yes: yes}
}

func (a *App) dialogKey(m tea.KeyPressMsg) tea.Cmd {
	d, k := a.dialog, m.String()
	if d.done != nil {
		switch k {
		case "enter":
			a.dialog = nil
			d.done(d.value)
		case "esc", "ctrl+q":
			a.dialog = nil
		case "backspace":
			_, size := utf8.DecodeLastRuneInString(d.value)
			d.value = d.value[:len(d.value)-size]
		default:
			d.value += m.Text
		}
		return nil
	}
	if d.pick != nil {
		if d.shown == nil {
			d.filter()
		}
		switch k {
		case "enter":
			if len(d.shown) > 0 {
				a.dialog = nil
				return d.pick(d.shown[d.cursor])
			}
		case "esc", "ctrl+q", "ctrl+t":
			a.dialog = nil
		case "backspace":
			if d.search != nil {
				_, size := utf8.DecodeLastRuneInString(d.value)
				d.value, d.cursor = d.value[:len(d.value)-size], 0
				d.filter()
			}
		default:
			if d.search != nil && m.Text != "" {
				d.value, d.cursor = d.value+m.Text, 0
				d.filter()
				return nil
			}
			d.key(k, len(d.shown), d.rows(a.height))
		}
		return nil
	}
	switch k {
	case "left", "right", "tab":
		d.onYes = !d.onYes
		return nil
	case "enter":
	case "y":
		d.onYes = true
	case "n", "esc", "ctrl+q":
		d.onYes = false
	default:
		return nil
	}
	a.dialog = nil
	if d.onYes {
		return d.yes
	}
	return nil
}

func (d *dialog) view(width, height int) string {
	w := min(width-4, 70)
	lines := append(wrap(d.question, w, height-6), strings.Repeat(" ", w))
	yes, no := " Yes ", reverse+" No "+reset
	if d.onYes {
		yes, no = reverse+" Yes "+reset, " No "
	}
	answers := len(" Yes ") + 2 + len(" No ")
	answer := yes + "  " + no + strings.Repeat(" ", w-answers)
	if d.done != nil || d.search != nil {
		value := cutLeft(cleanCell(d.value), w-1)
		answer = value + reverse + " " + reset + strings.Repeat(" ", max(w-1-widths.StringWidth(value), 0))
	}
	title := "Confirm"
	switch {
	case d.pick != nil:
		title = d.title
		if d.shown == nil {
			d.filter()
		}
		if d.search != nil {
			lines = append(lines, answer)
		}
		lines = append(lines, d.list.view(len(d.shown), w, d.rows(height), true, func(i int) string { return d.items[d.shown[i]] })...)
	case d.done != nil:
		title = "New file"
		fallthrough
	default:
		lines = append(lines, answer)
	}
	indent := strings.Repeat(" ", (width-w-2)/2)
	box := frame(title, w+2, len(lines)+2, true, lines)
	return strings.Repeat("\n", max((height-len(box))/2, 0)) + indent + strings.Join(box, "\n"+indent)
}
