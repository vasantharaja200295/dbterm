package ui

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"

	"dbterm/internal/db"
)

// connError is a failed connect. The screen shows only the short text. The
// details have the text of the driver.
type connError struct {
	short string
	cause error
}

func (e connError) Error() string { return e.short }
func (e connError) Unwrap() error { return e.cause }

// serverPlace is where the server of the connection should be.
func serverPlace(c db.Config) string {
	switch c.Driver {
	case "sqlite":
		return filepath.Base(c.Path)
	case "mongodb":
		a, _ := db.ParseAddress(c.URI)
		return a.Hosts
	}
	c, _ = db.ServerConfig(c)
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// shortError tells in one line why a connect failed.
func shortError(c db.Config, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	place := cleanCell(head(serverPlace(c), 60))
	text := strings.ToLower(err.Error())
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(text, p) {
				return true
			}
		}
		return false
	}
	var pg *pgconn.PgError
	var my *mysql.MySQLError
	short := ""
	switch {
	case passwordRefused(err):
		short = "Wrong user name or password"
	case errors.As(err, &pg):
		switch short = pg.Message; pg.Code {
		case "3D000":
			short = "The database " + c.Database + " does not exist"
		case "28000":
			short = "The server does not accept this user from this computer"
		}
	case errors.As(err, &my):
		if short = my.Message; my.Number == 1049 {
			short = "The database " + c.Database + " does not exist"
		}
	case c.Driver == "sqlite" && has("unable to open", "no such file", "cannot find"):
		short = "Cannot open the file " + place
	case strings.HasPrefix(text, "ssh"): // it is about a different server
	case has("no such host"):
		short = "Unknown host: " + place
	case has("actively refused", "connection refused", "no route to host", "unreachable"):
		short = "Database unreachable at " + place
	case errors.Is(err, context.DeadlineExceeded), has("did not answer", "i/o timeout", "server selection"):
		short = "Database unreachable at " + place + ": no answer"
	case has("x509", "certificate"):
		short = "The TLS certificate of the server is not valid"
	}
	if short == "" {
		short, _, _ = strings.Cut(err.Error(), "\n")
	}
	return connError{cut(cleanCell(head(strings.TrimSuffix(short, ":"), 110)), 110), err}
}

// showDetails shows the full error of the last connect.
func (a *App) showDetails(name string) {
	s := a.conns[name]
	if s == nil || s.failed == nil {
		return
	}
	text := s.failed.Error()
	if cause := errors.Unwrap(s.failed); cause != nil {
		text += "\n\n" + cause.Error()
	}
	a.dialog = &dialog{title: "Connection error", question: name, body: &textView{text: text}}
}

// toastTime is how long a toast stays. The tests change it.
var toastTime = 6 * time.Second

// toast is a short message over the screen. It goes away by itself.
type toast struct{ title, text string }

func (a *App) showToast(title, text string) tea.Cmd {
	t := &toast{title, text}
	a.toast = t
	return tea.Tick(toastTime, func(time.Time) tea.Msg {
		return thenMsg{func() tea.Cmd {
			if a.toast == t { // a newer one stays
				a.toast = nil
			}
			return nil
		}}
	})
}

const toastW = 48

// drawToast draws the toast at the top right. A click closes it.
func (a *App) drawToast(lines []string) {
	t := a.toast
	w := min(toastW, a.width-4)
	rows := []string{}
	for _, line := range wrap(t.text, w-4, 3) {
		rows = append(rows, " "+line+" ")
	}
	box := frame(t.title, w, len(rows)+2, false, rows)
	title := safe(t.title, w-9)
	box[0] = th.bad + "╭ " + bold + title + reset + th.bad + " " + strings.Repeat("─", max(w-7-widths.StringWidth(title), 0)) + " ✕ ╮" + reset
	for i := 1; i < len(box); i++ {
		box[i] = strings.ReplaceAll(box[i], th.border, th.bad)
	}
	x := a.width - w - 1
	overlay(lines, box, x, 1, w)
	a.zone(rect{x, 1, w, len(box)}, func(int, int) tea.Cmd { a.toast = nil; return nil }, nil)
}
