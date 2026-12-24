// Package mdb owns the MongoDB connections, the shell and all commands for them.
package mdb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dbterm/internal/db"
)

// connectLimit is the time that a server has to answer.
const connectLimit = 10 * time.Second

// ErrReadOnly tells that the connection does not permit a write.
var ErrReadOnly = errors.New("The connection is read-only")

// Client is an open connection.
type Client struct {
	cl       *mongo.Client
	tunnel   *tunnel
	readOnly bool
	reads    *readpref.ReadPref
	writes   *writeconcern.WriteConcern
	home     string // the database of the address, or "test"
	named    bool   // the address has a database
	life     context.Context
	end      context.CancelFunc

	shell shell
	place atomic.Pointer[string] // see Place
}

// options builds the settings of the driver from the settings of the user.
func (c *Client) options(cfg db.Config, password string) (*options.ClientOptions, error) {
	a, err := db.ParseAddress(cfg.URI)
	if err != nil {
		return nil, err
	}
	if s := a.Secret(); s != "" {
		return nil, fmt.Errorf("The address has the secret option %s. The app cannot keep it", s)
	}
	if a.DB != "" {
		c.home, c.named = a.DB, true
	}
	// mongosh does the same. Without it, the driver uses the names that the
	// members of a replica set give each other, for example in Docker.
	if !a.SRV && !strings.Contains(a.Hosts, ",") && a.Get("replicaSet") == "" && a.Get("directConnection") == "" && a.Get("loadBalanced") == "" {
		a.Set("directConnection", "true")
	}
	o := options.Client().ApplyURI(a.Full(cfg.User, password)).SetAppName("dbterm")
	if a.Get("serverSelectionTimeoutMS") == "" {
		o.SetServerSelectionTimeout(connectLimit)
	}
	if a.Get("connectTimeoutMS") == "" {
		o.SetConnectTimeout(connectLimit)
	}
	var dial contextDialer = &net.Dialer{Timeout: connectLimit}
	if cfg.Proxy != "" {
		if dial, err = proxyDialer(cfg.Proxy); err != nil {
			return nil, err
		}
		o.SetDialer(dial)
	}
	if cfg.SSH != "" {
		if c.tunnel, err = newTunnel(cfg.SSH, cfg.SSHKey, dial); err != nil {
			return nil, err
		}
		o.SetDialer(c.tunnel)
	}
	return o, o.Validate()
}

// Open connects to the server and asks for an answer.
func Open(ctx context.Context, cfg db.Config, password string) (*Client, error) {
	c := &Client{readOnly: cfg.ReadOnly, home: "test"}
	hide := func(err error) error {
		if password == "" || err == nil || !strings.Contains(err.Error(), password) {
			return err
		}
		return errors.New(strings.ReplaceAll(err.Error(), password, "…"))
	}
	o, err := c.options(cfg, password)
	if err != nil {
		return nil, hide(err)
	}
	c.reads, c.writes = o.ReadPreference, o.WriteConcern
	if c.cl, err = mongo.Connect(o); err != nil {
		return nil, hide(err)
	}
	c.life, c.end = context.WithCancel(context.Background())
	if _, err = c.Command(ctx, "admin", bson.D{{Key: "ping", Value: 1}}); err != nil {
		c.Close()
		return nil, hide(selection(err))
	}
	return c, nil
}

// selection makes the long error of an unreachable server short.
func selection(err error) error {
	if !strings.Contains(err.Error(), "server selection") {
		return err
	}
	_, cause, found := strings.Cut(err.Error(), "Last error: ")
	if !found {
		return err
	}
	cause = strings.TrimRight(cause, " },]")
	return connectError{"The server did not answer.\n" + cause, err}
}

type connectError struct {
	text  string
	cause error
}

func (e connectError) Error() string { return e.text }
func (e connectError) Unwrap() error { return e.cause }

// PasswordRefused tells if the server did not accept the login.
func PasswordRefused(err error) bool {
	var ce mongo.CommandError
	if errors.As(err, &ce) && (ce.Code == 18 || ce.Code == 8000) {
		return true
	}
	return err != nil && (strings.Contains(err.Error(), "AuthenticationFailed") || strings.Contains(err.Error(), "bad auth"))
}

// Close stops all work and closes the connections.
func (c *Client) Close() error {
	c.end()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := c.cl.Disconnect(ctx)
	if c.tunnel != nil {
		c.tunnel.Close()
	}
	return err
}

