package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// dialog asks a yes or no question.
type dialog struct {
	question string
	yes      tea.Cmd
	onYes    bool // the selected answer; no is the default
}

// ask shows the question. yes runs only if the user answers yes.
func (a *App) ask(question string, yes tea.Cmd) {
	a.dialog = &dialog{question: question, yes: yes}
}

func (a *App) dialogKey(k string) tea.Cmd {
	d := a.dialog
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
	lines = append(lines, yes+"  "+no+strings.Repeat(" ", w-answers))
	indent := strings.Repeat(" ", (width-w-2)/2)
	box := frame("Confirm", w+2, len(lines)+2, true, lines)
	return strings.Repeat("\n", max((height-len(box))/2, 0)) + indent + strings.Join(box, "\n"+indent)
}
