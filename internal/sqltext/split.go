// Package sqltext splits and classifies SQL text. It does no I/O.
package sqltext

import "strings"

// Dialect selects the quote, comment and delimiter rules.
type Dialect int

const (
	SQLite Dialect = iota
	Postgres
	MySQL
)

// Statement is one SQL statement in a source text.
type Statement struct {
	Text       string // the statement without the delimiter
	Start, End int    // byte offsets in the source; End includes the delimiter
	Line       int    // 1-based line of the first token that is not a comment
}

const (
	bom    = "\ufeff"
	spaces = " \t\r\n\f\v"
)

// Split returns the statements in src. It drops parts that have only comments.
func Split(d Dialect, src string) []Statement {
	var (
		out          []Statement
		delim        = ";"
		start        int       // start of the current part
		token        = -1      // first token of the current part, -1 if none
		head         [4]string // first tokens of the current part
		count        int       // number of tokens in the current part
		prev, last   string    // last two tokens of the current part
		depth        int       // open parentheses, PostgreSQL only
		blocks       int       // open BEGIN and CASE of a PostgreSQL function
		line, lineAt = 1, 0    // line number at offset lineAt
	)
	// emit adds src[start:stop] and starts the next part at next.
	emit := func(stop, next int) {
		if token >= 0 {
			s := strings.TrimLeft(src[start:stop], spaces+bom)
			from := stop - len(s)
			s = strings.TrimRight(s, spaces)
			end := next
			if next == stop { // no delimiter
				end = from + len(s)
			}
			line += strings.Count(src[lineAt:token], "\n")
			lineAt = token
			out = append(out, Statement{Text: s, Start: from, End: end, Line: line})
		}
		start, token, head, count, prev, last = next, -1, [4]string{}, 0, "", ""
		depth, blocks = 0, 0
	}
	for i := 0; i < len(src); {
		// A SQLite trigger body has semicolons. The trigger ends only at
		// "; END ;". SQLite uses the same rule in sqlite3_complete.
		// PostgreSQL rules have semicolons in parentheses, and functions have
		// them in BEGIN ATOMIC, as psql reads them.
		if depth == 0 && blocks == 0 && strings.HasPrefix(src[i:], delim) &&
			(d != SQLite || !isTrigger(head) || prev == ";" && strings.EqualFold(last, "END")) {
			emit(i, i+len(delim))
			i = start
			continue
		}
		end, blank := scan(d, src, i)
		if !blank {
			switch {
			case d == Postgres && src[i] == '(':
				depth++
			case src[i] == ')' && depth > 0:
				depth--
			}
			if token < 0 {
				token = i
				if d == MySQL && strings.EqualFold(src[i:end], "DELIMITER") {
					rest, _, _ := strings.Cut(src[end:], "\n")
					if f := strings.Fields(rest); len(f) > 0 {
						delim = f[0]
						i = end + len(rest)
						start, token = i, -1
						continue
					}
				}
			}
			if count < len(head) {
				head[count] = src[i:end]
			}
			count++
			prev, last = last, src[i:end]
			if d == Postgres && depth == 0 && isFunction(head) {
				switch {
				case strings.EqualFold(last, "BEGIN"), blocks > 0 && strings.EqualFold(last, "CASE"):
					blocks++
				case blocks > 0 && strings.EqualFold(last, "END"):
					blocks--
				}
			}
		}
		i = end
	}
	emit(len(src), len(src))
	return out
}

// At returns the statement at the byte offset. That is one of these:
//   - the statement with the offset at or after its first token;
//   - the statement before, if the offset is on the line of its delimiter;
//   - the statement below, if no blank line is between the offset and its
//     first token.
func At(d Dialect, src string, offset int) (Statement, bool) {
	if offset < 0 || offset > len(src) {
		return Statement{}, false
	}
	var prev, next Statement
	for _, s := range Split(d, src) {
		if offset < s.End {
			next = s
			break
		}
		prev = s
	}
	token := next.Start // first byte of next that is not a space or comment
	for token < len(src) {
		end, blank := scan(d, src, token)
		if !blank {
			break
		}
		token = end
	}
	switch {
	case next.Text != "" && offset >= token:
		return next, true
	case prev.Text != "" && !strings.Contains(src[prev.End:offset], "\n"):
		return prev, true
	// Only spaces can be between the offset and a Start that is after it.
	case next.Text == "" || offset < next.Start && strings.Trim(src[offset:next.Start], spaces+bom) != "":
		return Statement{}, false
	}
	lines := strings.Split(src[strings.LastIndexByte(src[:offset], '\n')+1:token], "\n")
	for _, l := range lines[:len(lines)-1] {
		if strings.Trim(l, spaces+bom) == "" {
			return Statement{}, false
		}
	}
	if prev.Text != "" {
		// The delimiter line belongs to prev. A comment that starts on it
		// extends it to the line where the comment ends.
		i := prev.End
		for i < token && src[i] != '\n' {
			i, _ = scan(d, src, i)
		}
		if offset <= i {
			return Statement{}, false
		}
	}
	return next, true
}

