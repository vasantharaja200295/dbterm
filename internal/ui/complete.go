package ui

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
)

const (
	noneText     = "Nothing to complete"
	completeRows = 8
)

const (
	commonWords = `ALL ALTER ANALYZE AND ANY AS ASC BEGIN BETWEEN BY CASCADE CASE CAST CHECK COLLATE COLUMN
		COMMIT CONSTRAINT CREATE CROSS CURRENT_DATE CURRENT_TIME CURRENT_TIMESTAMP DATABASE DEFAULT DELETE
		DESC DISTINCT DROP ELSE END EXCEPT EXISTS EXPLAIN FALSE FOR FOREIGN FROM FULL GRANT GROUP HAVING IN
		INDEX INNER INSERT INTERSECT INTO IS JOIN KEY LEFT LIKE LIMIT NATURAL NOT NULL OFFSET ON OR ORDER
		OUTER PRIMARY REFERENCES RIGHT ROLLBACK SAVEPOINT SELECT SET TABLE THEN TO TRIGGER TRUE UNION UNIQUE
		UPDATE USING VALUES VIEW WHEN WHERE WINDOW WITH`
	pgWords = `ARRAY CONCURRENTLY CURRENT_USER DO EXTENSION FETCH ILIKE LATERAL LOCALTIME LOCALTIMESTAMP
		MATERIALIZED ONLY RETURNING SCHEMA SEQUENCE SESSION_USER SIMILAR SOME TRUNCATE USER VACUUM VARIADIC`
	mysqlWords = `AUTO_INCREMENT BINARY CALL CHANGE DATABASES DELIMITER DESCRIBE DIV ENGINE FORCE IGNORE
		KEYS MOD MODIFY PARTITION PROCEDURE RANGE REGEXP RENAME REPLACE RLIKE SHOW STRAIGHT_JOIN TABLES
		TRUNCATE USE XOR`
	sqliteWords = `ATTACH AUTOINCREMENT DETACH GLOB IF INDEXED PRAGMA REPLACE RETURNING VACUUM VIRTUAL WITHOUT`
	// These are also reserved in one of the databases.
	otherReserved = `ACCESSIBLE ADD ANALYSE ASENSITIVE ASYMMETRIC AUTHORIZATION BEFORE BIGINT BLOB BOTH CHAR
		CHARACTER CONDITION CONTINUE CONVERT CUBE CUME_DIST CURRENT_CATALOG CURRENT_ROLE CURRENT_SCHEMA CURSOR
		DECIMAL DECLARE DEFERRABLE DELAYED DENSE_RANK DOUBLE DUAL EACH ELSEIF EMPTY ENCLOSED ESCAPED EXCLUDE
		EXIT FILTER FIRST_VALUE FLOAT FREEZE FUNCTION GENERATED GROUPS HIGH_PRIORITY INFILE INITIALLY INOUT INT
		INTEGER INTERVAL ISNULL ITERATE JSON_TABLE KILL LAG LAST_VALUE LEAD LEADING LEAVE LINEAR LINES LOAD LOCK
		LONG LOOP MATCH MAXVALUE NOTNULL NTH_VALUE NTILE NUMERIC OF OPTIMIZE OPTION OUT OUTFILE OVER OVERLAPS
		PERCENT_RANK PLACING PRECISION PURGE RAISE RANK READ REAL RECURSIVE RELEASE REQUIRE RESIGNAL RESTRICT
		RETURN REVOKE ROLLUP ROW ROWS ROW_NUMBER SCHEMAS SENSITIVE SEPARATOR SIGNAL SMALLINT SPATIAL SPECIFIC
		SQL SQLEXCEPTION SQLSTATE SQLWARNING SSL STARTING STORED SYMMETRIC SYSDATE SYSTEM TERMINATED TINYINT
		TRAILING UNDO UNLOCK UNSIGNED USAGE UTC_DATE UTC_TIME UTC_TIMESTAMP VARCHAR VARYING VERBOSE WHILE WRITE
		ZEROFILL`
	// With the lists above, these are all keywords of SQLite, and all reserved
	// words of MySQL 8.4 and PostgreSQL 17. The app writes them with quotes. In
	// the text of the user they can be names, because one of the databases
	// permits that.
	otherQuoted = `ABORT ACTION AFTER ALWAYS BIT BOOLEAN COALESCE COLLATION CONFLICT CURRENT DAY_HOUR DAY_MICROSECOND DAY_MINUTE
		DAY_SECOND DEC DEFERRED DETERMINISTIC DISTINCTROW ESCAPE EXCLUSIVE EXTRACT FAIL FIRST FLOAT4 FLOAT8 FOLLOWING
		FULLTEXT GET GREATEST GROUPING HOUR_MICROSECOND HOUR_MINUTE HOUR_SECOND IMMEDIATE INSENSITIVE INSTEAD INT1 INT2
		INT3 INT4 INT8 IO_AFTER_GTIDS IO_BEFORE_GTIDS JSON JSON_ARRAY JSON_ARRAYAGG JSON_EXISTS JSON_OBJECT
		JSON_OBJECTAGG JSON_QUERY JSON_SCALAR JSON_SERIALIZE JSON_VALUE LAST LEAST LONGBLOB LONGTEXT LOW_PRIORITY
		MEDIUMBLOB MEDIUMINT MEDIUMTEXT MERGE_ACTION MIDDLEINT MINUTE_MICROSECOND MINUTE_SECOND MODIFIES NATIONAL NCHAR
		NO NONE NORMALIZE NOTHING NO_WRITE_TO_BINLOG NULLIF NULLS OPTIMIZER_COSTS OPTIONALLY OTHERS OVERLAY PLAN
		POSITION PRECEDING QUALIFY QUERY READS READ_WRITE REINDEX REPEAT SECOND_MICROSECOND SETOF SQL_BIG_RESULT
		SQL_BUFFER_RESULT SQL_NO_CACHE SQL_CALC_FOUND_ROWS SQL_SMALL_RESULT SUBSTRING SYSTEM_USER TABLESAMPLE TEMP TEMPORARY TIES TIME TIMESTAMP
		TINYBLOB TINYTEXT TRANSACTION TREAT TRIM UNBOUNDED VARBINARY VARCHARACTER XMLATTRIBUTES XMLCONCAT XMLELEMENT
		XMLEXISTS XMLFOREST XMLNAMESPACES XMLPARSE XMLPI XMLROOT XMLSERIALIZE XMLTABLE YEAR_MONTH`
)

