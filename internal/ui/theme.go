package ui

import (
	"fmt"
	"os"
	"strings"

	"dbterm/internal/sqltext"
)

const (
	bold    = "\x1b[1m"
	dim     = "\x1b[2m"
	reverse = "\x1b[7m"
	strike  = "\x1b[9m"
	reset   = "\x1b[m"
)

// theme has the style codes of the screen.
type theme struct {
	accent, border, muted string
	ok, warn, bad         string
	bar, button           string // the top bar and the input lines; the buttons of a dialog
	status, statusWarn    string // the last line
	tabOn, tabOff         string
	barEdge, statusEdge   string // the colors of the bars, for half a row
	warnEdge              string
	chip                  string // a key in the legend
	selected, selectedOff string // a row of a list, with and without the focus
	header, row           string // the grid
	marked                string // selected text
	lineNo, lineNoOn      string
	folder, file, table   string
	view, column, key     string
	syntax                [classCount]string
}

func fg(rgb int) string { return color(38, rgb) }
func bg(rgb int) string { return color(48, rgb) }
func color(kind, rgb int) string {
	return fmt.Sprintf("\x1b[%d;2;%d;%d;%dm", kind, rgb>>16&255, rgb>>8&255, rgb&255)
}

var dark = theme{
	accent: fg(0x56b6c2), border: fg(0x4b5263), muted: fg(0x7f848e),
	ok: fg(0x98c379), warn: fg(0xe5c07b), bad: fg(0xe06c75),
	bar: bg(0x2c313a) + fg(0xd7dae0), button: bg(0x3e4451) + fg(0xd7dae0),
	barEdge: fg(0x2c313a), statusEdge: fg(0x2b5b84), warnEdge: fg(0xb5651d),
	status: bg(0x2b5b84) + fg(0xffffff), statusWarn: bg(0xb5651d) + fg(0xffffff),
	tabOn: bg(0x3e4451) + fg(0xffffff) + bold, tabOff: bg(0x21252b) + fg(0x9da5b4),
	chip:     fg(0x56b6c2) + bold,
	selected: bg(0x2b5b84) + fg(0xffffff) + bold, selectedOff: bg(0x3e4451) + fg(0xffffff),
	header: bg(0x2c313a) + fg(0x61afef) + bold, row: bg(0x2c313a),
	marked: bg(0x3a5a8c) + fg(0xffffff),
	lineNo: fg(0x5c6370), lineNoOn: fg(0xe5c07b) + bold,
	folder: fg(0xe5c07b), file: fg(0x61afef), table: fg(0x98c379),
	view: fg(0xc678dd), column: fg(0x7f848e), key: fg(0xe5c07b),
	syntax: [classCount]string{classKeyword: fg(0xc678dd) + bold, classType: fg(0xe5c07b), classFunction: fg(0x61afef),
		classString: fg(0x98c379), classNumber: fg(0xd19a66), classComment: fg(0x7f848e), className: fg(0xe06c75),
		classOperator: fg(0x56b6c2), classConn: fg(0x56b6c2) + bold},
}

var light = theme{
	accent: fg(0x0184bc), border: fg(0xb0b4ba), muted: fg(0x8a8d94),
	ok: fg(0x3f8a3d), warn: fg(0xa86a00), bad: fg(0xd1383d),
	bar: bg(0xe4e6ea) + fg(0x383a42), button: bg(0xd2d6dc) + fg(0x26282e),
	barEdge: fg(0xe4e6ea), statusEdge: fg(0x0184bc), warnEdge: fg(0xb5651d),
	status: bg(0x0184bc) + fg(0xffffff), statusWarn: bg(0xb5651d) + fg(0xffffff),
	tabOn: bg(0xc8ccd4) + fg(0x101114) + bold, tabOff: bg(0xeceef1) + fg(0x5b5e66),
	chip:     fg(0x00628c) + bold,
	selected: bg(0x0184bc) + fg(0xffffff) + bold, selectedOff: bg(0xd2d6dc) + fg(0x101114),
	header: bg(0xe4e6ea) + fg(0x2f5fd0) + bold, row: bg(0xeceef1),
	marked: bg(0xadd0f5) + fg(0x101114),
	lineNo: fg(0xa0a4ab), lineNoOn: fg(0xa86a00) + bold,
	folder: fg(0xa86a00), file: fg(0x2f5fd0), table: fg(0x3f8a3d),
	view: fg(0xa626a4), column: fg(0x8a8d94), key: fg(0xa86a00),
	syntax: [classCount]string{classKeyword: fg(0xa626a4) + bold, classType: fg(0xa86a00), classFunction: fg(0x2f5fd0),
		classString: fg(0x3f8a3d), classNumber: fg(0x986801), classComment: fg(0x8a8d94), className: fg(0xc4342b),
		classOperator: fg(0x0184bc), classConn: fg(0x0184bc) + bold},
}

// th is the theme of the terminal. The app changes it if the terminal reports a
// light background.
var th = &dark

