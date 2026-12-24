package sqltext

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TxEffect is the effect of a statement on the transaction state.
type TxEffect int

const (
	TxNone TxEffect = iota
	TxBegin
	TxEnd
)

type token struct {
	text  string
	depth int // number of open parentheses around the token
}

// tokens returns the tokens of stmt without spaces and comments.
func tokens(d Dialect, stmt string) []token {
	var out []token
	depth := 0
	for i := 0; i < len(stmt); {
		end, blank := Scan(d, stmt, i)
		if !blank {
			if stmt[i] == ')' {
				depth--
			}
			out = append(out, token{stmt[i:end], depth})
			if stmt[i] == '(' {
				depth++
			}
		}
		i = end
	}
	return out
}

// word returns the token i in upper case, or "" if there is no token i.
func word(t []token, i int) string {
	if i >= len(t) {
		return ""
	}
	return strings.ToUpper(t[i].text)
}

// FirstKeyword returns the first token of stmt in upper case.
func FirstKeyword(d Dialect, stmt string) string {
	return word(tokens(d, stmt), 0)
}

// TrimComments returns stmt without the spaces and comments before its first
// token.
func TrimComments(d Dialect, stmt string) string {
	for i := 0; i < len(stmt); {
		end, blank := Scan(d, stmt, i)
		if !blank {
			return stmt[i:]
		}
		i = end
	}
	return ""
}

// ReturnsRows tells if the statement can return rows.
func ReturnsRows(d Dialect, stmt string) bool {
	t := tokens(d, stmt)
	switch word(t, 0) {
	case "SELECT", "WITH", "VALUES", "TABLE", "SHOW", "EXPLAIN", "PRAGMA",
		"DESCRIBE", "DESC", "CALL", "FETCH", "EXECUTE", "(":
		return true
	case "CHECK", "ANALYZE", "OPTIMIZE", "REPAIR", "CHECKSUM":
		if d == MySQL {
			return true
		}
	}
	return slices.ContainsFunc(t, func(k token) bool {
		return k.depth == 0 && strings.EqualFold(k.text, "RETURNING")
	})
}

// NeedsClientData tells if the server waits for data from the client during the
// statement.
func NeedsClientData(d Dialect, stmt string) bool {
	t := tokens(d, stmt)
	if d == MySQL && word(t, 0) == "LOAD" {
		return follows(t, "LOCAL", "INFILE")
	}
	return d == Postgres && word(t, 0) == "COPY" && follows(t, "FROM", "STDIN", "STDOUT")
}

// CopiesToClient tells if the statement is a COPY that sends the data to the
// client.
func CopiesToClient(d Dialect, stmt string) bool {
	t := tokens(d, stmt)
	return d == Postgres && word(t, 0) == "COPY" && follows(t, "TO", "STDIN", "STDOUT")
}

// follows tells if one of the words comes directly after first, outside
// parentheses.
func follows(t []token, first string, words ...string) bool {
	for i := 1; i < len(t); i++ {
		if t[i].depth == 0 && word(t, i-1) == first && slices.Contains(words, word(t, i)) {
			return true
		}
	}
	return false
}

// MovesSession tells if the statement can change the database or the search path
// of the session. The end of a transaction can put an old search path back.
func MovesSession(d Dialect, stmt string) bool {
	t := tokens(d, stmt)
	switch kw := word(t, 0); d {
	case MySQL:
		switch kw {
		case "USE", "SET", "CALL", "EXECUTE", "COMMIT", "ROLLBACK":
			return true
		case "DROP": // the database of the session can go away
			return word(t, 1) == "DATABASE" || word(t, 1) == "SCHEMA"
		}
		return strings.HasPrefix(kw, "/*") // the server runs this comment
	case Postgres:
		switch kw {
		case "SET", "RESET", "DISCARD", "CALL", "DO", "EXECUTE", "COMMIT", "END", "ROLLBACK", "ABORT":
			return true
		case "PREPARE":
			return word(t, 1) == "TRANSACTION"
		}
		for i := range t {
			if n, _ := name(d, t, i); n == "set_config" {
				return true
			}
		}
	}
	return false
}