// The types and functions that the list offers, in lower case. They have no
// effect on quotes.
const (
	commonNames = `abs avg bigint boolean char coalesce concat count date decimal integer length lower max min
		nullif numeric real replace round row_number smallint sum text time timestamp trim upper varchar`
	pgNames = `array_agg bigserial bytea date_part date_trunc extract gen_random_uuid greatest inet interval json
		json_agg jsonb jsonb_agg jsonb_build_object least now random regexp_replace serial split_part string_agg
		substring timestamptz to_char to_date to_timestamp unnest uuid`
	mysqlNames = `auto_increment blob curdate date_add date_format date_sub datediff datetime double enum float
		greatest group_concat ifnull int json json_extract last_insert_id least longtext mediumtext now str_to_date
		substring tinyint unix_timestamp uuid`
	sqliteNames = `blob changes datetime group_concat ifnull instr json_extract julianday last_insert_rowid printf
		random strftime substr total typeof`
)

// firstWords are the keywords that people use most. They come before the others.
var firstWords = wordSet(`ALTER AND BY CREATE DELETE DROP FROM GROUP INSERT INTO JOIN LEFT LIMIT NOT NULL ORDER
	SELECT SET TABLE UPDATE VALUES WHERE`)

var (
	keywords = map[sqltext.Dialect][]string{
		sqltext.SQLite:   strings.Fields(commonWords + " ADD OVER PARTITION " + sqliteWords + " " + commonNames + " " + sqliteNames),
		sqltext.Postgres: strings.Fields(commonWords + " ADD IF OVER PARTITION " + pgWords + " " + commonNames + " " + pgNames),
		sqltext.MySQL:    strings.Fields(commonWords + " ADD IF OVER " + mysqlWords + " " + commonNames + " " + mysqlNames),
	}
	// reserved words are not names in the text of the user, except with quotes.
	reserved = wordSet(commonWords, pgWords, mysqlWords, sqliteWords, otherReserved)
	// needQuotes is one list for all dialects: quotes that are not necessary do
	// no harm.
	needQuotes = wordSet(commonWords, pgWords, mysqlWords, sqliteWords, otherReserved, otherQuoted)
)

