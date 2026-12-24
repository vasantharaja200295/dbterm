package mdb

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// inlineW is the longest array or document that Format writes on one line.
const inlineW = 72

var plainKey = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// Format writes the value as shell text. Parse reads the same value from it,
// with the same number types and the same order of the fields. The text has
// more than one line if it is long.
func Format(v any) string {
	var b strings.Builder
	format(&b, v, 0, true)
	return b.String()
}

// Line is Format on one line.
func Line(v any) string {
	var b strings.Builder
	format(&b, v, 0, false)
	return b.String()
}

func format(b *strings.Builder, v any, depth int, pretty bool) {
	switch v := v.(type) {
	case bson.D:
		if len(v) == 0 {
			b.WriteString("{}")
			return
		}
		list(b, "{", "}", len(v), depth, pretty && (depth == 0 || !short(v)), func(i, depth int, pretty bool) {
			b.WriteString(Key(v[i].Key) + ": ")
			format(b, v[i].Value, depth, pretty)
		})
	case bson.A:
		if len(v) == 0 {
			b.WriteString("[]")
			return
		}
		list(b, "[", "]", len(v), depth, pretty && !short(v), func(i, depth int, pretty bool) { format(b, v[i], depth, pretty) })
	default:
		b.WriteString(scalar(v))
	}
}

func list(b *strings.Builder, open, end string, n, depth int, lines bool, item func(i, depth int, pretty bool)) {
	b.WriteString(open)
	if !lines && open == "{" {
		b.WriteByte(' ')
	}
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
			if !lines {
				b.WriteByte(' ')
			}
		}
		if lines {
			b.WriteString("\n" + strings.Repeat("  ", depth+1))
		}
		item(i, depth+1, lines)
	}
	if lines {
		b.WriteString("\n" + strings.Repeat("  ", depth))
	} else if open == "{" {
		b.WriteByte(' ')
	}
	b.WriteString(end)
}

// short tells if the value fits on one line. It stops early for a large value.
func short(v any) bool { return measure(v, inlineW) >= 0 }

// measure returns what is left of the space after the value, or less than 0.
func measure(v any, left int) int {
	switch v := v.(type) {
	case bson.D:
		left -= 4
		for _, e := range v {
			if left -= len(e.Key) + 4; left < 0 {
				return left
			}
			left = measure(e.Value, left)
		}
		return left
	case bson.A:
		left -= 2
		for _, e := range v {
			if left < 0 {
				return left
			}
			left = measure(e, left-2)
		}
		return left
	case string:
		return left - len(v) - 2
	case bson.Binary:
		return left - len(v.Data) - 12
	}
	return left - len(scalar(v))
}

// Key writes the name of a field, with quotes only if they are necessary.
func Key(s string) string {
	if plainKey.MatchString(s) {
		return s
	}
	return Quote(s)
}

// Quote writes a string that JavaScript, JSON and Parse read.
func Quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		// ⿻ is the mark for a tab in the editor.
		case r == '⿻' || r != ' ' && !unicode.IsPrint(r):
			if r > 0xffff {
				r -= 0x10000
				fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+r>>10, 0xdc00+r&0x3ff)
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func number(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0 && math.Signbit(f):
		return "Double(-0)"
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if f == math.Trunc(f) && math.Abs(f) < 1e21 {
		return "Double(" + strconv.FormatFloat(f, 'f', -1, 64) + ")"
	}
	return s
}

func isoTime(d bson.DateTime) string {
	t := time.UnixMilli(int64(d)).UTC()
	if t.Year() < 0 || t.Year() > 9999 {
		return ""
	}
	return t.Format("2006-01-02T15:04:05.000Z")
}

