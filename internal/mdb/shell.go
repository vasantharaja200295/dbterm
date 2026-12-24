package mdb

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

//go:embed prelude.js
var preludeText string

var prelude = goja.MustCompile("shell", preludeText, false)

// typeNames are the types of the shell that JavaScript does not have.
var typeNames = strings.Fields(`ObjectId Long NumberLong Int32 NumberInt Double Decimal128 NumberDecimal UUID BinData HexData
	Binary Timestamp MinKey MaxKey BSONRegExp BSONSymbol Code DBPointer DBRef`)

// shell is the JavaScript engine of a connection. Its variables stay until the
// connection closes.
type shell struct {
	mu    sync.Mutex // one run at a time
	vm    *goja.Runtime
	inner *goja.Object // the functions between Go and the prelude
	value *goja.Symbol // the property with the Go value of a type
	proto map[string]*goja.Object
	ctx   context.Context // of the active run
	out   strings.Builder // the printed text
}

// maxPrint is the size of the printed text of one statement.
const maxPrint = 1 << 20

// ErrBusy tells that the shell runs a different text.
var ErrBusy = errors.New("The shell is busy")

func (c *Client) startShell() {
	s := &c.shell
	s.vm = goja.New()
	s.value = goja.NewSymbol("value")
	s.proto = map[string]*goja.Object{}
	s.vm.SetMaxCallStackSize(2000)
	s.inner = s.vm.NewObject()
	for _, name := range typeNames {
		s.defineType(name)
	}
	set := func(name string, f func(goja.FunctionCall) goja.Value) { s.inner.Set(name, f) }
	set("run", func(call goja.FunctionCall) goja.Value {
		out, err := c.Command(s.ctx, call.Argument(0).String(), s.doc(call.Argument(1)))
		s.check(err)
		return s.js(out)
	})
	set("open", func(call goja.FunctionCall) goja.Value {
		cur, err := c.cursor(s.ctx, call.Argument(0).String(), s.doc(call.Argument(1)))
		s.check(err)
		return s.cursor(cur)
	})
	set("batch", func(call goja.FunctionCall) goja.Value { return c.insertDocs(call) })
	set("print", func(call goja.FunctionCall) goja.Value {
		if s.out.Len() < maxPrint {
			text := call.Argument(0).String()
			if s.out.Len()+len(text) > maxPrint {
				text = strings.ToValidUTF8(text[:maxPrint-s.out.Len()], "") + "\n… The text is too long."
			}
			s.out.WriteString(text + "\n")
		}
		return goja.Undefined()
	})
	set("format", func(call goja.FunctionCall) goja.Value { return s.vm.ToValue(s.text(call.Argument(0))) })
	set("text", func(call goja.FunctionCall) goja.Value { return s.vm.ToValue(Text(s.bson(call.Argument(0), 0))) })
	set("isType", func(call goja.FunctionCall) goja.Value {
		_, ok := s.wrapped(call.Argument(0))
		return s.vm.ToValue(ok)
	})
	set("ejson", func(call goja.FunctionCall) goja.Value {
		text := JSON(bson.D{{Key: "v", Value: s.bson(call.Argument(0), 0)}}, call.Argument(1).ToBoolean(), false)
		text = strings.TrimSuffix(strings.TrimPrefix(text, `{"v":`), "}")
		if call.Argument(2).ToBoolean() {
			var pretty strings.Builder
			if v, err := s.vm.RunString("(t) => JSON.stringify(JSON.parse(t), null, 2)"); err == nil {
				f, _ := goja.AssertFunction(v)
				if v, err := f(goja.Undefined(), s.vm.ToValue(text)); err == nil {
					pretty.WriteString(v.String())
					text = pretty.String()
				}
			}
		}
		return s.vm.ToValue(text)
	})
	set("parse", func(call goja.FunctionCall) goja.Value {
		v, err := Parse(call.Argument(0).String())
		s.check(err)
		return s.js(v)
	})
	s.vm.Set("ISODate", func(call goja.FunctionCall) goja.Value {
		var args []any
		for _, a := range call.Arguments {
			args = append(args, s.bson(a, 0))
		}
		v, err := Make("ISODate", args)
		s.check(err)
		return s.js(v)
	})
	s.vm.Set("sleep", func(call goja.FunctionCall) goja.Value {
		select {
		case <-time.After(time.Duration(call.Argument(0).ToInteger()) * time.Millisecond):
		case <-s.ctx.Done():
			s.check(s.ctx.Err())
		}
		return goja.Undefined()
	})
	s.vm.Set("$", s.inner)
	if _, err := s.vm.RunProgram(prelude); err != nil {
		panic(err) // the tests run it
	}
	s.vm.GlobalObject().Delete("$")
	s.call("use", s.vm.ToValue(c.home))
}