// Home is the database of the address, or "test".
func (c *Client) Home() string { return c.home }

// ReadOnly tells if the client refuses all writes.
func (c *Client) ReadOnly() bool { return c.readOnly }

func (c *Client) join(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.life, cancel)
	return ctx, func() { stop(); cancel() }
}

// readCommands only read. All other commands need a connection that can write.
var readCommands = func() map[string]bool {
	out := map[string]bool{}
	for _, name := range strings.Fields(`aggregate buildInfo collStats connectionStatus connPoolStats count currentOp dataSize
		dbHash dbStats distinct explain features find getCmdLineOpts getDefaultRWConcern getLog getMore getParameter hello
		hostInfo isMaster isdbgrid killCursors listCollections listCommands listDatabases listIndexes listSearchIndexes listShards
		lockInfo ping replSetGetConfig replSetGetStatus rolesInfo serverStatus shardingState top usersInfo whatsmyuri`) {
		out[strings.ToLower(name)] = true
	}
	return out
}()

// Writes tells if a pipeline has a stage that writes, at any level.
func Writes(pipeline any) bool {
	stages, ok := pipeline.(bson.A)
	if !ok {
		return false
	}
	return slices.ContainsFunc(stages, func(s any) bool {
		d, _ := s.(bson.D)
		return has(d, "$out") || has(d, "$merge")
	})
}

// only tells if the command does nothing except a read.
func only(cmd bson.D) bool {
	if len(cmd) == 0 {
		return false
	}
	name := strings.ToLower(cmd[0].Key)
	switch name {
	case "aggregate":
		return !Writes(Get(cmd, "pipeline"))
	case "explain":
		inner, _ := cmd[0].Value.(bson.D)
		return only(inner)
	case "profile":
		level, ok := asFloat(cmd[0].Value)
		return ok && level == -1 && len(cmd) == 1
	case "validate":
		return len(cmd) == 1
	}
	return readCommands[name]
}

// check is the one place that refuses writes.
func (c *Client) check(cmd bson.D) error {
	if c.readOnly && !only(cmd) {
		return ErrReadOnly
	}
	return nil
}

// Command runs one command.
func (c *Client) Command(ctx context.Context, database string, cmd bson.D) (bson.D, error) {
	if err := c.check(cmd); err != nil {
		return nil, err
	}
	ctx, done := c.join(ctx)
	defer done()
	o := options.RunCmd()
	if only(cmd) && c.reads != nil {
		o.SetReadPreference(c.reads)
	}
	var out bson.D
	err := c.cl.Database(database).RunCommand(ctx, c.concern(cmd), o).Decode(&out)
	var many mongo.WriteException
	if errors.As(err, &many) {
		err = newWriteError(many)
	}
	if concern, ok := Get(out, "writeConcernError").(bson.D); ok && err == nil {
		err = fmt.Errorf("The write is done, but not confirmed: %v", Get(concern, "errmsg"))
	}
	return out, err
}

// writeError has the errors of single writes. The other writes of the command
// can be done.
type writeError struct {
	text  string
	items []int // the places of the writes that failed
}

func (e writeError) Error() string { return e.text }

func newWriteError(all mongo.WriteException) error {
	if len(all.WriteErrors) == 0 {
		return fmt.Errorf("The write is done, but not confirmed: %w", all)
	}
	first := all.WriteErrors[0]
	e := writeError{text: first.Message}
	for _, w := range all.WriteErrors {
		e.items = append(e.items, w.Index)
	}
	var info bson.D
	if bson.Unmarshal(first.Details, &info) == nil && len(info) > 0 {
		e.text += "\n" + Format(info)
	}
	if n := len(e.items); n > 1 {
		e.text += fmt.Sprintf("\n%d more writes have an error", n-1)
	}
	return e
}

// concern adds the write concern of the address. The driver does this only for
// its own functions.
func (c *Client) concern(cmd bson.D) bson.D {
	if c.writes == nil || only(cmd) || has(cmd, "writeConcern") {
		return cmd
	}
	switch strings.ToLower(cmd[0].Key) {
	case "insert", "update", "delete", "findandmodify", "create", "createindexes", "drop", "dropdatabase", "dropindexes", "renamecollection":
		w := bson.D{}
		if c.writes.W != nil {
			w = append(w, bson.E{Key: "w", Value: c.writes.W})
		}
		if c.writes.Journal != nil {
			w = append(w, bson.E{Key: "j", Value: *c.writes.Journal})
		}
		if len(w) > 0 {
			return append(slices.Clip(cmd), bson.E{Key: "writeConcern", Value: w})
		}
	}
	return cmd
}