func wordSet(lists ...string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(strings.Join(lists, " ")) {
		out[w] = true
	}
	return out
}

// The kinds of a candidate.
const (
	kindColumn = iota
	kindTable
	kindKeyword
)

type candidate struct {
	name        string // what the typed text must match
	text        string // what an accept puts in the text
	kind, order int
	what        string // the label, if it is not from the kind
}

// quoteName returns the name as the dialect reads it.
func quoteName(d sqltext.Dialect, name string) string {
	plain := name != "" && !needQuotes[strings.ToUpper(name)]
	for i, r := range name {
		switch {
		case r == '_' || unicode.IsLetter(r):
			// PostgreSQL changes a name without quotes to lower case.
			plain = plain && !(d == sqltext.Postgres && unicode.IsUpper(r))
		case i == 0 || !unicode.IsDigit(r):
			plain = false
		}
	}
	if plain {
		return name
	}
	return quoted(nameQuote(d), name)
}

func nameQuote(d sqltext.Dialect) byte {
	if d == sqltext.MySQL {
		return '`'
	}
	return '"'
}

func closingQuote(q byte) string {
	if q == '[' {
		return "]"
	}
	return string(q)
}

func quoted(q byte, name string) string {
	if q == '[' && strings.Contains(name, "]") { // SQLite has no code for "]" there
		q = '"'
	}
	c := closingQuote(q)
	return string(q) + strings.ReplaceAll(name, c, c+c) + c
}

// isNameQuote tells if the byte opens a quoted name.
func isNameQuote(d sqltext.Dialect, c byte) bool {
	return c == '"' && d != sqltext.MySQL || c == '`' && d != sqltext.Postgres || c == '[' && d == sqltext.SQLite
}

// unit is a part of the text that is not a space or a comment.
type unit struct {
	text       string
	start, end int
}

func units(d sqltext.Dialect, src string) []unit {
	var out []unit
	for i := 0; i < len(src); {
		end, blank := sqltext.Scan(d, src, i)
		if !blank {
			out = append(out, unit{src[i:end], i, end})
		}
		i = end
	}
	return out
}

// plainName returns the name of a unit, without quotes. ok is false for a unit
// that is not a name.
func plainName(d sqltext.Dialect, s string) (name string, isQuoted, ok bool) {
	if s == "" {
		return "", false, false
	}
	if isNameQuote(d, s[0]) {
		c := closingQuote(s[0])
		if len(s) < 3 || !strings.HasSuffix(s, c) {
			return "", false, false
		}
		return strings.ReplaceAll(s[1:len(s)-1], c+c, c), true, true
	}
	r, _ := utf8.DecodeRuneInString(s)
	return s, false, (r == '_' || unicode.IsLetter(r)) && !reserved[strings.ToUpper(s)]
}

func wordByte(c byte) bool { return sqltext.IsWord(c) || c == '$' }