// call runs a function of the prelude.
func (s *shell) call(name string, args ...goja.Value) (goja.Value, error) {
	f, _ := goja.AssertFunction(s.inner.Get(name))
	return f(goja.Undefined(), args...)
}

// check throws a Go error in JavaScript.
func (s *shell) check(err error) {
	if err != nil {
		panic(s.vm.NewGoError(err))
	}
}

// defineType makes a constructor that works with and without "new".
func (s *shell) defineType(name string) {
	proto := s.vm.NewObject()
	s.proto[name] = proto
	make := func(call goja.ConstructorCall) *goja.Object {
		var args []any
		for i, a := range call.Arguments {
			if f, ok := goja.AssertFunction(a); ok && f != nil && name == "Code" && i == 0 {
				args = append(args, a.String())
				continue
			}
			args = append(args, s.bson(a, 0))
		}
		v, err := Make(name, args)
		s.check(err)
		if f, ok := v.(float64); ok { // a number of JavaScript has no type
			return s.wrap("Double", f).ToObject(s.vm)
		}
		return s.js(v).ToObject(s.vm)
	}
	s.vm.Set(name, make)
	f := s.vm.Get(name).ToObject(s.vm)
	f.Set("prototype", proto)
	proto.DefineDataProperty("constructor", f, goja.FLAG_TRUE, goja.FLAG_TRUE, goja.FLAG_FALSE)
	method := func(name string, f func(v any, call goja.FunctionCall) any) {
		proto.DefineDataProperty(name, s.vm.ToValue(func(call goja.FunctionCall) goja.Value {
			v, _ := s.wrapped(call.This)
			return s.vm.ToValue(f(v, call))
		}), goja.FLAG_TRUE, goja.FLAG_TRUE, goja.FLAG_FALSE)
	}
	method("toString", func(v any, _ goja.FunctionCall) any { return Text(v) })
	method("toJSON", func(v any, _ goja.FunctionCall) any { return Text(v) })
	method("valueOf", func(v any, call goja.FunctionCall) any {
		if n, ok := asFloat(v); ok {
			return n
		}
		return Text(v)
	})
	method("equals", func(v any, call goja.FunctionCall) any {
		other, ok := s.wrapped(call.Argument(0))
		return ok && scalar(v) == scalar(other) || !ok && Text(v) == call.Argument(0).String()
	})
	method("toNumber", func(v any, _ goja.FunctionCall) any { n, _ := asFloat(v); return n })
	method("toHexString", func(v any, _ goja.FunctionCall) any { return Text(v) })
	proto.DefineDataProperty("getTimestamp", s.vm.ToValue(func(call goja.FunctionCall) goja.Value {
		if v, _ := s.wrapped(call.This); v != nil {
			if id, ok := v.(bson.ObjectID); ok {
				return s.js(bson.NewDateTimeFromTime(id.Timestamp()))
			}
		}
		return goja.Undefined()
	}), goja.FLAG_TRUE, goja.FLAG_TRUE, goja.FLAG_FALSE)
}

// wrapped returns the Go value of a type of the shell.
func (s *shell) wrapped(v goja.Value) (any, bool) {
	o, ok := v.(*goja.Object)
	if !ok {
		return nil, false
	}
	if _, isProxy := o.Export().(goja.Proxy); isProxy {
		return nil, false
	}
	in := o.GetSymbol(s.value)
	if in == nil || goja.IsUndefined(in) {
		return nil, false
	}
	h, ok := in.Export().(holder)
	return h.v, ok
}

// holder keeps goja from changing the value.
type holder struct{ v any }

// js changes a value of the server to a value of JavaScript.
func (s *shell) js(v any) goja.Value {
	name := ""
	switch v := v.(type) {
	case nil, bson.Null:
		return goja.Null()
	case bson.Undefined:
		return goja.Undefined()
	case bool, string, int32, float64:
		return s.vm.ToValue(v)
	case bson.D:
		o := s.vm.NewObject()
		for _, e := range v {
			o.Set(e.Key, s.js(e.Value))
		}
		return o
	case bson.A:
		items := make([]any, len(v))
		for i, e := range v {
			items[i] = s.js(e)
		}
		return s.vm.NewArray(items...)
	case bson.DateTime:
		d, err := s.vm.New(s.vm.Get("Date"), s.vm.ToValue(int64(v)))
		s.check(err)
		return d
	case bson.Regex:
		if r, err := s.vm.New(s.vm.Get("RegExp"), s.vm.ToValue(v.Pattern), s.vm.ToValue(strings.Trim(v.Options, "x"))); err == nil && !strings.Contains(v.Options, "x") {
			return r
		}
		name = "BSONRegExp"
	case int64:
		name = "Long"
	case bson.ObjectID:
		name = "ObjectId"
	case bson.Decimal128:
		name = "Decimal128"
	case bson.Binary:
		name = "Binary"
	case bson.Timestamp:
		name = "Timestamp"
	case bson.MinKey:
		name = "MinKey"
	case bson.MaxKey:
		name = "MaxKey"
	case bson.Symbol:
		name = "BSONSymbol"
	case bson.JavaScript, bson.CodeWithScope:
		name = "Code"
	case bson.DBPointer:
		name = "DBPointer"
	}
	return s.wrap(name, v)
}