// isFunction tells if the statement makes a function or a procedure.
func isFunction(head [4]string) bool {
	w := head[1]
	if strings.EqualFold(w, "OR") && strings.EqualFold(head[2], "REPLACE") {
		w = head[3]
	}
	return strings.EqualFold(head[0], "CREATE") && (strings.EqualFold(w, "FUNCTION") || strings.EqualFold(w, "PROCEDURE"))
}

func isTrigger(head [4]string) bool {
	if !strings.EqualFold(head[0], "CREATE") {
		return false
	}
	w := head[1]
	if strings.EqualFold(w, "TEMP") || strings.EqualFold(w, "TEMPORARY") {
		w = head[2]
	}
	return strings.EqualFold(w, "TRIGGER")
}

// scan reads the unit that starts at src[i] and returns its end. A unit is a
// space, a comment, a quoted text, a word or one other byte. blank is true for
// spaces and comments. A quote or comment that does not close runs to the end.
func scan(d Dialect, src string, i int) (end int, blank bool) {
	c, rest := src[i], src[i:]
	switch {
	case strings.IndexByte(spaces, c) >= 0:
		return i + 1, true
	case strings.HasPrefix(rest, bom):
		return i + len(bom), true
	case strings.HasPrefix(rest, "--") && (d != MySQL || len(rest) == 2 || rest[2] <= ' '),
		c == '#' && d == MySQL:
		eol := "\n"
		if d == Postgres {
			eol = "\r\n"
		}
		if n := strings.IndexAny(rest, eol); n >= 0 {
			return i + n, true
		}
		return len(src), true
	case strings.HasPrefix(rest, "/*"):
		depth := 1
		for j := i + 2; j+1 < len(src); j++ {
			switch {
			case src[j] == '*' && src[j+1] == '/':
				depth--
				j++
			case d == Postgres && src[j] == '/' && src[j+1] == '*':
				depth++
				j++
			}
			if depth == 0 {
				// MySQL runs the text in a "/*!" comment.
				return j + 1, d != MySQL || !strings.HasPrefix(rest, "/*!")
			}
		}
		return len(src), true
	case c == '\'' || c == '"':
		return quoted(src, i, c, d == MySQL), false
	case c == '`' && d != Postgres:
		return quoted(src, i, c, false), false
	case c == '[' && d == SQLite:
		return quoted(src, i, ']', false), false
	case (c == 'E' || c == 'e') && d == Postgres && len(rest) > 1 && rest[1] == '\'':
		return quoted(src, i+1, '\'', true), false
	case c == '$' && d == Postgres:
		j := i + 1
		for j < len(src) && isWord(src[j]) && (j > i+1 || src[j] < '0' || src[j] > '9') {
			j++
		}
		if j < len(src) && src[j] == '$' { // dollar quote
			tag := src[i : j+1]
			if n := strings.Index(src[j+1:], tag); n >= 0 {
				return j + 1 + n + len(tag), false
			}
			return len(src), false
		}
	}
	// A word takes its "$" bytes, so "a$$" does not start a dollar quote.
	// MySQL words do not, because "$$" is a common delimiter.
	j := i + 1
	if isWord(c) || c == '$' {
		for j < len(src) && (isWord(src[j]) || src[j] == '$' && d != MySQL) {
			j++
		}
	}
	return j, false
}

// quoted returns the end of the quoted text that opens at src[i]. Two closing
// quotes together are one quote character.
func quoted(src string, i int, closing byte, backslash bool) int {
	for j := i + 1; j < len(src); j++ {
		switch {
		case backslash && src[j] == '\\':
			j++
		case src[j] == closing:
			if closing == ']' || j+1 >= len(src) || src[j+1] != closing {
				return j + 1
			}
			j++
		}
	}
	return len(src)
}

func isWord(c byte) bool {
	return c == '_' || c >= 0x80 || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z'
}

// Scan reads the unit that starts at src[i] and returns its end. A unit is a
// space, a comment, a quoted text, a word or one other byte. blank is true for
// spaces and comments. A quote or comment that does not close runs to the end.
func Scan(d Dialect, src string, i int) (end int, blank bool) { return scan(d, src, i) }