// cursor starts a command that gives a cursor.
func (c *Client) cursor(ctx context.Context, database string, cmd bson.D) (*mongo.Cursor, error) {
	if err := c.check(cmd); err != nil {
		return nil, err
	}
	o := options.RunCmd()
	if only(cmd) && c.reads != nil {
		o.SetReadPreference(c.reads)
	}
	return c.cl.Database(database).RunCommandCursor(ctx, cmd, o)
}

// Read runs a command that gives a cursor, and reads limit documents at most.
// 0 means all. more tells that there are more documents.
func (c *Client) Read(ctx context.Context, database string, cmd bson.D, limit int) (docs []bson.D, more bool, err error) {
	docs = []bson.D{}
	err = c.Each(ctx, database, cmd, func(d bson.D) bool {
		if more = limit > 0 && len(docs) == limit; more {
			return false
		}
		docs = append(docs, d)
		return true
	})
	return docs, more, err
}

// readBytes is the size of the documents that the app keeps from one answer.
const readBytes = 64 << 20

// ReadSome is Read, but it also stops at readBytes.
func (c *Client) ReadSome(ctx context.Context, database string, cmd bson.D, limit int) (docs []bson.D, more bool, err error) {
	docs = []bson.D{}
	size := 0
	err = c.each(ctx, database, cmd, func(raw bson.Raw, d bson.D) bool {
		if size += len(raw); limit > 0 && len(docs) == limit || size > readBytes && len(docs) > 0 {
			more = true
			return false
		}
		docs = append(docs, d)
		return true
	})
	return docs, more, err
}

// Each calls f for each document, until f returns false.
func (c *Client) Each(ctx context.Context, database string, cmd bson.D, f func(bson.D) bool) error {
	return c.each(ctx, database, cmd, func(_ bson.Raw, d bson.D) bool { return f(d) })
}

func (c *Client) each(ctx context.Context, database string, cmd bson.D, f func(bson.Raw, bson.D) bool) error {
	ctx, done := c.join(ctx)
	defer done()
	cur, err := c.cursor(ctx, database, cmd)
	if err != nil {
		return err
	}
	defer cur.Close(context.WithoutCancel(ctx))
	for cur.Next(ctx) {
		var d bson.D
		if err := cur.Decode(&d); err != nil {
			return err
		}
		if !f(cur.Current, d) {
			return nil
		}
	}
	return cur.Err()
}

// Database is one database of the server.
type Database struct {
	Name string
	Size int64
}

