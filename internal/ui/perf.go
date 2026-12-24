package ui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/mdb"
)

const (
	perfEvery = time.Second
	perfKeep  = 120 // points in a chart
)

// perfPane shows the work of the server, one time each second.
type perfPane struct {
	conn         string
	gen          int // a new series of reads stops the old one
	paused, wait bool
	err          string
	last         mdb.Load
	at           time.Time
	rates        map[string][]float64 // by the name of the chart
	hot          []hotRow
	ops          []mdb.Op
	opsErr       string
	list         list
	ctx          context.Context
	cancel       context.CancelFunc
}

type hotRow struct {
	ns          string
	part        float64 // of the time of one second
	read, write float64
}

func (a *App) openPerf(conn string) tea.Cmd {
	p := &perfPane{conn: conn, rates: map[string][]float64{}}
	if !a.openPane(p) {
		return nil
	}
	return p.start(a)
}

func (p *perfPane) name() string         { return "Performance" }
func (p *perfPane) of() (string, string) { return p.conn, "\x00performance" }
func (p *perfPane) top(int) int          { return 8 }
func (p *perfPane) input() *tab          { return nil }
func (p *perfPane) changed(*App) tea.Cmd { return nil }
func (p *perfPane) close()               { p.gen++; p.cancelRead() }
func (p *perfPane) cancelRead() {
	if p.cancel != nil {
		p.cancel()
	}
}

func (p *perfPane) look(*App) tea.Cmd { return nil }

func (p *perfPane) moved(conn string) {
	p.close()
	p.conn, p.wait, p.at, p.rates, p.ops = conn, true, time.Time{}, map[string][]float64{}, nil
}

func (p *perfPane) connected(a *App) tea.Cmd {
	if p.wait {
		return p.start(a)
	}
	return nil
}

func (p *perfPane) start(a *App) tea.Cmd {
	p.gen++
	p.cancelRead()
	p.ctx, p.cancel = context.WithCancel(a.ctx)
	p.wait = false
	return p.read(a, p.gen)
}

func (p *perfPane) read(a *App, gen int) tea.Cmd {
	s := a.conns[p.conn]
	if s == nil || s.mg == nil {
		p.wait, p.at = true, time.Time{}
		return nil
	}
	mg, ctx := s.mg, p.ctx
	return work(func() func() tea.Cmd {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		l, err := mg.Load(ctx)
		now := time.Now()
		ops, opsErr := mg.SlowOps(ctx)
		return func() tea.Cmd {
			if gen != p.gen {
				return nil
			}
			p.err, p.opsErr = "", ""
			if err != nil {
				p.err = err.Error()
			} else {
				p.add(l, now)
			}
			if opsErr != nil {
				p.opsErr = opsErr.Error()
			}
			if !p.paused {
				p.ops = ops
			}
			return p.later(a, gen)
		}
	})
}

// later reads again after a second. It does not read while the tab is hidden.
func (p *perfPane) later(a *App, gen int) tea.Cmd {
	return tea.Tick(perfEvery, func(time.Time) tea.Msg {
		return thenMsg{func() tea.Cmd {
			switch {
			case gen != p.gen:
				return nil
			case p.paused || a.pane() != pane(p):
				return p.later(a, gen)
			}
			return p.read(a, gen)
		}}
	})
}