func (s *shell) wrap(name string, v any) goja.Value {
	o := s.vm.CreateObject(s.proto[name])
	o.DefineDataPropertySymbol(s.value, s.vm.ToValue(holder{v}), goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_FALSE)
	return o
}

// bson changes a value of JavaScript to a value for the server.
func (s *shell) bson(v goja.Value, depth int) any {
	if depth > maxDepth {
		panic(s.vm.NewTypeError("The value has too many levels, or it contains itself"))
	}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil
	}
	o, ok := v.(*goja.Object)
	if !ok {
		switch n := v.Export().(type) {
		case int64:
			return Whole(float64(n))
		case float64:
			return Whole(n)
		case bool:
			return n
		case string:
			return n
		case *big.Int:
			if n.IsInt64() {
				return n.Int64()
			}
		}
		panic(s.vm.NewTypeError("MongoDB cannot keep the value " + v.String()))
	}
	if in, ok := s.wrapped(o); ok {
		return in
	}
	switch o.ClassName() {
	case "Date":
		t := o.ToNumber().ToFloat()
		if math.IsNaN(t) {
			panic(s.vm.NewTypeError("The date is not valid"))
		}
		return bson.DateTime(int64(t))
	case "RegExp":
		r, err := Regex(o.Get("source").String(), o.Get("flags").String())
		s.check(err)
		return r
	case "Function":
		return bson.JavaScript(o.String())
	case "Array":
		n := int(o.Get("length").ToInteger())
		out := make(bson.A, 0, min(n, 1<<16))
		for i := range n {
			out = append(out, s.bson(o.GetIdx(int64(i)), depth+1))
		}
		return out
	case "String", "Number", "Boolean":
		if f, ok := goja.AssertFunction(o.Get("valueOf")); ok {
			if v, err := f(o); err == nil {
				return s.bson(v, depth+1)
			}
		}
	}
	out := bson.D{}
	for _, k := range o.Keys() {
		out = append(out, bson.E{Key: k, Value: s.bson(o.Get(k), depth+1)})
	}
	return out
}

func (s *shell) doc(v goja.Value) bson.D {
	d, ok := s.bson(v, 0).(bson.D)
	if !ok || len(d) == 0 {
		panic(s.vm.NewTypeError("A command must be a document"))
	}
	return d
}

// text is the value as the shell prints it.
func (s *shell) text(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) {
		return "undefined"
	}
	if o, ok := v.(*goja.Object); ok {
		if named, err := s.call("isName", o); err == nil && named.ToBoolean() {
			return o.String()
		}
		if o.ClassName() == "Error" {
			return o.String()
		}
		if f, ok := goja.AssertFunction(o); ok && f != nil {
			return o.String()
		}
	}
	if n, ok := v.Export().(*big.Int); ok {
		return n.String()
	}
	return plain(s.bson(v, 0))
}

// plain is Format, but a double such as 5e9 has no type name.
func plain(v any) string {
	if f, ok := v.(float64); ok {
		return Text(f)
	}
	return Format(v)
}

// cursor gives a cursor of the server to JavaScript.
func (s *shell) cursor(cur *mongo.Cursor) *goja.Object {
	c := &shellCursor{cur: cur}
	o := s.vm.NewObject()
	o.DefineDataPropertySymbol(s.value, s.vm.ToValue(holder{c}), goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_FALSE)
	o.Set("hasNext", func(goja.FunctionCall) goja.Value {
		ok, err := c.peek(s.ctx)
		s.check(err)
		return s.vm.ToValue(ok)
	})
	o.Set("next", func(goja.FunctionCall) goja.Value {
		if ok, err := c.peek(s.ctx); !ok {
			s.check(err)
			return goja.Null()
		}
		d := c.doc
		c.doc = nil
		return s.js(d)
	})
	o.Set("close", func(goja.FunctionCall) goja.Value { c.close(); return goja.Undefined() })
	return o
}

type shellCursor struct {
	cur *mongo.Cursor
	doc bson.D
	end bool
}

// peek reads the next document if there is none in store.
func (c *shellCursor) peek(ctx context.Context) (bool, error) {
	if c.doc != nil || c.end {
		return c.doc != nil, nil
	}
	if !c.cur.Next(ctx) {
		c.end = true
		err := c.cur.Err()
		c.close()
		return false, err
	}
	c.doc = bson.D{}
	return true, c.cur.Decode(&c.doc)
}