// Databases returns all databases that the user can see.
func (c *Client) Databases(ctx context.Context) ([]Database, error) {
	out, err := c.Command(ctx, "admin", bson.D{{Key: "listDatabases", Value: 1}, {Key: "authorizedDatabases", Value: true}})
	if err != nil {
		if c.named { // the user has only this one
			return []Database{{Name: c.home}}, nil
		}
		return nil, err
	}
	var all []Database
	list, _ := Get(out, "databases").(bson.A)
	for _, d := range list {
		d, _ := d.(bson.D)
		name, _ := Get(d, "name").(string)
		size, _ := asFloat(Get(d, "sizeOnDisk"))
		all = append(all, Database{name, int64(size)})
	}
	if c.named && !slices.ContainsFunc(all, func(d Database) bool { return d.Name == c.home }) {
		all = append(all, Database{Name: c.home})
	}
	slices.SortFunc(all, func(a, b Database) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

// System tells if the database belongs to the server.
func System(database string) bool {
	return database == "admin" || database == "config" || database == "local"
}

// Collection is a collection or a view.
type Collection struct {
	Name, Type string // the type is collection, view or timeseries
	Options    bson.D
}

// Collections returns the collections of a database, in order.
func (c *Client) Collections(ctx context.Context, database string) ([]Collection, error) {
	docs, _, err := c.Read(ctx, database, bson.D{{Key: "listCollections", Value: 1}, {Key: "authorizedCollections", Value: true}, {Key: "nameOnly", Value: false}}, 0)
	if err != nil { // a user with few rights can read only the names
		docs, _, err = c.Read(ctx, database, bson.D{{Key: "listCollections", Value: 1}, {Key: "authorizedCollections", Value: true}, {Key: "nameOnly", Value: true}}, 0)
	}
	if err != nil {
		return nil, err
	}
	var all []Collection
	for _, d := range docs {
		name, _ := Get(d, "name").(string)
		kind, _ := Get(d, "type").(string)
		o, _ := Get(d, "options").(bson.D)
		if strings.HasPrefix(name, "system.") && !System(database) {
			continue
		}
		all = append(all, Collection{name, kind, o})
	}
	slices.SortFunc(all, func(a, b Collection) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

const (
	countLimit   = 3 * time.Second
	countAtMost  = 300
	countWorkers = 6
)

// Tables returns the collections of all databases for the tree. The databases
// of the server come only if the address names one of them.
func (c *Client) Tables(ctx context.Context) ([]db.Table, error) {
	dbs, err := c.Databases(ctx)
	if err != nil {
		return nil, err
	}
	var all []db.Table
	for _, d := range dbs {
		if System(d.Name) && d.Name != c.home {
			continue
		}
		list, err := c.Collections(ctx, d.Name)
		if err != nil {
			if d.Name == c.home || len(dbs) == 1 {
				return nil, err
			}
			continue
		}
		for _, l := range list {
			all = append(all, db.Table{Schema: d.Name, Name: l.Name, View: l.Type == "view", Kind: l.Type, Rows: -1})
		}
	}
	if len(all) <= countAtMost {
		ctx, cancel := context.WithTimeout(ctx, countLimit)
		defer cancel()
		var wg sync.WaitGroup
		slots := make(chan struct{}, countWorkers)
		for i := range all {
			t := &all[i]
			if t.View || t.Kind == "timeseries" { // a count reads all documents
				continue
			}
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				if n, err := c.Estimate(ctx, t.Schema, t.Name); err == nil {
					t.Rows = n
				}
			})
		}
		wg.Wait()
	}
	return all, nil
}

// Estimate returns the number of documents from the metadata.
func (c *Client) Estimate(ctx context.Context, database, coll string) (int64, error) {
	return c.estimate(ctx, database, coll, 0)
}

func (c *Client) estimate(ctx context.Context, database, coll string, maxTime int64) (int64, error) {
	cmd := bson.D{{Key: "count", Value: coll}}
	if maxTime > 0 { // a view counts all its documents
		cmd = append(cmd, bson.E{Key: "maxTimeMS", Value: maxTime})
	}
	out, err := c.Command(ctx, database, cmd)
	n, _ := asFloat(Get(out, "n"))
	return int64(n), err
}

// Table returns the fields of a sample and the indexes, for the tree and for
// the names in the editor.
func (c *Client) Table(ctx context.Context, database, name string) (db.Table, error) {
	t := db.Table{Schema: database, Name: name, Kind: "collection", Rows: -1}
	list, err := c.Collections(ctx, database)
	if err != nil {
		return t, err
	}
	i := slices.IndexFunc(list, func(l Collection) bool { return l.Name == name })
	if i < 0 {
		return t, fmt.Errorf("The collection %s does not exist", name)
	}
	t.Kind, t.View = list[i].Type, list[i].Type == "view"
	docs, err := c.Sample(ctx, database, name, bson.D{}, 200)
	if err != nil {
		return t, err
	}
	for _, f := range Analyze(docs).Fields {
		t.Columns = append(t.Columns, columns(f)...)
	}
	if !t.View && t.Kind != "timeseries" {
		indexes, err := c.Indexes(ctx, database, name)
		if err != nil {
			return t, err
		}
		for _, x := range indexes {
			keys := make([]string, len(x.Keys))
			for i, k := range x.Keys {
				keys[i] = k.Key + ": " + Line(k.Value)
			}
			t.Indexes = append(t.Indexes, db.Index{Name: x.Name, Columns: keys, Unique: x.Unique})
		}
	}
	return t, nil
}

// columns returns the field and the fields in it, with their full names.
func columns(f *Field) []db.Column {
	c := db.Column{Name: f.Path, Type: f.TypeText(), Nullable: f.Count < f.Of}
	if f.Path == "_id" {
		c.PK = 1
	}
	out := []db.Column{c}
	for _, sub := range f.Fields {
		out = append(out, columns(sub)...)
	}
	return out
}
