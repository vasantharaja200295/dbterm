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
	items []string
	pick  func(i int) // runs in Update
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
		switch k {
		case "enter":
			a.dialog = nil
			d.pick(d.cursor)
		case "esc", "ctrl+q", "ctrl+t":
			a.dialog = nil
		default:
			d.key(k, len(d.items), a.height-8)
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
	if d.done != nil {
		value := cutLeft(cleanCell(d.value), w-1)
		answer = value + reverse + " " + reset + strings.Repeat(" ", max(w-1-widths.StringWidth(value), 0))
	}
	title := "Confirm"
	switch {
	case d.pick != nil:
		title = "Connections"
		lines = append(lines, d.list.view(len(d.items), w, height-8, true, func(i int) string { return d.items[i] })...)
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