// add computes the numbers for one second from two reads.
func (p *perfPane) add(l mdb.Load, now time.Time) {
	put := func(name string, v float64) {
		s := append(p.rates[name], v)
		p.rates[name] = s[max(len(s)-perfKeep, 0):]
	}
	if seconds := now.Sub(p.at).Seconds(); !p.at.IsZero() && seconds > 0 && l.Ops["command"] >= p.last.Ops["command"] {
		for _, name := range mdb.OpNames {
			put(name, max(float64(l.Ops[name]-p.last.Ops[name]), 0)/seconds)
		}
		put("in", max(float64(l.In-p.last.In), 0)/seconds)
		put("out", max(float64(l.Out-p.last.Out), 0)/seconds)
		old := map[string]mdb.Hot{}
		for _, h := range p.last.Hot {
			old[h.NS] = h
		}
		p.hot = nil
		for _, h := range l.Hot {
			o, known := old[h.NS]
			if d := float64(h.Micros-o.Micros) / 1e6 / seconds; known && d > 0.0001 {
				p.hot = append(p.hot, hotRow{h.NS, d, float64(h.ReadTime-o.ReadTime) / 1e6 / seconds, float64(h.WriteIn-o.WriteIn) / 1e6 / seconds})
			}
		}
		slices.SortFunc(p.hot, func(a, b hotRow) int { return cmp.Compare(b.part, a.part) })
	}
	put("reads", float64(l.Reads))
	put("writes", float64(l.Writes))
	put("queue", float64(l.QueuedReads+l.QueuedWrite))
	put("connections", float64(l.Connections))
	p.last, p.at = l, now
}

// spark draws the last values as small bars.
func spark(values []float64, w int) string {
	values = values[max(len(values)-w, 0):]
	most := 0.0
	for _, v := range values {
		most = max(most, v)
	}
	var b strings.Builder
	for _, v := range values {
		i := 0
		if most > 0 {
			i = int(v / most * 7)
		}
		if v > 0 {
			i = max(i, 1)
		}
		b.WriteRune([]rune("▁▂▃▄▅▆▇█")[i])
	}
	return strings.Repeat(" ", max(w-len(values), 0)) + b.String()
}

func (p *perfPane) drawTop(a *App, r rect, _ bool) []string {
	s := &strip{a: a, x: r.x, y: r.y, w: r.w}
	state, label := "one read each second", " Pause "
	if p.paused {
		state, label = "paused", " Go on "
	}
	s.add("", " ", nil)
	s.add(th.button, label, func() tea.Cmd { p.paused = !p.paused; return nil })
	s.add(th.muted, "  "+state+fmt.Sprintf("   memory %s MB   connections %d", groups(p.last.Resident), p.last.Connections), nil)
	rows := []string{s.end("", nil, 0)}
	if p.err != "" {
		return append(rows, wrap(p.err, r.w, r.h-1)...)
	}
	half := r.w / 2
	cell := func(name, key, style string, value func(float64) string, w int) string {
		v := p.rates[key]
		text := "–"
		if len(v) > 0 {
			text = value(v[len(v)-1])
		}
		return fitMark(" "+paint(th.muted, fit(name, 15))+fmt.Sprintf("%10s ", text)+paint(style, spark(v, max(w-28, 1))), w)
	}
	rate := func(v float64) string { return fmt.Sprintf("%.4g/s", v) }
	plainNumber := func(v float64) string { return fmt.Sprintf("%.0f", v) }
	size := func(v float64) string { return bytesText(int64(v)) + "/s" }
	left := []string{}
	for _, name := range mdb.OpNames {
		left = append(left, cell(strings.ToUpper(name[:1])+name[1:], name, th.ok, rate, half))
	}
	w := r.w - half
	right := []string{cell("Active reads", "reads", th.accent, plainNumber, w), cell("Active writes", "writes", th.accent, plainNumber, w), cell("Waiting", "queue", th.bad, plainNumber, w),
		cell("Network in", "in", th.warn, size, w), cell("Network out", "out", th.warn, size, w), cell("Connections", "connections", th.view, plainNumber, w)}
	for i := range left {
		rows = append(rows, left[i]+right[i])
	}
	return rows
}

func (p *perfPane) title(*App) string {
	return icons.results + "Active operations, and busy collections"
}

