package mdb

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/parser"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
)

// helper is a line such as "use shop" or "show dbs", which is not JavaScript.
var helper = regexp.MustCompile(`^[ \t]*(use|show)[ \t]+["']?([^\s"';]+)["']?[ \t]*;?[ \t]*(?://.*)?$`)

// Split returns the statements of a shell text. The error has the line.
func Split(src string) ([]sqltext.Statement, error) {
	if ss, err := split(src, 0); err == nil {
		return ss, nil
	} else if !hasHelper(src) {
		return nil, err
	}
	// The lines that are not JavaScript divide the text.
	var all []sqltext.Statement
	from, at := 0, 0
	part := func(to int) error {
		ss, err := split(src[:to], from)
		all = append(all, ss...)
		return err
	}
	for line := range strings.SplitAfterSeq(src, "\n") {
		if end := at + len(line); helper.MatchString(strings.TrimRight(line, "\r\n")) {
			if err := part(at); err != nil {
				return nil, err
			}
			start := at + len(line) - len(strings.TrimLeft(line, " \t"))
			text := strings.TrimRight(src[start:end], "\r\n ;\t")
			all = append(all, sqltext.Statement{Text: text, Start: start, End: end, Line: 1 + strings.Count(src[:start], "\n")})
			from = end
		}
		at += len(line)
	}
	return all, part(len(src))
}

func hasHelper(src string) bool {
	for line := range strings.SplitSeq(src, "\n") {
		if helper.MatchString(strings.TrimRight(line, "\r")) {
			return true
		}
	}
	return false
}

// split returns the statements of src[from:].
func split(src string, from int) ([]sqltext.Statement, error) {
	program, err := parser.ParseFile(nil, "", src[from:], 0, parser.WithDisableSourceMaps)
	if err != nil {
		var list parser.ErrorList
		if errors.As(err, &list) && len(list) > 0 {
			offset := min(max(list[0].Offset-1, 0), len(src)-from)
			return nil, fmt.Errorf("Line %d: %s", 1+strings.Count(src[:from+offset], "\n"), list[0].Message)
		}
		return nil, err
	}
	var starts []int
	for _, s := range program.Body {
		if _, empty := s.(*ast.EmptyStatement); empty {
			continue
		}
		at := from + int(s.Idx0()) - 1
		for { // the tree does not have the "(" before an expression
			before := strings.TrimRight(src[from:at], " \t\r\n")
			if !strings.HasSuffix(before, "(") {
				break
			}
			at = from + len(before) - 1
		}
		starts = append(starts, at)
	}
	var all []sqltext.Statement
	for i, start := range starts {
		end := len(src)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		all = append(all, sqltext.Statement{Text: trimEnd(src[start:end]), Start: start, End: end, Line: 1 + strings.Count(src[:start], "\n")})
	}
	for _, s := range all { // if the places are wrong, keep the text as one
		if _, err := parser.ParseFile(nil, "", s.Text, 0, parser.WithDisableSourceMaps); err != nil {
			text := src[starts[0]:]
			return []sqltext.Statement{{Text: text, Start: starts[0], End: len(src), Line: all[0].Line}}, nil
		}
	}
	return all, nil
}

// trimEnd removes the spaces and the full comment lines after a statement.
func trimEnd(s string) string {
	for {
		s = strings.TrimRight(s, " \t\r\n;")
		line := s[strings.LastIndexByte(s, '\n')+1:]
		if len(line) == len(s) || !strings.HasPrefix(strings.TrimSpace(line), "//") {
			return s
		}
		s = s[:len(s)-len(line)]
	}
}

// At returns the statement at the offset, or the one before it on its line. If
// the text has an error at a different place, it reads only the lines around
// the offset, up to the empty lines.
func At(src string, offset int) (sqltext.Statement, error) {
	ss, err := Split(src)
	from := 0
	if err != nil {
		to := len(src)
		if i := strings.LastIndex(src[:offset], "\n\n"); i >= 0 {
			from = i + 2
		}
		if i := strings.Index(src[offset:], "\n\n"); i >= 0 {
			to = offset + i
		}
		part, partErr := Split(src[from:to])
		if partErr != nil {
			return sqltext.Statement{}, err
		}
		for i := range part {
			part[i].Start += from
			part[i].End += from
			part[i].Line += strings.Count(src[:from], "\n")
		}
		ss = part
	}
	best := -1
	for i, s := range ss {
		if s.Start <= offset || i == 0 {
			best = i
		}
		// Before a statement on the same line, the cursor means that one.
		if s.Start > offset && strings.TrimSpace(src[offset:s.Start]) == "" && !strings.Contains(src[offset:s.Start], "\n") {
			best = i
		}
	}
	if best < 0 {
		return sqltext.Statement{}, errors.New("No statement at the cursor")
	}
	return ss[best], nil
}

