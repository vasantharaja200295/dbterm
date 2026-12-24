package mdb

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const maxDepth = 150 // MongoDB has a limit of 100

// Parse reads one value of shell text or of Extended JSON. It keeps the order
// of the fields and the types of the numbers. It does not run code.
func Parse(src string) (any, error) {
	p := &reader{src: src}
	v, err := p.all()
	if err != nil {
		line := 1 + strings.Count(src[:min(p.at, len(src))], "\n")
		return nil, fmt.Errorf("Line %d: %w", line, err)
	}
	return v, nil
}

type reader struct {
	src   string
	at    int
	depth int
}

func (p *reader) all() (any, error) {
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	if p.space(); p.at < len(p.src) && p.src[p.at] == ';' {
		p.at++
		p.space()
	}
	if p.at < len(p.src) {
		return nil, p.unexpected()
	}
	return v, nil
}

func (p *reader) unexpected() error {
	if p.at >= len(p.src) {
		return errors.New("the text ends too early")
	}
	r, _ := utf8.DecodeRuneInString(p.src[p.at:])
	return fmt.Errorf("unexpected %q", r)
}

// space skips white space and comments.
func (p *reader) space() {
	for p.at < len(p.src) {
		rest := p.src[p.at:]
		r, size := utf8.DecodeRuneInString(rest)
		switch {
		case unicode.IsSpace(r) || r == '\ufeff':
			p.at += size
		case strings.HasPrefix(rest, "//"):
			if n := strings.IndexByte(rest, '\n'); n >= 0 {
				p.at += n
			} else {
				p.at = len(p.src)
			}
		case strings.HasPrefix(rest, "/*") && strings.Contains(rest[2:], "*/"):
			p.at += 4 + strings.Index(rest[2:], "*/")
		default:
			return
		}
	}
}

// next skips spaces, and then the character if it is there.
func (p *reader) next(c byte) bool {
	p.space()
	if p.at < len(p.src) && p.src[p.at] == c {
		p.at++
		return true
	}
	return false
}

func (p *reader) value() (any, error) {
	p.space()
	if p.at >= len(p.src) {
		return nil, p.unexpected()
	}
	if p.depth++; p.depth > maxDepth {
		return nil, errors.New("there are too many levels")
	}
	defer func() { p.depth-- }()
	switch c := p.src[p.at]; {
	case c == '{':
		return p.object()
	case c == '[':
		p.at++
		out := bson.A{}
		for !p.next(']') {
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			if !p.next(',') {
				if !p.next(']') {
					return nil, p.unexpected()
				}
				break
			}
		}
		return out, nil
	case c == '"' || c == '\'' || c == '`':
		return p.str()
	case c == '/':
		return p.regex()
	case c == '-' || c == '+' || c == '.' || c >= '0' && c <= '9':
		return p.num()
	}
	word := p.word()
	switch word {
	case "":
		return nil, p.unexpected()
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	case "undefined":
		return bson.Undefined{}, nil
	case "NaN":
		return math.NaN(), nil
	case "Infinity":
		return math.Inf(1), nil
	case "new":
		p.space()
		word = p.word()
	}
	return p.call(word)
}

func (p *reader) word() string {
	start := p.at
	for p.at < len(p.src) {
		r, size := utf8.DecodeRuneInString(p.src[p.at:])
		if r != '_' && r != '$' && !unicode.IsLetter(r) && (p.at == start || !unicode.IsDigit(r)) {
			break
		}
		p.at += size
	}
	return p.src[start:p.at]
}

