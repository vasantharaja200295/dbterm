package mdb

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Plan sums up the answer of explain.
type Plan struct {
	Returned, Keys, Docs, Millis int64
	Indexes                      []string // empty means that the server read the collection
	Scan, MemorySort             bool
	Tree                         []string // one line for each step, the last step first
}

// ReadPlan reads the answer of explain. The form depends on the version of the
// server, so a value that is not there stays empty.
func ReadPlan(d bson.D) Plan {
	p := Plan{}
	stats, _ := search(d, "executionStats").(bson.D)
	num := func(key string) int64 { n, _ := asFloat(Get(stats, key)); return int64(n) }
	p.Returned, p.Keys, p.Docs, p.Millis = num("nReturned"), num("totalKeysExamined"), num("totalDocsExamined"), num("executionTimeMillis")
	// The steps of a pipeline come after the query.
	if stages, ok := search(d, "stages").(bson.A); ok {
		for _, s := range slices.Backward(stages) {
			s, _ := s.(bson.D)
			if len(s) == 0 || s[0].Key == "$cursor" {
				continue
			}
			line := s[0].Key
			if n, ok := asFloat(Get(s, "nReturned")); ok {
				line += fmt.Sprintf("  returned %d", int64(n))
			}
			if n, ok := asFloat(Get(s, "executionTimeMillisEstimate")); ok {
				line += fmt.Sprintf("  %d ms", int64(n))
				p.Millis = max(p.Millis, int64(n))
			}
			if used, _ := Get(s, "usedDisk").(bool); used {
				line += "  used the disk"
			}
			p.Tree = append(p.Tree, line)
		}
	}
	// The executed steps have numbers. If the server used its other engine,
	// only the plan has names that people know.
	root, _ := Get(stats, "executionStages").(bson.D)
	plan, _ := search(d, "winningPlan").(bson.D)
	if q, ok := Get(plan, "queryPlan").(bson.D); ok {
		root = q
	} else if root == nil {
		root = plan
	}
	p.step(root, 0)
	return p
}

func (p *Plan) step(d bson.D, depth int) {
	name, _ := Get(d, "stage").(string)
	if name == "" || depth > 50 {
		return
	}
	line := strings.Repeat("  ", depth) + "└ " + name
	switch {
	case strings.HasPrefix(name, "SORT") && name != "SORT_MERGE":
		p.MemorySort = true
	case name == "COLLSCAN":
		p.Scan = true
	}
	if x, ok := Get(d, "indexName").(string); ok {
		line += "  " + x
		if !slices.Contains(p.Indexes, x) {
			p.Indexes = append(p.Indexes, x)
		}
	}
	for _, v := range []struct{ key, text string }{{"nReturned", "returned"}, {"keysExamined", "keys read"}, {"docsExamined", "documents read"}} {
		if n, ok := asFloat(Get(d, v.key)); ok {
			line += fmt.Sprintf("  %s %d", v.text, int64(n))
		}
	}
	if n, ok := asFloat(Get(d, "executionTimeMillisEstimate")); ok {
		line += fmt.Sprintf("  %d ms", int64(n))
	}
	if f, ok := Get(d, "filter").(bson.D); ok && len(f) > 0 {
		line += "  filter " + Line(f)
	}
	p.Tree = append(p.Tree, line)
	if in, ok := Get(d, "inputStage").(bson.D); ok {
		p.step(in, depth+1)
	}
	for _, key := range []string{"inputStages", "shards"} {
		list, _ := Get(d, key).(bson.A)
		for _, in := range list {
			if in, ok := in.(bson.D); ok {
				if sub, ok := Get(in, "executionStages").(bson.D); ok {
					in = sub
				}
				p.step(in, depth+1)
			}
		}
	}
}

// search finds the first value with the key at any level.
func search(v any, key string) any {
	switch v := v.(type) {
	case bson.D:
		if found := Get(v, key); found != nil {
			return found
		}
		for _, e := range v {
			if found := search(e.Value, key); found != nil {
				return found
			}
		}
	case bson.A:
		for _, e := range v {
			if found := search(e, key); found != nil {
				return found
			}
		}
	}
	return nil
}

// Load is the state of the server at one time. The counters only grow.
type Load struct {
	Ops                      map[string]int64 // insert, query, update, delete, command, getmore
	Reads, Writes            int64            // active
	QueuedReads, QueuedWrite int64
	In, Out                  int64 // bytes
	Connections              int64
	Resident, Virtual        int64 // MB
	Hot                      []Hot
	HotErr                   error
}