func scalar(v any) string {
	switch v := v.(type) {
	case nil, bson.Null:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case string:
		return Quote(v)
	case int32:
		return strconv.Itoa(int(v))
	case int64:
		return `Long("` + strconv.FormatInt(v, 10) + `")`
	case float64:
		return number(v)
	case bson.Decimal128:
		return `Decimal128("` + v.String() + `")`
	case bson.ObjectID:
		return `ObjectId("` + v.Hex() + `")`
	case bson.DateTime:
		if s := isoTime(v); s != "" {
			return `ISODate("` + s + `")`
		}
		if v > 1<<53 || v < -1<<53 {
			return "new Date(" + scalar(int64(v)) + ")"
		}
		return "new Date(" + strconv.FormatInt(int64(v), 10) + ")"
	case bson.Binary:
		if u := uuidText(v); u != "" {
			return `UUID("` + u + `")`
		}
		return "BinData(" + strconv.Itoa(int(v.Subtype)) + `, "` + base64.StdEncoding.EncodeToString(v.Data) + `")`
	case bson.Regex:
		if v.Pattern != "" && !strings.ContainsAny(v.Pattern, "/\n\r*[") && strings.Trim(v.Options, "ims") == "" {
			return "/" + v.Pattern + "/" + v.Options
		}
		return "BSONRegExp(" + Quote(v.Pattern) + ", " + Quote(v.Options) + ")"
	case bson.Timestamp:
		return fmt.Sprintf("Timestamp({ t: %d, i: %d })", v.T, v.I)
	case bson.MinKey:
		return "MinKey()"
	case bson.MaxKey:
		return "MaxKey()"
	case bson.Undefined:
		return "undefined"
	case bson.Symbol:
		return "BSONSymbol(" + Quote(string(v)) + ")"
	case bson.JavaScript:
		return "Code(" + Quote(string(v)) + ")"
	case bson.CodeWithScope:
		return "Code(" + Quote(string(v.Code)) + ", " + Line(v.Scope) + ")"
	case bson.DBPointer:
		return "DBPointer(" + Quote(v.DB) + ", " + scalar(v.Pointer) + ")"
	}
	return Quote(fmt.Sprint(v)) // no other type comes from the server
}

func uuidText(v bson.Binary) string {
	if v.Subtype != 4 || len(v.Data) != 16 {
		return ""
	}
	h := hex.EncodeToString(v.Data)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Encrypted tells if the client encrypted the value. The server cannot read it.
func Encrypted(v any) bool {
	b, ok := v.(bson.Binary)
	return ok && b.Subtype == 6
}

// Text is the value for a cell or a list: without quotes and without the
// name of a common type.
func Text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		if f := number(v); !strings.HasPrefix(f, "Double(") {
			return f
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bson.Decimal128:
		return v.String()
	case bson.DateTime:
		if s := isoTime(v); s != "" {
			return s
		}
	case bson.ObjectID:
		return v.Hex()
	case bson.Binary:
		if Encrypted(v) {
			return "encrypted"
		}
		if u := uuidText(v); u != "" {
			return u
		}
	}
	return Line(v)
}

// TypeName is the name of the type as $type uses it.
func TypeName(v any) string {
	switch v := v.(type) {
	case nil, bson.Null:
		return "null"
	case bool:
		return "bool"
	case string:
		return "string"
	case int32:
		return "int"
	case int64:
		return "long"
	case float64:
		return "double"
	case bson.Decimal128:
		return "decimal"
	case bson.ObjectID:
		return "objectId"
	case bson.DateTime:
		return "date"
	case bson.D:
		return "object"
	case bson.A:
		return "array"
	case bson.Binary:
		if Encrypted(v) {
			return "encrypted"
		}
		return "binData"
	case bson.Regex:
		return "regex"
	case bson.Timestamp:
		return "timestamp"
	case bson.MinKey:
		return "minKey"
	case bson.MaxKey:
		return "maxKey"
	case bson.Undefined:
		return "undefined"
	case bson.Symbol:
		return "symbol"
	case bson.JavaScript:
		return "javascript"
	case bson.CodeWithScope:
		return "javascriptWithScope"
	case bson.DBPointer:
		return "dbPointer"
	}
	return "unknown"
}

// JSON writes the document as Extended JSON. canonical keeps all types.
func JSON(d bson.D, canonical, pretty bool) string {
	var out []byte
	var err error
	if pretty {
		out, err = bson.MarshalExtJSONIndent(d, canonical, false, "", "  ")
	} else {
		out, err = bson.MarshalExtJSON(d, canonical, false)
	}
	if err != nil {
		return Format(d)
	}
	return string(bytes.ToValidUTF8(out, []byte(string(utf8.RuneError))))
}

// Exact tells if Format keeps the value. Text that is not UTF-8 does not stay
// the same, so the user must not edit such a value.
func Exact(v any) bool {
	again, err := Parse(Format(v))
	if err != nil {
		return false
	}
	a, err1 := bson.Marshal(bson.D{{Key: "v", Value: v}})
	b, err2 := bson.Marshal(bson.D{{Key: "v", Value: again}})
	return err1 == nil && err2 == nil && bytes.Equal(a, b)
}