// OnLine returns the statements that have a part on the line at the offset.
func OnLine(src string, offset int) ([]sqltext.Statement, error) {
	from := strings.LastIndexByte(src[:offset], '\n') + 1
	line, _, _ := strings.Cut(src[from:], "\n")
	to := from + len(line)
	ss, err := Split(src)
	if err != nil {
		s, atErr := At(src, offset)
		if atErr != nil {
			return nil, err
		}
		ss = []sqltext.Statement{s}
	}
	var out []sqltext.Statement
	for _, s := range ss {
		if s.Start <= to && s.Start+len(s.Text) > from {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("No statement on this line")
	}
	return out, nil
}

// again changes a declaration at the top level, so that the user can run it two
// times.
func again(src string) string {
	program, err := parser.ParseFile(nil, "", src, 0, parser.WithDisableSourceMaps)
	if err != nil || len(program.Body) != 1 {
		return src
	}
	switch s := program.Body[0].(type) {
	case *ast.LexicalDeclaration:
		at := int(s.Idx0()) - 1
		for _, word := range []string{"const", "let"} {
			if rest, ok := strings.CutPrefix(src[at:], word); ok {
				return src[:at] + "var" + rest
			}
		}
	case *ast.ClassDeclaration:
		at := int(s.Idx0()) - 1
		return src[:at] + "var " + string(s.Class.Name.Name) + " = " + src[at:]
	}
	return src
}

// Place is the database of the shell. It does not wait for a run.
func (c *Client) Place() string {
	if p := c.place.Load(); p != nil {
		return *p
	}
	return c.home
}

// RunAll runs the statements in order and stops at the first error. each gets
// the result of each statement that ran.
func (c *Client) RunAll(ctx context.Context, ss []sqltext.Statement, maxRows int, each func(i int, r db.Result)) error {
	s := &c.shell
	if !s.mu.TryLock() {
		return ErrBusy
	}
	defer s.mu.Unlock()
	ctx, done := c.join(ctx)
	defer done()
	s.ctx = ctx
	if s.vm == nil {
		c.startShell()
	}
	defer func() {
		var place string
		if s.vm.Try(func() { place = s.vm.Get("db").String() }) == nil {
			c.place.Store(&place)
		}
	}()
	for i, st := range ss {
		start := time.Now()
		r := db.Result{SQL: st.Text, Line: st.Line}
		s.out.Reset()
		c.runOne(ctx, st.Text, maxRows, &r)
		r.Text = strings.TrimSuffix(s.out.String(), "\n") + r.Text
		r.Elapsed = time.Since(start)
		each(i, r)
		if r.Err != nil {
			return r.Err
		}
	}
	return nil
}

func (c *Client) runOne(ctx context.Context, src string, maxRows int, r *db.Result) {
	s := &c.shell
	if r.Err = ctx.Err(); r.Err != nil {
		return
	}
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { s.vm.Interrupt(ctx.Err()); close(stopped) })
	defer func() {
		if !stop() {
			<-stopped
		}
		s.vm.ClearInterrupt()
	}()
	fail := func(err error) {
		if r.Err = shellError(err); ctx.Err() != nil {
			r.Err = ctx.Err()
		}
	}
	var value goja.Value
	if m := helper.FindStringSubmatch(src); m != nil {
		f, _ := goja.AssertFunction(s.vm.Get(m[1]))
		v, err := f(goja.Undefined(), s.vm.ToValue(m[2]))
		if err != nil {
			fail(err)
			return
		}
		value = v
	} else {
		v, err := s.vm.RunScript("", again(src))
		if err != nil {
			fail(err)
			return
		}
		value = v
	}
	if ex := s.vm.Try(func() { r.Err = s.show(value, maxRows, r) }); ex != nil {
		fail(ex)
	} else if r.Err != nil {
		fail(r.Err)
	}
}

// show puts the value of a statement in the result.
func (s *shell) show(v goja.Value, maxRows int, r *db.Result) error {
	if v == nil || goja.IsUndefined(v) {
		return nil
	}
	if p, ok := v.Export().(*goja.Promise); ok {
		switch p.State() {
		case goja.PromiseStateRejected:
			return fmt.Errorf("%s", p.Result())
		case goja.PromiseStatePending:
			return nil
		}
		return s.show(p.Result(), maxRows, r)
	}
	text := func(t string) {
		if s.out.Len() > 0 {
			t = "\n" + t
		}
		r.Text = t
	}
	if yes, err := s.call("isCursor", v); err != nil {
		return err
	} else if yes.ToBoolean() {
		if v, err = s.call("raw", v); err != nil {
			return err
		}
		if in, ok := s.wrapped(v); ok {
			if cur, ok := in.(*shellCursor); ok {
				defer cur.close()
				r.HasDocs, r.Docs = true, []bson.D{}
				size := 0
				for {
					ok, err := cur.peek(s.ctx)
					if err != nil || !ok {
						return err
					}
					if size += len(cur.cur.Current); maxRows > 0 && len(r.Docs) == maxRows || size > readBytes && len(r.Docs) > 0 {
						r.More = true
						return nil
					}
					r.Docs = append(r.Docs, cur.doc)
					cur.doc = nil
				}
			}
		}
	}
	o, isObject := v.(*goja.Object)
	if !isObject {
		if t, ok := v.Export().(string); ok {
			text(t)
			return nil
		}
		text(s.text(v))
		return nil
	}
	if named, err := s.call("isName", o); err == nil && named.ToBoolean() || o.ClassName() == "Function" || o.ClassName() == "Error" {
		text(s.text(v))
		return nil
	}
	switch v := s.bson(v, 0).(type) {
	case bson.D:
		r.HasDocs, r.Docs = true, []bson.D{v}
	case bson.A:
		docs := make([]bson.D, 0, len(v))
		for _, e := range v {
			if d, ok := e.(bson.D); ok {
				docs = append(docs, d)
			}
		}
		if len(docs) != len(v) || len(v) == 0 {
			text(Format(v))
			return nil
		}
		if maxRows > 0 && len(docs) > maxRows {
			docs, r.More = docs[:maxRows], true
		}
		r.HasDocs, r.Docs = true, docs
	default:
		text(plain(v))
	}
	return nil
}