// cursorWord finds the part of src that an accept replaces. quote is the quote
// that the user opened, or 0. ok is false in a string or a comment.
func cursorWord(d sqltext.Dialect, src string, offset int) (from, to int, quote byte, ok bool) {
	from, to = offset, offset
	for to < len(src) && wordByte(src[to]) {
		to++
	}
	for i := 0; i < offset; {
		end, blank := sqltext.Scan(d, src, i)
		if end < offset {
			i = end
			continue
		}
		s := src[i:end]
		// A space after an open quote or comment is a part of it.
		longer, _ := sqltext.Scan(d, s+" ", 0)
		open := longer > len(s)
		inside := offset < end || open
		switch c := s[0]; {
		case isNameQuote(d, c):
			if !inside || strings.ContainsAny(src[i:offset], "\r\n") {
				return 0, 0, 0, false
			}
			// An open quote takes the text to the quote that starts a later
			// name. Then a word comes directly after it, and that text stays.
			whole := !open && !strings.ContainsAny(s, "\r\n") && (end == len(src) || !wordByte(src[end])) &&
				(c != '[' || !strings.Contains(s[1:], "["))
			if whole {
				to = end
			} else if to < len(src) && src[to:to+1] == closingQuote(c) {
				to++
			}
			return i, to, c, true
		case strings.HasPrefix(s, "/*") || strings.HasPrefix(s, "--") && (blank || open) || c == '#' && d == sqltext.MySQL:
			if inside {
				return 0, 0, 0, false
			}
		case c == '\'' || c == '"' || c == '$' && strings.Count(s, "$") > 1 || (c == 'E' || c == 'e') && len(s) > 1 && s[1] == '\'':
			if inside {
				return 0, 0, 0, false
			}
		}
		break
	}
	for from > 0 && wordByte(src[from-1]) {
		from--
	}
	return from, to, 0, true
}

// statementUnits returns the units of the statement at the offset.
func statementUnits(d sqltext.Dialect, src string, offset int) []unit {
	ss := sqltext.Split(d, src)
	for i, s := range ss {
		open := s.End == s.Start+len(s.Text) // no delimiter
		if offset < s.End || i == len(ss)-1 && open {
			return units(d, src[s.Start:s.End])
		}
	}
	return nil
}

type tableRef struct {
	schema, name, alias string
	quoted              bool // the name has quotes
}

// tableRefs returns the tables after FROM, JOIN, UPDATE, INTO and TABLE.
func tableRefs(d sqltext.Dialect, us []unit) []tableRef {
	var out []tableRef
	text := func(i int) string {
		if i < len(us) {
			return us[i].text
		}
		return ""
	}
	for i := 0; i < len(us); i++ {
		switch strings.ToUpper(us[i].text) {
		case "FROM", "JOIN", "UPDATE", "INTO", "TABLE":
		default:
			continue
		}
		for {
			name, q, ok := plainName(d, text(i+1))
			if !ok {
				break
			}
			i++
			r := tableRef{name: name, quoted: q}
			if text(i+1) == "." {
				if name, q, ok = plainName(d, text(i+2)); ok {
					r.schema, r.name, r.quoted = r.name, name, q
					i += 2
				}
			}
			if strings.EqualFold(text(i+1), "AS") {
				i++
			}
			if alias, _, ok := plainName(d, text(i+1)); ok {
				r.alias = alias
				i++
			}
			out = append(out, r)
			if text(i+1) != "," {
				break
			}
			i++
		}
	}
	return out
}

// findTable returns the table that the name means, or false.
func findTable(d sqltext.Dialect, tables []db.Table, r tableRef) (db.Table, bool) {
	var found db.Table
	ok := false
	for _, t := range tables {
		same := strings.EqualFold(t.Name, r.name)
		if d == sqltext.Postgres {
			name := r.name
			if !r.quoted {
				name = strings.ToLower(name)
			}
			same = t.Name == name && (r.schema == "" || strings.EqualFold(t.Schema, r.schema))
		}
		if same && (!ok || t.Schema == "public") {
			found, ok = t, true
		}
	}
	return found, ok
}

// suggestion is what the app offers at the cursor.
type suggestion struct {
	from, to int // an accept replaces src[from:to]
	items    []candidate
	need     []db.Table // the tables whose columns are part of the items
}

