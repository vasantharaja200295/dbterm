package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	// cancelRepeat is the time between two cancel requests.
	cancelRepeat = 200 * time.Millisecond
	// pingGrace is the time that a ping has to end after a cancel. A cancel of
	// the ping costs the session, also on a network that works.
	pingGrace = 500 * time.Millisecond
	// askLimit is the time for the question if a function writes.
	askLimit = 2 * time.Second
	// maxConns has space for the session and for a few schema reads.
	maxConns = 4
)

// connectLimit is the time that a server has to accept a connection, or to
// answer a ping. The tests change it.
var connectLimit = 10 * time.Second

// cancelLimit is the time that a server has to stop a statement. The tests
// change it.
var cancelLimit = 5 * time.Second

// lostError is an ErrSessionLost with the text for the user. cause is the
// cancel that cost the session, or nil.
type lostError struct {
	text  string
	cause error
}

func (e lostError) Error() string        { return e.text }
func (e lostError) Is(target error) bool { return target == ErrSessionLost }
func (e lostError) Unwrap() error        { return e.cause }

// withDefaults fills in the empty settings of a server.
func withDefaults(c Config) Config {
	if c.Host == "" {
		c.Host = "localhost"
	}
	if c.Port == 0 {
		c.Port = map[string]int{"postgres": 5432, "mysql": 3306}[c.Driver]
	}
	if c.TLS == "" {
		c.TLS = "prefer"
	}
	return c
}

// ServerConfig checks the settings of a server and fills in the defaults.
func ServerConfig(c Config) (Config, error) {
	c = withDefaults(c)
	if c.Database == "" {
		return c, errors.New("Set a database name for this connection")
	}
	if c.User == "" {
		return c, errors.New("Set a user name for this connection")
	}
	if c.Port < 1 || c.Port > math.MaxUint16 {
		return c, fmt.Errorf("The port %d is not valid", c.Port)
	}
	// Such a host is often a full address with a password. It must not go into
	// a file or a message.
	if strings.Contains(c.Host, "://") || strings.Contains(c.Host, "@") {
		return c, errors.New("The host is not valid. Give only the name or the address of the host")
	}
	switch c.TLS {
	case "disable", "prefer", "require":
	default:
		return c, fmt.Errorf("Unknown tls value %q. Use disable, prefer or require", c.TLS)
	}
	return c, nil
}

// connector limits the time of a connect. setup prepares each new connection.
type connector struct {
	driver.Connector
	setup func(ctx context.Context, dc driver.Conn) (driver.Conn, error)
}

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	limited, cancel := context.WithTimeout(ctx, connectLimit)
	defer cancel()
	dc, err := c.Connector.Connect(limited)
	if err == nil {
		var ready driver.Conn
		if ready, err = c.setup(limited, dc); err == nil {
			return ready, nil
		}
		dc.Close()
	}
	if ctx.Err() == nil && limited.Err() != nil {
		return nil, fmt.Errorf("The server did not answer in %v: %w", connectLimit, context.DeadlineExceeded)
	}
	return nil, err
}

func openServer(c connector) *sql.DB {
	pool := sql.OpenDB(c)
	pool.SetMaxOpenConns(maxConns)
	return pool
}

// serverLost tells if the session does not answer in time, or before the end
// of ctx.
func serverLost(ctx context.Context, conn *sql.Conn) bool {
	ping, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectLimit)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(pingGrace, cancel) })
	defer stop()
	return conn.PingContext(ping) != nil
}

// askWrites runs a query that tells if one of the functions writes. It returns
// true if there is no answer in time.
//
// ponytail: the question does not find code that writes behind a view, an
// operator, a cast, a loadable function, or a function that is not volatile.
// The cancel after the row limit then undoes these writes. Read the full
// result, or resolve the calls of the statement, if this matters.
func askWrites(ctx context.Context, pool *sql.DB, query string, args ...any) bool {
	ctx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	var writes bool
	err := pool.QueryRowContext(ctx, query, args...).Scan(&writes)
	return err != nil || writes
}

// discard closes the connection. It does not go back to the pool.
func discard(conn *sql.Conn) {
	conn.Raw(func(any) error { return driver.ErrBadConn })
	conn.Close()
}

// serverCancel is dialect.cancel for a server. send asks the server to stop
// the statement, and returns after the server did so. The session stays open.
// If send fails, or the statement does not stop, the session is lost: the
// request can still come, and stop a later statement.
func serverCancel(ctx context.Context, send func(context.Context) error) (context.Context, context.CancelFunc, func() bool) {
	if ctx.Err() != nil { // the driver sends nothing
		return ctx, func() {}, func() bool { return false }
	}
	// The end of the context of a query closes the session in both drivers.
	query, kill := context.WithCancel(context.WithoutCancel(ctx))
	wanted, stop := context.WithCancel(ctx)
	ended, sent := make(chan struct{}), make(chan struct{})
	failed := false
	unregister := context.AfterFunc(wanted, func() {
		defer close(sent)
		limit, cancel := context.WithTimeout(context.Background(), cancelLimit)
		defer cancel()
		for {
			select {
			case <-ended:
				return
			default:
			}
			if send(limit) != nil || limit.Err() != nil {
				failed = true
				kill()
				return
			}
			// The server ignores a request that comes before the statement,
			// so send it again.
			select {
			case <-ended:
				return
			case <-time.After(cancelRepeat):
			}
		}
	})
	return query, stop, func() bool {
		close(ended)
		// A late request must not reach the next statement.
		if !unregister() {
			<-sent
		}
		stop()
		kill()
		return failed
	}
}