func (c *shellCursor) close() {
	c.end = true
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c.cur.Close(ctx)
}

// insertDocs handles $.batch: it inserts the documents, and returns their ids.
func (c *Client) insertDocs(call goja.FunctionCall) goja.Value {
	s := &c.shell
	database, cmd := call.Argument(0).String(), s.doc(call.Argument(1))
	list := s.bson(call.Argument(3), 0).(bson.A)
	ids := s.vm.NewObject()
	docs := make([]bson.D, len(list))
	for i, d := range list {
		doc, ok := d.(bson.D)
		if !ok {
			panic(s.vm.NewTypeError(fmt.Sprintf("Item %d is not a document", i)))
		}
		if !has(doc, "_id") {
			doc = append(bson.D{{Key: "_id", Value: bson.NewObjectID()}}, doc...)
		}
		docs[i] = doc
		ids.Set(fmt.Sprint(i), s.js(Get(doc, "_id")))
	}
	ordered, _ := Get(cmd, "ordered").(bool)
	name, _ := cmd[0].Value.(string)
	n, err := c.insert(s.ctx, database, name, docs, ordered, cmd[2:])
	if err != nil && len(docs) > 1 {
		err = fmt.Errorf("%w\n%d of %d documents are inserted", err, n, len(docs))
	}
	s.check(err)
	out := s.vm.NewObject()
	out.Set("ids", ids)
	return out
}

// Eval reads a value that needs JavaScript, for example a filter with
// Date.now(). It cannot reach the server.
func Eval(src string) (any, error) {
	v, err := Parse(src)
	if err == nil {
		return v, nil
	}
	c := &Client{home: "test", life: context.Background()}
	c.shell.ctx = context.Background()
	c.startShell()
	s := &c.shell
	for _, name := range []string{"db", "use", "show", "sleep"} {
		s.vm.GlobalObject().Delete(name)
	}
	stop := time.AfterFunc(2*time.Second, func() { s.vm.Interrupt("The expression takes too long") })
	defer stop.Stop()
	var out any
	jsErr := s.vm.Try(func() {
		v, e := s.vm.RunString("(" + strings.TrimRight(strings.TrimSpace(src), ";") + "\n)")
		if e != nil {
			err2 := e
			panic(s.vm.NewGoError(shellError(err2)))
		}
		out = s.bson(v, 0)
	})
	if jsErr != nil {
		var syntax *goja.CompilerSyntaxError
		text := shellError(jsErr).Error()
		if errors.As(jsErr, &syntax) || strings.HasPrefix(text, "SyntaxError") {
			return nil, err // the parser has the better text
		}
		return nil, errors.New(text)
	}
	return out, nil
}

// EvalDoc is Eval for a document. An empty text is an empty document. The
// braces are not necessary.
func EvalDoc(src string) (bson.D, error) {
	src = strings.TrimSpace(src)
	if src == "" {
		return bson.D{}, nil
	}
	v, err := Eval(src)
	if err != nil && src[0] != '{' {
		if w, e := Eval("{" + src + "}"); e == nil {
			v, err = w, nil
		}
	}
	if err != nil {
		return nil, err
	}
	d, ok := v.(bson.D)
	if !ok {
		return nil, errors.New("The text must be a document, for example { status: \"paid\" }")
	}
	return d, nil
}

// EvalPipeline is Eval for an array of stages.
func EvalPipeline(src string) (bson.A, error) {
	if strings.TrimSpace(src) == "" {
		return bson.A{}, nil
	}
	v, err := Eval(src)
	if err != nil {
		return nil, err
	}
	stages, ok := v.(bson.A)
	if d, isDoc := v.(bson.D); isDoc {
		stages, ok = bson.A{d}, true
	}
	if !ok {
		return nil, errors.New("The pipeline must be an array of stages")
	}
	for i, s := range stages {
		if d, isDoc := s.(bson.D); !isDoc || len(d) != 1 || !strings.HasPrefix(d[0].Key, "$") {
			return nil, fmt.Errorf("Stage %d must be a document with one operator such as $match", i+1)
		}
	}
	return stages, nil
}

// shellError returns the text of a JavaScript error without the Go parts.
func shellError(err error) error {
	var stopped *goja.InterruptedError
	if errors.As(err, &stopped) {
		if cause, ok := stopped.Value().(error); ok {
			return cause
		}
		return fmt.Errorf("%v", stopped.Value())
	}
	var ex *goja.Exception
	if !errors.As(err, &ex) {
		return err
	}
	if o, ok := ex.Value().(*goja.Object); ok {
		if v := o.Get("value"); v != nil {
			if cause, ok := v.Export().(error); ok {
				return cause // an error of the server
			}
		}
	}
	return errors.New(strings.TrimPrefix(ex.Value().String(), "Error: "))
}