// suggest finds the names and keywords for the cursor. The columns of the
// tables can be empty; need tells which of them it wants.
func suggest(d sqltext.Dialect, src string, offset int, tables []db.Table) suggestion {
	from, to, quote, ok := cursorWord(d, src, offset)
	if !ok {
		return suggestion{}
	}
	prefix := src[from:offset]
	if quote != 0 {
		c := closingQuote(quote)
		prefix = strings.ReplaceAll(prefix[1:], c+c, c)
	}
	// The statement without the word at the cursor: an open quote there would
	// take the rest of the text.
	rest := src[:from] + " " + src[to:]
	us := statementUnits(d, rest, from)
	refs := tableRefs(d, us)

	var qualifier []tableRef // the names before the "."
	before := units(d, src[:from])
	dot := len(before) - 1
	qualified := dot >= 0 && before[dot].text == "." && before[dot].end == from
	for i := dot; qualified && i > 0 && before[i].text == "." && before[i-1].end == before[i].start && len(qualifier) < 2; i -= 2 {
		name, q, ok := plainName(d, before[i-1].text)
		if !ok {
			break
		}
		qualifier = append([]tableRef{{name: name, quoted: q}}, qualifier...)
	}

	s := suggestion{from: from, to: to}
	tablePosition := false
	if dot >= 0 {
		switch strings.ToUpper(before[dot].text) {
		case "FROM", "JOIN", "UPDATE", "INTO", "TABLE":
			tablePosition = true
		}
	}
	add := func(name, text string, kind int) {
		order := kind
		switch {
		case kind == kindKeyword && !firstWords[name]:
			order++
		case tablePosition && kind != kindKeyword:
			order = 1 - kind // the tables come before the columns
		}
		s.items = append(s.items, candidate{name: name, text: text, kind: kind, order: order})
	}
	written := func(name string) string {
		if quote != 0 {
			return quoted(quote, name)
		}
		return quoteName(d, name)
	}
	columns := func(r tableRef) bool {
		t, ok := findTable(d, tables, r)
		if !ok || slices.ContainsFunc(s.need, func(n db.Table) bool { return n.Schema == t.Schema && n.Name == t.Name }) {
			return ok
		}
		s.need = append(s.need, t)
		for _, c := range t.Columns {
			add(c.Name, written(c.Name), kindColumn)
		}
		return true
	}

	switch {
	case qualified && len(qualifier) == 0:
	case len(qualifier) == 2:
		r := qualifier[1]
		r.schema = qualifier[0].name
		columns(r)
	case len(qualifier) == 1:
		q := qualifier[0]
		i := slices.IndexFunc(refs, func(r tableRef) bool { return strings.EqualFold(r.alias, q.name) })
		if i < 0 {
			i = slices.IndexFunc(refs, func(r tableRef) bool { return r.alias == "" && strings.EqualFold(r.name, q.name) })
		}
		switch {
		case i >= 0 && columns(refs[i]): // "schema." is also a ref
		case i < 0 && columns(q):
		case d == sqltext.Postgres:
			for _, t := range tables {
				if strings.EqualFold(t.Schema, q.name) {
					add(t.Name, written(t.Name), kindTable)
				}
			}
		}
	default:
		for _, r := range refs {
			columns(r)
		}
		for _, t := range tables {
			text := written(t.Name)
			if t.Schema != "" && t.Schema != "public" {
				text = written(t.Schema) + "." + text
			}
			add(t.Name, text, kindTable)
		}
		if quote == 0 {
			for _, k := range keywords[d] {
				add(k, k, kindKeyword)
			}
		}
	}

	// The names that start with the typed text come first. A name can also
	// contain it.
	want := strings.ToLower(prefix)
	starts := func(c candidate) bool { return strings.HasPrefix(strings.ToLower(c.name), want) }
	s.items = slices.DeleteFunc(s.items, func(c candidate) bool {
		return !starts(c) && (c.kind == kindKeyword || !strings.Contains(strings.ToLower(c.name), want))
	})
	rank := func(c candidate) int {
		if starts(c) {
			return 0
		}
		return 1
	}
	slices.SortFunc(s.items, func(x, y candidate) int {
		return cmp.Or(rank(x)-rank(y), x.order-y.order,
			strings.Compare(strings.ToLower(x.name), strings.ToLower(y.name)), strings.Compare(x.text, y.text))
	})
	seen := map[string]bool{}
	s.items = slices.DeleteFunc(s.items, func(c candidate) bool {
		had := seen[c.text]
		seen[c.text] = true
		return had
	})
	return s
}

