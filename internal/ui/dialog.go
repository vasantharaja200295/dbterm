package ui

import (
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

// dialog asks a yes or no question, or for a line of text if done is set, or
// for one of the items if pick is set, or shows the form.
type dialog struct {
	question string
	yes      tea.Cmd
	onYes    bool // the selected answer; no is the default

	value  string
	done   func(value string) tea.Cmd // runs in Update
	cancel func() tea.Cmd             // runs in Update if the user gives no text; can be nil
	secret bool                       // show dots

	form *form

	list
	title  string // of a list or a line of text
	items  []string
	keys   map[string]func(i int) tea.Cmd // more keys of a list; i is -1 without items
	pick   func(i int) tea.Cmd            // runs in Update
	search []string                       // if set, typed text filters the items by this lower case text
	shown  []int                          // the items that match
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
	if d.form != nil {
		return a.formKey(d.form, m)
	}
	if d.done != nil {
		switch k {
		case "enter":
			a.dialog = nil
			return d.done(d.value)
		case "esc", "ctrl+q":
			a.dialog = nil
			if d.cancel != nil {
				return d.cancel()
			}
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
		if act := d.keys[k]; act != nil {
			return act(min(d.cursor, len(d.items)-1))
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
		a.yes = a.inputs
		return d.yes
	}
	return nil
}

func (d *dialog) view(width, height int) string {
	w := min(width-4, 70)
	if d.form != nil {
		return box(d.form.title(), d.form.view(w), w, width, height)
	}
	lines := append(wrap(d.question, w, height-6), strings.Repeat(" ", w))
	yes, no := " Yes ", reverse+" No "+reset
	if d.onYes {
		yes, no = reverse+" Yes "+reset, " No "
	}
	answers := len(" Yes ") + 2 + len(" No ")
	answer := yes + "  " + no + strings.Repeat(" ", w-answers)
	if d.done != nil || d.search != nil {
		value := cleanCell(d.value)
		if d.secret {
			value = dots(d.value, w)
		}
		value = cutLeft(value, w-1)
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
		title = d.title
		fallthrough
	default:
		lines = append(lines, answer)
	}
	return box(title, lines, w, width, height)
}

// box draws a frame around lines of w columns in the middle of the screen.
func box(title string, lines []string, w, width, height int) string {
	indent := strings.Repeat(" ", (width-w-2)/2)
	rows := frame(title, w+2, len(lines)+2, true, lines)
	return strings.Repeat("\n", max((height-len(rows))/2, 0)) + indent + strings.Join(rows, "\n"+indent)
}

// dots hides a password in w columns at most.
func dots(password string, w int) string {
	return strings.Repeat("•", min(utf8.RuneCountInString(password), w))
}