// ReadsDiagnostics tells if the statement reads the row counts, the warnings or
// the errors of the statement before it.
func ReadsDiagnostics(d Dialect, stmt string) bool {
	if d != MySQL {
		return false
	}
	t := tokens(d, stmt)
	kw := word(t, 0)
	for i := range t {
		switch word(t, i) {
		case "ROW_COUNT", "FOUND_ROWS", "WARNING_COUNT", "ERROR_COUNT":
			return true
		case "WARNINGS", "ERRORS", "DIAGNOSTICS":
			if kw == "SHOW" || kw == "GET" {
				return true
			}
		}
	}
	return false
}

// Names returns the names and keywords in the statement, without quotes. ok is
// false if the statement can write with something that is not in the names.
func Names(d Dialect, stmt string) (names []string, ok bool) {
	if d == MySQL && strings.Contains(stmt, "/*M!") { // MariaDB runs this comment
		return nil, false
	}
	seen := map[string]bool{}
	t := tokens(d, stmt)
	for i := range t {
		s := t[i].text
		n, found := name(d, t, i)
		switch {
		// A session can have other rules for a backslash. Then the string ends
		// at a different place.
		case strings.Contains(s, `\`) && (s[0] == '"' && d == MySQL || strings.HasPrefix(strings.TrimLeft(s, "eE"), "'")):
			return nil, false
		case d == MySQL && (strings.HasPrefix(s, "/*") || // the server runs this comment
			s[0] == '$' || // a part of a name such as a$b
			s == ":" && word(t, i+1) == "="): // a user variable changes
			return nil, false
		case d == Postgres && s[0] == '"' && i > 1 && t[i-1].text == "&" && word(t, i-2) == "U":
			return nil, false // a name with escape codes
		case d == MySQL && s[0] == '"' && len(s) > 2: // a name in the ANSI_QUOTES mode
			n, found = strings.ReplaceAll(s[1:len(s)-1], `""`, `"`), true
		case !found && d == MySQL && IsWord(s[0]): // 1f is a name in MySQL
			n, found = s, true
		}
		// With an argument, this function changes the session.
		if d == MySQL && strings.EqualFold(n, "LAST_INSERT_ID") && word(t, i+1) == "(" && word(t, i+2) != ")" {
			return nil, false
		}
		if found && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	return names, true
}

// PlainRead tells if the words of the statement show that it only reads. It
// does not ask the server, so a function that the statement calls can write.
func PlainRead(d Dialect, stmt string) bool {
	// For a server, Names tells if code can hide in a string or a comment.
	if _, ok := Names(d, stmt); !ok && d != SQLite {
		return false
	}
	t := tokens(d, stmt)
	kw := word(t, 0)
	switch kw {
	case "SELECT", "WITH", "VALUES", "TABLE", "SHOW", "EXPLAIN", "DESCRIBE", "DESC", "(":
	default:
		return false
	}
	for i := range t {
		switch word(t, i) {
		case "INTO":
			return false
		// EXPLAIN ANALYZE runs these.
		case "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE", "CREATE", "EXECUTE":
			// A SELECT can have FOR UPDATE, and REPLACE is also a function.
			if kw != "SELECT" && kw != "SHOW" && !(word(t, i) == "REPLACE" && word(t, i+1) == "(") {
				return false
			}
		}
	}
	return true
}

// Commits tells if the statement is a COMMIT or one of its other forms.
func Commits(d Dialect, stmt string) bool {
	t := tokens(d, stmt)
	switch word(t, 0) {
	case "COMMIT", "END":
		return true
	case "PREPARE":
		return word(t, 1) == "TRANSACTION"
	case "XA":
		return word(t, 1) == "COMMIT"
	}
	return false
}

// Tx returns the effect of the statement on the transaction state.
func Tx(d Dialect, stmt string) TxEffect {
	t := tokens(d, stmt)
	switch word(t, 0) {
	case "BEGIN":
		return TxBegin
	case "START":
		if word(t, 1) == "TRANSACTION" {
			return TxBegin
		}
	case "PREPARE":
		if word(t, 1) == "TRANSACTION" {
			return TxEnd
		}
	case "COMMIT", "END", "ROLLBACK", "ABORT":
		for i := 1; i < len(t); i++ {
			// "TO" goes back to a savepoint. "AND CHAIN" starts a new
			// transaction.
			if word(t, i) == "TO" || word(t, i) == "AND" && word(t, i+1) == "CHAIN" {
				return TxNone
			}
		}
		return TxEnd
	}
	return TxNone
}

// ConnName returns the name in the "-- @conn name" comments before the first
// statement, or "" if there is none. The error tells that a comment there
// starts with "@conn" and is not valid, or that two of them have different
// names. A wrong guess here would run the SQL on a different database.
//
// The dialect is not known, because the connection gives it. Thus a comment of
// one dialect counts for all of them.
func ConnName(src string) (name string, err error) {
	for _, d := range []Dialect{SQLite, Postgres, MySQL} {
		for i := 0; i < len(src); {
			end, blank := Scan(d, src, i)
			switch {
			case blank:
				n, ok := connComment(src[i:end])
				switch {
				case !ok:
					return "", errors.New("The @conn comment is not valid. Use: -- @conn name")
				case n != "" && name != "" && n != name:
					return "", errors.New("Two @conn comments have different names. Keep one: -- @conn name")
				case n != "":
					name = n
				}
			case src[i] == ';':
			case d == MySQL && strings.EqualFold(src[i:end], "DELIMITER"):
				line, _, _ := strings.Cut(src[i:], "\n")
				end = i + len(line)
			default: // the first statement
				end = len(src)
			}
			i = end
		}
	}
	script, ok := scriptConn(src)
	if !ok {
		return "", errors.New("The @conn comment is not valid. Use: // @conn name")
	}
	if script != "" && name != "" && script != name {
		return "", errors.New("Two @conn comments have different names. Keep one: // @conn name")
	}
	return cmp.Or(name, script), nil
}

// scriptConn reads the "// @conn name" comments at the start of a script.
func scriptConn(src string) (name string, ok bool) {
	for line := range strings.Lines(strings.TrimPrefix(src, bom)) {
		body, comment := strings.CutPrefix(strings.TrimSpace(line), "//")
		if !comment && strings.TrimSpace(line) != "" {
			break
		}
		n, valid := connComment("--" + body)
		if !valid || n != "" && name != "" && n != name {
			return "", false
		}
		name = cmp.Or(name, n)
	}
	return name, true
}

// connComment returns the name in a "-- @conn name" comment, or "" if the
// comment is about something else. ok is false if a line of the comment starts
// with "@conn", or with a longer word such as "@connection", in a different
// form. The start is the first letter or digit, with the "@" before it.
func connComment(comment string) (name string, ok bool) {
	if name = validConn(comment); name != "" || switchedOff(comment) {
		return name, true
	}
	// Only PostgreSQL ends a "--" comment at a CR, and scans the rest alone.
	block := !strings.HasPrefix(comment, "--")
	for line := range strings.FieldsFuncSeq(comment, func(r rune) bool { return block && (r == '\n' || r == '\r') }) {
		rest := strings.TrimLeftFunc(line, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if strings.HasSuffix(line[:len(line)-len(rest)], "@") && len(rest) >= len("conn") && strings.EqualFold(rest[:len("conn")], "conn") {
			return "", false
		}
	}
	return "", true
}

// validConn returns the name in a comment of the valid form, or "".
func validConn(comment string) string {
	body, line := strings.CutPrefix(comment, "--")
	rest, found := strings.CutPrefix(strings.TrimSpace(body), "@conn")
	if r, _ := utf8.DecodeRuneInString(rest); !line || !found || !unicode.IsSpace(r) {
		return ""
	}
	return strings.TrimSpace(rest)
}

// switchedOff tells if the user put a comment mark before a valid comment, as
// in "-- -- @conn name".
func switchedOff(comment string) bool {
	body, line := strings.CutPrefix(comment, "--")
	inner := strings.TrimSpace(body)
	return line && !strings.HasPrefix(body, "-") && (validConn(inner) != "" || strings.HasPrefix(inner, "--") && switchedOff(inner))
}

// EditableTable returns the table of a simple SELECT, without quotes. The
// SELECT reads plain columns or "*" from one table. ok is false if there is
// any doubt, because the caller writes to this table.
func EditableTable(d Dialect, stmt string) (schema, table string, ok bool) {
	// MariaDB runs the text in a "/*M!" comment.
	if d == MySQL && strings.Contains(stmt, "/*M!") {
		return "", "", false
	}
	t := tokens(d, stmt)
	if n := len(t); n > 0 && t[n-1].text == ";" {
		t = t[:n-1]
	}
	if word(t, 0) != "SELECT" {
		return "", "", false
	}
	i := 1
	for ; ; i++ { // the column list
		switch word(t, i) {
		case "NULL", "TRUE", "FALSE", "USER", "SESSION_USER", "SYSTEM_USER", "SYSDATE",
			"CURRENT_USER", "CURRENT_ROLE", "CURRENT_CATALOG", "CURRENT_SCHEMA",
			"CURRENT_DATE", "CURRENT_TIME", "CURRENT_TIMESTAMP", "LOCALTIME", "LOCALTIMESTAMP",
			"UTC_DATE", "UTC_TIME", "UTC_TIMESTAMP":
			return "", "", false // a value, not a column
		case "*":
		default:
			if _, ok := name(d, t, i); !ok {
				return "", "", false
			}
		}
		if i++; word(t, i) != "," {
			break
		}
	}
	if word(t, i) != "FROM" {
		return "", "", false
	}
	if table, ok = name(d, t, i+1); !ok {
		return "", "", false
	}
	i += 2
	if word(t, i) == "." {
		schema = table
		if table, ok = name(d, t, i+1); !ok {
			return "", "", false
		}
		i += 2
	}
	switch word(t, i) {
	case "", "WHERE", "ORDER", "LIMIT", "OFFSET":
	default:
		return "", "", false
	}
	for ; i < len(t); i++ {
		// A "/*" token is a MySQL comment that the server runs.
		if strings.HasPrefix(t[i].text, "/*") {
			return "", "", false
		}
		if t[i].depth > 0 {
			continue
		}
		switch word(t, i) {
		case "GROUP", "HAVING", "UNION", "INTERSECT", "EXCEPT", "WINDOW", "INTO", ";":
			return "", "", false
		}
	}
	return schema, table, true
}

// name returns the column or table name in the token i, without quotes.
func name(d Dialect, t []token, i int) (string, bool) {
	if i >= len(t) {
		return "", false
	}
	s := t[i].text
	var closing string
	switch {
	case s[0] == '"' && d != MySQL: // in MySQL this is a string
		closing = `"`
	case s[0] == '`' && d != Postgres:
		closing = "`"
	case s[0] == '[' && d == SQLite:
		closing = "]"
	case isPlain(s):
		if d == Postgres {
			// PostgreSQL changes only the ASCII letters to lower case.
			s = strings.Map(func(r rune) rune {
				if r >= 'A' && r <= 'Z' {
					return r + 'a' - 'A'
				}
				return r
			}, s)
		}
		return s, true
	default:
		return "", false
	}
	if len(s) < 3 || !strings.HasSuffix(s, closing) {
		return "", false
	}
	s = s[1 : len(s)-1]
	if closing != "]" {
		s = strings.ReplaceAll(s, closing+closing, closing)
	}
	return s, true
}

// isPlain tells if s is a name without quotes. A token such as E'x' is not.
func isPlain(s string) bool {
	for i := range len(s) {
		if !IsWord(s[i]) && s[i] != '$' {
			return false
		}
	}
	return s[0] != '$' && (s[0] < '0' || s[0] > '9')
}