// Hot is the time that a collection used since the start of the server.
type Hot struct {
	NS                string
	Micros            int64
	ReadTime, WriteIn int64
}

// OpNames is the order of the counters.
var OpNames = []string{"insert", "query", "update", "delete", "command", "getmore"}

// Load reads the state of the server.
func (c *Client) Load(ctx context.Context) (Load, error) {
	l := Load{Ops: map[string]int64{}}
	d, err := c.Command(ctx, "admin", bson.D{{Key: "serverStatus", Value: 1}, {Key: "repl", Value: 0}, {Key: "metrics", Value: 0}, {Key: "locks", Value: 0}, {Key: "wiredTiger", Value: 0}, {Key: "mem", Value: 1}})
	if err != nil {
		return l, err
	}
	num := func(path ...string) int64 {
		var v any = d
		for _, p := range path {
			sub, _ := v.(bson.D)
			v = Get(sub, p)
		}
		n, _ := asFloat(v)
		return int64(n)
	}
	for _, name := range OpNames {
		l.Ops[name] = num("opcounters", name)
	}
	l.Reads, l.Writes = num("globalLock", "activeClients", "readers"), num("globalLock", "activeClients", "writers")
	l.QueuedReads, l.QueuedWrite = num("globalLock", "currentQueue", "readers"), num("globalLock", "currentQueue", "writers")
	l.In, l.Out = num("network", "bytesIn"), num("network", "bytesOut")
	l.Connections = num("connections", "current")
	l.Resident, l.Virtual = num("mem", "resident"), num("mem", "virtual")
	top, err := c.Command(ctx, "admin", bson.D{{Key: "top", Value: 1}})
	l.HotErr = err // mongos and shared clusters do not have it
	totals, _ := Get(top, "totals").(bson.D)
	for _, e := range totals {
		v, ok := e.Value.(bson.D)
		if !ok {
			continue
		}
		micros := func(key string) int64 {
			sub, _ := Get(v, key).(bson.D)
			n, _ := asFloat(Get(sub, "time"))
			return int64(n)
		}
		l.Hot = append(l.Hot, Hot{e.Key, micros("total"), micros("readLock"), micros("writeLock")})
	}
	return l, nil
}

// Op is an operation that runs now.
type Op struct {
	ID              any
	Kind, NS, State string
	Millis          int64
	Client          string
	Command         bson.D
}

// SlowOps returns the active operations of the users, the longest first.
func (c *Client) SlowOps(ctx context.Context) ([]Op, error) {
	read := func(all bool) ([]bson.D, error) {
		docs, _, err := c.Read(ctx, "admin", bson.D{{Key: "aggregate", Value: 1}, {Key: "cursor", Value: bson.D{}}, {Key: "pipeline", Value: bson.A{
			bson.D{{Key: "$currentOp", Value: bson.D{{Key: "allUsers", Value: all}}}},
			bson.D{{Key: "$match", Value: bson.D{{Key: "active", Value: true}, {Key: "op", Value: bson.D{{Key: "$ne", Value: "none"}}},
				{Key: "command.pipeline.$currentOp", Value: bson.D{{Key: "$exists", Value: false}}}, {Key: "command.hello", Value: bson.D{{Key: "$exists", Value: false}}}}}},
			bson.D{{Key: "$sort", Value: bson.D{{Key: "microsecs_running", Value: -1}}}}, bson.D{{Key: "$limit", Value: 50}}}}}, 50)
		return docs, err
	}
	docs, err := read(true)
	if err != nil { // the user can see only the own operations
		docs, err = read(false)
	}
	if err != nil {
		return nil, err
	}
	var out []Op
	for _, d := range docs {
		micros, _ := asFloat(Get(d, "microsecs_running"))
		o := Op{ID: Get(d, "opid"), Millis: int64(micros) / 1000}
		o.Kind, _ = Get(d, "op").(string)
		o.NS, _ = Get(d, "ns").(string)
		o.Client, _ = Get(d, "client").(string)
		o.Command, _ = Get(d, "command").(bson.D)
		if wait, _ := Get(d, "waitingForLock").(bool); wait {
			o.State = "waits for a lock"
		}
		out = append(out, o)
	}
	return out, nil
}

// Kill stops an operation.
func (c *Client) Kill(ctx context.Context, id any) error {
	_, err := c.Command(ctx, "admin", bson.D{{Key: "killOp", Value: 1}, {Key: "op", Value: id}})
	return err
}