func (p *reader) object() (any, error) {
	p.at++
	out := bson.D{}
	seen := map[string]bool{}
	for !p.next('}') {
		var key string
		var err error
		if p.space(); p.at < len(p.src) && (p.src[p.at] == '"' || p.src[p.at] == '\'') {
			key, err = p.str()
		} else if key = p.word(); key == "" {
			start := p.at
			for p.at < len(p.src) && p.src[p.at] >= '0' && p.src[p.at] <= '9' {
				p.at++
			}
			if key = p.src[start:p.at]; key == "" {
				err = p.unexpected()
			}
		}
		if err != nil {
			return nil, err
		}
		if seen[key] {
			return nil, fmt.Errorf("the field %q is there two times", key)
		}
		seen[key] = true
		if !p.next(':') {
			return nil, p.unexpected()
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		out = append(out, bson.E{Key: key, Value: v})
		if !p.next(',') {
			if !p.next('}') {
				return nil, p.unexpected()
			}
			break
		}
	}
	return extended(out)
}

func (p *reader) str() (string, error) {
	quote := p.src[p.at]
	p.at++
	var b strings.Builder
	for p.at < len(p.src) {
		c := p.src[p.at]
		switch {
		case c == quote:
			p.at++
			return b.String(), nil
		case c == '\n' && quote != '`':
			return "", errors.New("a string has no end")
		case c == '$' && quote == '`' && strings.HasPrefix(p.src[p.at:], "${"):
			return "", errors.New("the text needs JavaScript")
		case c != '\\':
			b.WriteByte(c)
			p.at++
			continue
		}
		if p.at++; p.at >= len(p.src) {
			break
		}
		c = p.src[p.at]
		p.at++
		switch c {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'v':
			b.WriteByte('\v')
		case '0':
			b.WriteByte(0)
		case '\n':
		case 'x':
			r, err := p.hex(2)
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
		case 'u':
			r, err := p.hex(4)
			if err != nil {
				return "", err
			}
			if utf16.IsSurrogate(r) && strings.HasPrefix(p.src[p.at:], `\u`) {
				p.at += 2
				low, err := p.hex(4)
				if err != nil {
					return "", err
				}
				r = utf16.DecodeRune(r, low)
			}
			b.WriteRune(r)
		default:
			p.at--
			_, size := utf8.DecodeRuneInString(p.src[p.at:])
			b.WriteString(p.src[p.at : p.at+size])
			p.at += size
		}
	}
	return "", errors.New("a string has no end")
}

func (p *reader) hex(n int) (rune, error) {
	if p.at+n > len(p.src) {
		return 0, errors.New("a string has no end")
	}
	v, err := strconv.ParseUint(p.src[p.at:p.at+n], 16, 32)
	if err != nil {
		return 0, errors.New("a string has a wrong \\u code")
	}
	p.at += n
	return rune(v), nil
}

func (p *reader) regex() (any, error) {
	class := false
	for i := p.at + 1; i < len(p.src) && p.src[i] != '\n'; i++ {
		switch c := p.src[i]; {
		case c == '\\':
			i++
		case c == '[':
			class = true
		case c == ']':
			class = false
		case c == '/' && !class:
			pattern := p.src[p.at+1 : i]
			p.at = i + 1
			return Regex(pattern, p.word())
		}
	}
	return nil, p.unexpected()
}

// Regex makes a pattern from the text and the flags of JavaScript.
func Regex(pattern, flags string) (bson.Regex, error) {
	options := ""
	for _, f := range "ims" { // the server wants this order
		if strings.ContainsRune(flags, f) {
			options += string(f)
		}
	}
	if strings.Trim(flags, "gimsuyd") != "" {
		return bson.Regex{}, fmt.Errorf("the pattern has a wrong flag %q", flags)
	}
	return bson.Regex{Pattern: strings.ReplaceAll(pattern, `\/`, "/"), Options: options}, nil
}

// num reads a number. As in the shell, a whole number that fits is an int, and
// each other number is a double.
func (p *reader) num() (any, error) {
	start := p.at
	if c := p.src[p.at]; c == '-' || c == '+' {
		p.at++
		p.space()
		if p.word() == "Infinity" {
			return math.Inf(map[byte]int{'-': -1, '+': 1}[c]), nil
		}
	}
	from := p.at
	for p.at < len(p.src) {
		c := p.src[p.at]
		sign := (c == '-' || c == '+') && (p.src[p.at-1]|0x20) == 'e' && !strings.HasPrefix(p.src[from:], "0x")
		if c != '.' && c != '_' && !sign && !(c >= '0' && c <= '9') && !(c|0x20 >= 'a' && c|0x20 <= 'z') {
			break
		}
		p.at++
	}
	text := strings.TrimPrefix(p.src[start:start+min(1, from-start)], "+") + p.src[from:p.at]
	if n, err := strconv.ParseInt(text, 0, 64); err == nil && !legacyOctal(p.src[from:p.at]) {
		if n == 0 && text[0] == '-' {
			return math.Copysign(0, -1), nil
		}
		return Whole(float64(n)), nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) || legacyOctal(p.src[from:p.at]) {
		return nil, fmt.Errorf("the number %q is not valid", p.src[from:p.at])
	}
	return Whole(f), nil
}

func legacyOctal(s string) bool { return len(s) > 1 && s[0] == '0' && s[1] >= '0' && s[1] <= '9' }

// Whole returns an int32 if the number is a whole number that fits.
func Whole(f float64) any {
	if f == math.Trunc(f) && math.Abs(f) <= math.MaxInt32 && !(f == 0 && math.Signbit(f)) {
		return int32(f)
	}
	return f
}

// call reads the arguments of a type such as ObjectId("…").
func (p *reader) call(name string) (any, error) {
	if !p.next('(') {
		return nil, fmt.Errorf("unknown word %q", name)
	}
	var args []any
	for !p.next(')') {
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		args = append(args, v)
		if !p.next(',') {
			if !p.next(')') {
				return nil, p.unexpected()
			}
			break
		}
	}
	return Make(name, args)
}

// Make builds the value of a type of the shell.
func Make(name string, args []any) (any, error) {
	wrong := fmt.Errorf("the value of %s is not valid", name)
	arg := func(i int) any {
		if i < len(args) {
			return args[i]
		}
		return nil
	}
	text, isText := arg(0).(string)
	n, isNumber := asFloat(arg(0))
	switch name {
	case "ObjectId", "ObjectID":
		if len(args) == 0 {
			return bson.NewObjectID(), nil
		}
		if id, ok := arg(0).(bson.ObjectID); ok {
			return id, nil
		}
		id, err := bson.ObjectIDFromHex(text)
		if err != nil {
			return nil, wrong
		}
		return id, nil
	case "ISODate", "Date":
		switch d := arg(0).(type) {
		case nil:
			if len(args) == 0 {
				return bson.NewDateTimeFromTime(time.Now()), nil
			}
		case bson.DateTime:
			return d, nil
		case int64:
			return bson.DateTime(d), nil
		case string:
			if t, ok := parseTime(d); ok {
				return bson.NewDateTimeFromTime(t), nil
			}
		}
		if isNumber && len(args) == 1 {
			return bson.DateTime(int64(n)), nil
		}
		return nil, wrong
	case "Long", "NumberLong":
		if isText {
			if v, err := strconv.ParseInt(text, 10, 64); err == nil {
				return v, nil
			}
		} else if v, ok := arg(0).(int64); ok {
			return v, nil
		} else if isNumber && n == math.Trunc(n) && math.Abs(n) < 1<<63 {
			return int64(n), nil
		} else if len(args) == 0 {
			return int64(0), nil
		}
		return nil, wrong
	case "Int32", "NumberInt":
		if isText {
			if v, err := strconv.ParseInt(text, 10, 32); err == nil {
				return int32(v), nil
			}
		} else if isNumber && math.Abs(n) <= math.MaxInt32+1 {
			return int32(n), nil
		} else if len(args) == 0 {
			return int32(0), nil
		}
		return nil, wrong
	case "Double":
		if isText {
			if v, err := strconv.ParseFloat(text, 64); err == nil {
				return v, nil
			}
		} else if isNumber {
			return n, nil
		}
		return nil, wrong
	case "Decimal128", "NumberDecimal":
		if isNumber {
			if v, ok := arg(0).(int64); ok {
				text = strconv.FormatInt(v, 10)
			} else {
				text = strconv.FormatFloat(n, 'g', -1, 64)
			}
		}
		v, err := bson.ParseDecimal128(text)
		if err != nil {
			return nil, wrong
		}
		return v, nil
	case "UUID":
		if len(args) == 0 {
			return newUUID(), nil
		}
		data, err := hex.DecodeString(strings.ReplaceAll(text, "-", ""))
		if err != nil || len(data) != 16 {
			return nil, wrong
		}
		return bson.Binary{Subtype: 4, Data: data}, nil
	case "BinData", "Binary":
		sub, data := n, arg(1)
		if isText { // Binary("…", 0)
			sub, _ = asFloat(arg(1))
			data = text
		}
		s, ok := data.(string)
		raw, err := base64.StdEncoding.DecodeString(s)
		if !ok || err != nil || sub < 0 || sub > 255 {
			return nil, wrong
		}
		return bson.Binary{Subtype: byte(sub), Data: raw}, nil
	case "HexData":
		s, _ := arg(1).(string)
		raw, err := hex.DecodeString(s)
		if err != nil || !isNumber || n < 0 || n > 255 {
			return nil, wrong
		}
		return bson.Binary{Subtype: byte(n), Data: raw}, nil
	case "Timestamp":
		if d, ok := arg(0).(bson.D); ok {
			t, _ := asFloat(Get(d, "t"))
			i, _ := asFloat(Get(d, "i"))
			return bson.Timestamp{T: uint32(t), I: uint32(i)}, nil
		}
		i, _ := asFloat(arg(1))
		if n < 0 || i < 0 || n > math.MaxUint32 || i > math.MaxUint32 {
			return nil, wrong
		}
		return bson.Timestamp{T: uint32(n), I: uint32(i)}, nil
	case "MinKey":
		return bson.MinKey{}, nil
	case "MaxKey":
		return bson.MaxKey{}, nil
	case "RegExp":
		flags, _ := arg(1).(string)
		if !isText {
			return nil, wrong
		}
		return Regex(text, flags)
	case "BSONRegExp":
		options, _ := arg(1).(string)
		if !isText {
			return nil, wrong
		}
		return bson.Regex{Pattern: text, Options: options}, nil
	case "BSONSymbol", "Symbol":
		if !isText {
			return nil, wrong
		}
		return bson.Symbol(text), nil
	case "Code":
		if !isText {
			return nil, wrong
		}
		if scope, ok := arg(1).(bson.D); ok {
			return bson.CodeWithScope{Code: bson.JavaScript(text), Scope: scope}, nil
		}
		return bson.JavaScript(text), nil
	case "DBPointer":
		id, ok := arg(1).(bson.ObjectID)
		if !ok || !isText {
			return nil, wrong
		}
		return bson.DBPointer{DB: text, Pointer: id}, nil
	case "DBRef":
		out := bson.D{{Key: "$ref", Value: arg(0)}, {Key: "$id", Value: arg(1)}}
		if arg(2) != nil {
			out = append(out, bson.E{Key: "$db", Value: arg(2)})
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown function %q", name)
}

func newUUID() bson.Binary {
	data := make([]byte, 16)
	rand.Read(data)
	data[6], data[8] = data[6]&0x0f|0x40, data[8]&0x3f|0x80 // version 4
	return bson.Binary{Subtype: 4, Data: data}
}

func parseTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999", "2006-01-02T15:04", "2006-01-02 15:04:05.999Z07:00",
		"2006-01-02 15:04:05.999", "2006-01-02 15:04", "2006-01-02", "2006-01", "2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func asFloat(v any) (float64, bool) {
	switch v := v.(type) {
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case float64:
		return v, true
	}
	return 0, false
}

// Get returns the value of a field, or nil.
func Get(d bson.D, key string) any {
	for _, e := range d {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

func has(d bson.D, key string) bool {
	for _, e := range d {
		if e.Key == key {
			return true
		}
	}
	return false
}

// extended changes a value of Extended JSON, for example {"$oid": "…"}.
func extended(d bson.D) (any, error) {
	if len(d) == 0 || len(d) > 2 || !strings.HasPrefix(d[0].Key, "$") {
		return d, nil
	}
	wrong := fmt.Errorf("the value of %s is not valid", d[0].Key)
	v := d[0].Value
	text, isText := v.(string)
	if len(d) == 2 {
		scope, ok := Get(d, "$scope").(bson.D)
		if code, isCode := Get(d, "$code").(string); ok && isCode {
			return bson.CodeWithScope{Code: bson.JavaScript(code), Scope: scope}, nil
		}
		if sub, ok := Get(d, "$type").(string); ok && has(d, "$binary") { // the old form
			data, isData := Get(d, "$binary").(string)
			n, err := strconv.ParseUint(sub, 16, 8)
			raw, err2 := base64.StdEncoding.DecodeString(data)
			if !isData || err != nil || err2 != nil {
				return nil, wrong
			}
			return bson.Binary{Subtype: byte(n), Data: raw}, nil
		}
		return d, nil
	}
	switch d[0].Key {
	case "$oid":
		return Make("ObjectId", []any{v})
	case "$date":
		return Make("ISODate", []any{v})
	case "$numberLong", "$numberInt", "$numberDouble", "$numberDecimal":
		if !isText {
			return nil, wrong
		}
		switch text {
		case "Infinity", "-Infinity", "NaN":
			if d[0].Key == "$numberDouble" {
				f, _ := strconv.ParseFloat(text, 64)
				return f, nil
			}
		}
		return Make(map[string]string{"$numberLong": "Long", "$numberInt": "Int32", "$numberDouble": "Double",
			"$numberDecimal": "Decimal128"}[d[0].Key], []any{text})
	case "$uuid":
		return Make("UUID", []any{v})
	case "$binary":
		b, ok := v.(bson.D)
		if !ok {
			return nil, wrong
		}
		data, _ := Get(b, "base64").(string)
		sub, _ := Get(b, "subType").(string)
		n, err := strconv.ParseUint(sub, 16, 8)
		raw, err2 := base64.StdEncoding.DecodeString(data)
		if err != nil || err2 != nil {
			return nil, wrong
		}
		return bson.Binary{Subtype: byte(n), Data: raw}, nil
	case "$regularExpression":
		r, ok := v.(bson.D)
		if !ok {
			return nil, wrong
		}
		pattern, _ := Get(r, "pattern").(string)
		options, _ := Get(r, "options").(string)
		return bson.Regex{Pattern: pattern, Options: options}, nil
	case "$timestamp":
		if t, ok := v.(bson.D); ok {
			return Make("Timestamp", []any{t})
		}
		return nil, wrong
	case "$minKey":
		return bson.MinKey{}, nil
	case "$maxKey":
		return bson.MaxKey{}, nil
	case "$undefined":
		return bson.Undefined{}, nil
	case "$symbol":
		return Make("BSONSymbol", []any{v})
	case "$code":
		return Make("Code", []any{v})
	}
	return d, nil
}