func (p *perfPane) drawMain(a *App, r rect, focused bool) []string {
	if s := a.conns[p.conn]; s == nil || s.mg == nil {
		a.zone(r, func(int, int) tea.Cmd { a.focusOn(resultsID); return p.key(a, keyPress("enter"), true) }, nil)
		return wrap("Not connected.\nClick or press enter.", r.w, r.h)
	}
	left := r.w * 60 / 100
	var ops []string
	h := max(r.h-1, 1)
	switch {
	case p.opsErr != "":
		ops = wrap(p.opsErr, left, h)
	case len(p.ops) == 0:
		ops = wrap("No operation is active now.", left, h)
	default:
		ops = p.list.view(len(p.ops), left, h, focused, func(i int) string {
			o := p.ops[i]
			return fmt.Sprintf("%8d ms  %s %s %s", o.Millis, fit(o.Kind, 8), fit(o.NS, 24), cleanCell(head(mdb.Line(o.Command), left)))
		})
		a.zone(rect{r.x, r.y + 1, left, h}, func(_, y int) tea.Cmd {
			a.focusOn(resultsID)
			if i := p.list.top + y; i < len(p.ops) {
				if p.list.cursor = i; a.click.double {
					return p.key(a, keyPress("enter"), true)
				}
			}
			return nil
		}, func(by int) tea.Cmd { p.list.scroll(by, len(p.ops), h); return nil })
	}
	ops = pad(ops, left, h)
	w := r.w - left - 2
	var hot []string
	for _, x := range p.hot {
		hot = append(hot, fit(x.ns, max(w-26, 4))+fmt.Sprintf(" %6.2f %% %7.2f %7.2f", 100*x.part, 100*x.read, 100*x.write))
	}
	if p.last.HotErr != nil {
		hot = wrap("This server does not give the busy collections.", w, h)
	}
	for i := range hot {
		hot[i] = fitMark(hot[i], w)
	}
	hot = pad(hot, w, h)
	bar := paint(th.border, "│") + " "
	out := []string{paint(bold, fit(" Time         Type     Collection               Command", left)) + bar + paint(bold, fitMark(fit("Collection", max(w-26, 4))+"   Time    Read   Write", w))}
	for i := range h {
		out = append(out, ops[i]+bar+hot[i])
	}
	return out
}

func (p *perfPane) hints(bool) []hint {
	return []hint{{"space", "Pause"}, {"enter", "Full command"}, {"K", "Stop operation"}, {"f5", "Start again"}}
}

func (p *perfPane) key(a *App, m tea.KeyPressMsg, _ bool) tea.Cmd {
	k := m.String()
	s := a.conns[p.conn]
	if s == nil || s.mg == nil {
		if k == "enter" || k == "f5" {
			p.wait = true
			_, cmd := a.conn(p.conn)
			return cmd
		}
		return nil
	}
	switch k {
	case "space":
		p.paused = !p.paused
		return nil
	case "f5", "ctrl+r":
		p.rates, p.at, p.hot = map[string][]float64{}, time.Time{}, nil
		return p.start(a)
	}
	if len(p.ops) == 0 {
		return nil
	}
	p.list.key(k, len(p.ops), 10)
	o := p.ops[p.list.cursor]
	switch k {
	case "enter":
		a.dialog = &dialog{title: "Operation " + mdb.Text(o.ID), question: strings.TrimSpace(fmt.Sprintf("%s on %s, %d ms, from %s %s", o.Kind, o.NS, o.Millis, o.Client, o.State)), body: &textView{text: mdb.Format(o.Command)}}
	case "K", "delete":
		if c, _ := a.lookup(p.conn); c.ReadOnly {
			a.msg = "The connection is read-only"
			return nil
		}
		mg := s.mg
		a.ask(cleanCell(fmt.Sprintf("Stop the operation %s? It is a %s on %s, active for %d ms.", mdb.Text(o.ID), o.Kind, head(o.NS, 60), o.Millis)), func() tea.Cmd {
			ctx := a.ctx
			return work(func() func() tea.Cmd {
				err := mg.Kill(ctx, o.ID)
				return func() tea.Cmd {
					if err != nil {
						a.note(oneLine(err.Error()))
					} else {
						a.note("The server stops the operation")
					}
					return nil
				}
			})
		})
	}
	return nil
}
