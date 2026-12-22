package sqltext

import (
	"slices"
	"strings"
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
		end, blank := scan(d, stmt, i)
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
		end, blank := scan(d, stmt, i)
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

// ReadsDiagnostics tells if the statement reads the row count, the warnings or
// the errors of the statement before it.
func ReadsDiagnostics(d Dialect, stmt string) bool {
	if d != MySQL {
		return false
	}
	t := tokens(d, stmt)
	kw := word(t, 0)
	for i := range t {
		switch word(t, i) {
		case "ROW_COUNT", "WARNING_COUNT", "ERROR_COUNT":
			return true
		case "WARNINGS", "ERRORS", "DIAGNOSTICS":
			if kw == "SHOW" || kw == "GET" {
				return true
			}
		}
	}
	return false
}

// harmless has the words that can come before "(" in a SELECT that does not
// write: keywords, types, and functions of the server. The words of one
// database are not in the list of the other, because there the user can have a
// function with this name.
var harmless = func() map[Dialect]map[string]bool {
	const both = `SELECT DISTINCT ALL FROM JOIN LATERAL ON USING WHERE HAVING BY AS IN VALUES EXISTS ANY SOME AND OR NOT
		LIKE BETWEEN IS CASE WHEN THEN ELSE UNION INTERSECT EXCEPT LIMIT GROUP ROLLUP GROUPING INTERVAL ROW
		NUMERIC DECIMAL CHAR VARCHAR FLOAT TIME TIMESTAMP CAST EXTRACT
		COUNT SUM AVG MIN MAX STDDEV STDDEV_POP STDDEV_SAMP VARIANCE VAR_POP VAR_SAMP BIT_AND BIT_OR
		ROW_NUMBER RANK DENSE_RANK PERCENT_RANK CUME_DIST NTILE LAG LEAD FIRST_VALUE LAST_VALUE NTH_VALUE
		COALESCE NULLIF GREATEST LEAST ABS ROUND CEIL CEILING FLOOR MOD POWER SQRT EXP LN LOG SIGN
		LOWER UPPER LENGTH CHAR_LENGTH OCTET_LENGTH POSITION SUBSTRING SUBSTR LEFT RIGHT TRIM LTRIM RTRIM LPAD RPAD
		REPLACE REPEAT REVERSE CONCAT CONCAT_WS ASCII FORMAT MD5 REGEXP_REPLACE REGEXP_SUBSTR REGEXP_INSTR
		NOW CURRENT_TIME CURRENT_TIMESTAMP LOCALTIME LOCALTIMESTAMP`
	const postgres = `ILIKE OFFSET ARRAY SETS VARYING CHARACTER BIT BPCHAR TIMESTAMPTZ TIMETZ TRUNC RANDOM DIV
		STRING_AGG ARRAY_AGG BOOL_AND BOOL_OR EVERY JSON_AGG JSONB_AGG JSON_OBJECT_AGG JSONB_OBJECT_AGG
		JSON_BUILD_OBJECT JSONB_BUILD_OBJECT JSON_BUILD_ARRAY JSONB_BUILD_ARRAY TO_JSON TO_JSONB ROW_TO_JSON JSONB_PRETTY
		JSON_ARRAY_ELEMENTS JSON_ARRAY_ELEMENTS_TEXT JSONB_ARRAY_ELEMENTS JSONB_ARRAY_ELEMENTS_TEXT JSON_EACH JSONB_EACH
		JSON_EACH_TEXT JSONB_EACH_TEXT JSONB_ARRAY_LENGTH JSONB_OBJECT_KEYS GENERATE_SERIES UNNEST ARRAY_LENGTH
		CARDINALITY ARRAY_POSITION ARRAY_TO_STRING STRING_TO_ARRAY SPLIT_PART REGEXP_MATCH REGEXP_MATCHES
		REGEXP_SPLIT_TO_TABLE REGEXP_SPLIT_TO_ARRAY INITCAP STRPOS BTRIM TO_CHAR TO_DATE TO_TIMESTAMP TO_NUMBER
		DATE_TRUNC DATE_PART DATE_BIN AGE MAKE_DATE MAKE_INTERVAL PG_TYPEOF PG_SIZE_PRETTY PG_TABLE_SIZE
		PG_RELATION_SIZE PG_TOTAL_RELATION_SIZE PG_DATABASE_SIZE`
	const mysql = `DISTINCTROW DIV XOR REGEXP RLIKE BINARY SIGNED UNSIGNED DATETIME NCHAR INDEX KEY PARTITION COLUMNS JSON_TABLE
		IF IFNULL ISNULL GROUP_CONCAT ANY_VALUE JSON_ARRAYAGG JSON_OBJECTAGG JSON_OBJECT JSON_ARRAY JSON_EXTRACT
		JSON_UNQUOTE JSON_LENGTH JSON_CONTAINS JSON_KEYS JSON_VALUE CONVERT TRUNCATE POW RAND CRC32 HEX UNHEX
		LCASE UCASE INSTR LOCATE SUBSTRING_INDEX FIELD FIND_IN_SET ELT REGEXP_LIKE UUID BIN_TO_UUID UUID_TO_BIN
		CURDATE CURTIME UTC_DATE UTC_TIME UTC_TIMESTAMP DATE YEAR QUARTER MONTH WEEK DAY HOUR MINUTE SECOND
		DAYOFWEEK DAYOFMONTH DAYOFYEAR WEEKDAY DAYNAME MONTHNAME LAST_DAY DATE_ADD DATE_SUB ADDDATE SUBDATE DATEDIFF
		TIMEDIFF TIMESTAMPDIFF TIMESTAMPADD DATE_FORMAT STR_TO_DATE UNIX_TIMESTAMP FROM_UNIXTIME DATABASE VERSION`
	set := func(words string) map[string]bool {
		m := map[string]bool{}
		for _, w := range strings.Fields(both + " " + words) {
			m[w] = true
		}
		return m
	}
	return map[Dialect]map[string]bool{Postgres: set(postgres), MySQL: set(mysql)}
}()

// CallsUnknown tells if the statement calls a function that can write. This is
// each function that is not in the list, or that has a schema or quotes.
//
// ponytail: a view, an operator, a cast and "row.function" can also call a
// function that writes. Ask the server for volatile functions if this matters.
func CallsUnknown(d Dialect, stmt string) bool {
	t := tokens(d, stmt)
	for i := range t {
		if strings.HasPrefix(t[i].text, "/*") { // MySQL runs this comment
			return true
		}
		if i == 0 || t[i].text != "(" {
			continue
		}
		c := t[i-1].text[0]
		switch before := word(t, i-1); {
		case c == '"' || c == '`':
			return true
		case !isWord(c) && c != '$': // an operator, or "(" or ","
		case i > 1 && t[i-2].text == ".":
			return true
		case before == "OVER" || before == "FILTER":
			if i < 2 || t[i-2].text != ")" { // a function with this name
				return true
			}
		case !harmless[d][before]:
			return true
		}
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

// ConnName returns the name in a "-- @conn name" line. Only blank lines and
// "--" comment lines can be before it.
func ConnName(src string) (string, bool) {
	for line := range strings.SplitSeq(strings.TrimPrefix(src, bom), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		comment, ok := strings.CutPrefix(line, "--")
		if !ok {
			break
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(comment), "@conn")
		if name := strings.TrimSpace(rest); ok && name != "" && strings.IndexByte(spaces, rest[0]) >= 0 {
			return name, true
		}
	}
	return "", false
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
		if !isWord(s[i]) && s[i] != '$' {
			return false
		}
	}
	return s[0] != '$' && (s[0] < '0' || s[0] > '9')
}