// iconSet has the pictures. Each one ends with a space, or is empty.
type iconSet struct {
	app, workspace, run, runFile, stop, save, add, conn, history, help, export string
	schema, group, table, view, column, key, index, link                       string
	folder, folderOpen, file, refresh, results, disconnect, commit, rollBack   string
}

// The pictures are from Font Awesome in each Nerd Font.
var nerdIcons = iconSet{
	app: "\uf1c0 ", workspace: "\uf07c ", run: "\uf04b ", runFile: "\uf0e7 ", stop: "\uf04d ", save: "\uf0c7 ",
	add: "\uf067 ", conn: "\uf1e6 ", history: "\uf1da ", help: "\uf059 ", export: "\uf019 ",
	schema: "\uf0e8 ", group: "\uf07b ", table: "\uf0ce ", view: "\uf06e ", column: "\uf0db ", key: "\uf084 ",
	index: "\uf0e7 ", link: "\uf0c1 ",
	folder: "\uf07b ", folderOpen: "\uf07c ", file: "\uf1c9 ", refresh: "\uf021 ", results: "\uf0ce ", disconnect: "\uf011 ",
	commit: "\uf00c ", rollBack: "\uf0e2 ",
}

// icons is empty with DBTERM_ICONS=off, for a terminal without a Nerd Font.
var icons = func() iconSet {
	if os.Getenv("DBTERM_ICONS") == "off" {
		return iconSet{refresh: "↻ ", add: "+ ", disconnect: "⏻ "}
	}
	return nerdIcons
}()

// paint gives s a style. s has no style of its own.
func paint(style, s string) string { return style + s + reset }

func setTheme(isDark bool) {
	th = &light
	if isDark {
		th = &dark
	}
}

// class is the kind of a part of the SQL text.
type class byte

const (
	classNone class = iota
	classKeyword
	classType
	classFunction
	classString
	classNumber
	classComment
	className // a name in quotes
	classOperator
	classConn // a "@conn" comment
	classCount
)

var typeWords = wordSet(`BIGINT BIGSERIAL BINARY BIT BLOB BOOL BOOLEAN BYTEA CHAR CHARACTER CIDR CLOB DATE DATETIME DEC
	DECIMAL DOUBLE ENUM FLOAT FLOAT4 FLOAT8 GEOMETRY INET INT INT2 INT4 INT8 INTEGER INTERVAL JSON JSONB LONGBLOB LONGTEXT
	MEDIUMINT MEDIUMTEXT MONEY NUMERIC NVARCHAR POINT REAL SERIAL SMALLINT TEXT TIME TIMESTAMP TIMESTAMPTZ TINYINT
	TINYTEXT UUID VARBINARY VARCHAR VARYING XML YEAR`)

// classify returns the class of each byte of the text.
func classify(d sqltext.Dialect, text string) []class {
	out := make([]class, len(text))
	classifyPart(d, text, out)
	return out
}

func classifyPart(d sqltext.Dialect, text string, out []class) {
	for i := 0; i < len(text); {
		end, blank := sqltext.Scan(d, text, i)
		s := text[i:end]
		c := classNone
		switch first := s[0]; {
		case blank && (first == ' ' || first == '\t' || first == '\n' || first == '\r'):
		case blank:
			c = classComment
			if name, err := sqltext.ConnName(s); name != "" && err == nil {
				c = classConn
			}
		case first == '\'':
			c = classString
		case first == '"' || first == '`' || first == '[' && len(s) > 1:
			c = className
		case first == '$' && len(s) > 1: // the body of a function is SQL
			tag := strings.IndexByte(s[1:], '$') + 2
			if len(s) >= 2*tag && s[:tag] == s[len(s)-tag:] {
				setClass(out[i:end], classString)
				inner := out[i+tag : end-tag]
				setClass(inner, classNone)
				classifyPart(d, s[tag:len(s)-tag], inner)
				i = end
				continue
			}
			if c = classString; tag == 1 { // $1
				c = classNumber
			}
		case first >= '0' && first <= '9':
			c = classNumber
		case sqltext.IsWord(first):
			c = wordClass(d, text, s, end)
		default:
			c = classOperator
		}
		setClass(out[i:end], c)
		i = end
	}
}

// wordClass returns the class of the word s, which ends at end.
func wordClass(d sqltext.Dialect, text, s string, end int) class {
	if s[len(s)-1] == '\'' { // E'text' and X'00'
		return classString
	}
	up := strings.ToUpper(s)
	next := byte(0)
	for j := end; j < len(text); j++ {
		if next = text[j]; next != ' ' {
			break
		}
	}
	switch {
	case typeWords[up]:
		return classType
	case keywordSet[d][up]:
		return classKeyword
	case next == '(':
		return classFunction
	case reserved[up]:
		return classKeyword
	}
	return classNone
}

var keywordSet = func() map[sqltext.Dialect]map[string]bool {
	out := map[sqltext.Dialect]map[string]bool{}
	for d, words := range keywords {
		out[d] = map[string]bool{}
		for _, w := range words {
			out[d][w] = true
		}
	}
	return out
}()

func setClass(out []class, c class) {
	for i := range out {
		out[i] = c
	}
}