// label tells the user what the item is.
func (c candidate) label() string {
	switch {
	case c.what != "":
		return c.what
	case c.kind == kindColumn:
		return "column"
	case c.kind == kindTable:
		return "table"
	case typeWords[strings.ToUpper(c.text)]:
		return "type"
	case c.text == strings.ToLower(c.text): // the names of the functions
		return "function"
	}
	return "keyword"
}

// completion is the open list. It belongs to one text, cursor and connection.
type completion struct {
	list
	tab      *tab
	text     string
	offset   int
	conn     string
	state    *connState
	from, to int
	items    []candidate
	loading  bool
	auto     bool // the app opened the list, not the user
	moved    bool // the user selected an item with an arrow
}

// autoLetters is the number of typed letters that open the list.
const autoLetters = 2

// autoComplete opens the list after a typed letter, or after the "." of a name.
func (a *App) autoComplete(m tea.KeyPressMsg) tea.Cmd {
	t := a.textTab()
	if t == nil {
		return nil
	}
	if m.Text == "" || !filters(m) { // the next word, a new line or a move
		a.quietWord = false
		return nil
	}
	if a.quietWord || t.ta.HasSelection() {
		return nil
	}
	return a.fill(&completion{tab: t, text: t.Text(), offset: t.Offset(), auto: true}, false)
}

// wanted tells if the list of the app has something for the user: a name that is
// longer than the typed text.
func (c *completion) wanted() bool {
	typed := c.text[c.from:c.offset]
	if len(typed) < autoLetters && !strings.HasSuffix(c.text[:c.from], ".") {
		return false
	}
	return len(c.items) > 1 || c.loading || len(c.items) == 1 && !strings.EqualFold(c.items[0].text, typed)
}

// typedFull tells if the typed text is already one of the names. It must stay
// when the user presses enter at the end of the line.
func (c *completion) typedFull() bool {
	return slices.ContainsFunc(c.items, func(i candidate) bool {
		return strings.EqualFold(i.text, c.text[c.from:c.offset])
	})
}

// openComplete handles ctrl+space. It never opens a connection.
func (a *App) openComplete() tea.Cmd {
	t := a.textTab()
	if t == nil {
		return nil
	}
	t.ta.ClearSelection()
	t.shown = nil
	return a.fill(&completion{tab: t, text: t.Text(), offset: t.Offset()}, true)
}

// fill sets the items of the list and shows it. It returns the command that
// loads the missing columns. retry also loads the columns that failed before.
func (a *App) fill(c *completion, retry bool) tea.Cmd {
	name := a.textConn()
	conn, _ := a.lookup(name)
	d := textDialect(conn, c.tab)
	c.conn, c.state = name, a.conns[name]

	var tables []db.Table
	if s := c.state; s != nil && d == dialectOf(conn) {
		tables = slices.Clone(s.schema.tables)
		for i := range tables {
			if detail := s.schema.details[tableKey(tables[i])]; detail != nil {
				tables[i].Columns = detail.table.Columns
			}
		}
	}
	var found suggestion
	if d == sqltext.Mongo {
		found = a.suggestScript(c, tables)
	} else {
		found = suggest(d, c.text, c.offset, tables)
	}
	var cmds []tea.Cmd
	c.loading = false
	for _, t := range found.need {
		detail := c.state.schema.details[tableKey(t)]
		if c.state.source() != nil && (detail == nil || retry && detail.err != "") {
			cmds = append(cmds, a.loadDetail(name, tableKey(t), t.Schema, t.Name))
			detail = c.state.schema.details[tableKey(t)]
		}
		c.loading = c.loading || detail != nil && detail.loading
	}

	// The selected item stays selected, so that enter accepts what the user saw.
	selected := ""
	if c.cursor < len(c.items) {
		selected = c.items[c.cursor].text
	}
	c.from, c.to, c.items = found.from, found.to, found.items
	c.cursor = max(slices.IndexFunc(c.items, func(i candidate) bool { return i.text == selected }), 0)
	a.comp = c
	if c.auto && !c.wanted() {
		a.comp = nil
	} else if len(c.items) == 0 && !c.loading {
		a.comp = nil
		a.msg = noneText
	}
	return tea.Batch(cmds...)
}

