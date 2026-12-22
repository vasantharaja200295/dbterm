package ui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// widths is the method for all text widths. It must be the method of the
// renderer, or the borders move. One program has one terminal.
var widths = ansi.WcWidth

// followRenderer changes the method on the same report as Bubble Tea does.
func (a *App) followRenderer(mode ansi.Mode, value ansi.ModeSetting) {
	if mode == ansi.ModeUnicodeCore && (value == ansi.ModeReset ||
		value == ansi.ModeSet || value == ansi.ModePermanentlySet) {
		widths = ansi.GraphemeWidth
		for _, s := range a.conns {
			s.grid.measureAll()
		}
	}
}

// cut shortens s to w columns. s has no escape codes.
//
// ansi.TruncateWc is not used: it first tests the grapheme width, so its
// result can be too wide.
func cut(s string, w int) string {
	if widths.StringWidth(s) <= w {
		return s
	}
	if w < 1 {
		return ""
	}
	end, used := 0, 0
	for end < len(s) {
		cluster, cw := ansi.FirstGraphemeCluster(s[end:], widths)
		if used+cw > w-1 { // one column for the mark
			break
		}
		end, used = end+len(cluster), used+cw
	}
	return s[:end] + "…"
}

// fit cleans s, and cuts or fills it to exactly w columns.
func fit(s string, w int) string {
	s = cut(cleanCell(head(s, w)), w)
	return s + strings.Repeat(" ", max(w-widths.StringWidth(s), 0))
}