// compValid tells if the list still belongs to what is on the screen.
func (a *App) compValid() bool {
	c := a.comp
	return !a.quitting && a.textTab() == c.tab &&
		c.tab.Offset() == c.offset && c.tab.Text() == c.text &&
		a.textConn() == c.conn && a.conns[c.conn] == c.state
}

// checkComplete closes or updates the list after a message.
func (a *App) checkComplete(msg tea.Msg) tea.Cmd {
	if a.comp == nil {
		return nil
	}
	switch msg.(type) {
	case tea.PasteMsg, tea.MouseMsg, clipMsg:
		a.comp = nil
		return nil
	}
	if !a.compValid() {
		a.comp = nil
		return nil
	}
	switch msg.(type) {
	case detailMsg, tablesMsg: // a late answer
		return a.fill(a.comp, false)
	}
	return nil
}

// filters tells if the key changes the typed name.
func filters(m tea.KeyPressMsg) bool {
	return m.String() == "backspace" || m.Text != "" && !strings.ContainsFunc(m.Text, func(r rune) bool {
		return r != '_' && r != '$' && r != '.' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// compKey handles a key while the list is open. done is false if the key has
// more work: the list is closed then.
func (a *App) compKey(m tea.KeyPressMsg) (cmd tea.Cmd, done bool) {
	c := a.comp
	if !a.compValid() {
		a.comp = nil
		return nil, false
	}
	switch k := m.String(); {
	case k == "up" || k == "down":
		c.key(k, len(c.items), completeRows)
		c.moved = true
		return nil, true
	// enter makes a new line after a full name that the user typed.
	case (k == "tab" || k == "enter" && (!c.auto || c.moved || !c.typedFull())) && len(c.items) > 0:
		a.comp = nil
		a.msg = c.tab.replace(c.from, c.to, c.items[c.cursor].text)
		return nil, true
	case k == "esc":
		a.comp, a.quietWord = nil, true
		return nil, true
	case filters(m):
		cmd = a.textKey(m)
		c.text, c.offset, c.list, c.items, c.moved = c.tab.Text(), c.tab.Offset(), list{}, nil, false
		return tea.Batch(cmd, a.fill(c, true)), true
	}
	a.comp = nil
	return nil, false
}

// popup draws the list at the cursor, over the lines of the screen.
func (a *App) popup(lines []string) {
	c := a.comp
	if c.auto && len(c.items) == 0 { // only "Loading…"
		return
	}
	area := c.tab.ta // a copy, to read the place of the cursor
	area.SetVirtualCursor(false)
	cursor := area.Cursor()
	if cursor == nil {
		return
	}
	text := a.textAt
	x, y := text.x+c.tab.gutter()+cursor.X, text.y+cursor.Y

	w := 20
	for _, item := range c.items {
		w = max(w, widths.StringWidth(cleanCell(head(item.text, 40)))+5+len("function"))
	}
	w = min(w, 54)
	h := max(min(len(c.items), completeRows), 1)
	rows := c.view(len(c.items), w-2, h, true, func(i int) string {
		kind := c.items[i].label()
		return " " + fit(c.items[i].text, w-5-len(kind)) + " " + paint(th.muted, kind)
	})
	title := "tab/enter"
	if c.loading {
		if len(rows) == 0 {
			rows = []string{fit(" Loading…", w-2)}
		} else {
			title += "  loading…"
		}
	}
	box := frame(title, w, h+2, true, rows)
	top := y + 1
	if top+len(box) > len(lines)-2 { // the legend and the status line
		top = max(y-len(box), 0)
	}
	x = max(min(x, a.width-w), 0)
	overlay(lines, box, x, top, w)
	a.zone(rect{x + 1, top + 1, w - 2, len(rows)}, func(_, y int) tea.Cmd {
		if c.top+y < len(c.items) {
			c.cursor = c.top + y
			return a.key(keyPress("tab"))
		}
		return nil
	}, nil)
}
