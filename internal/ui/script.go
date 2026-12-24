package ui

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"dbterm/internal/db"
)

var scriptWords = wordSet(`async await break case catch class const continue default delete do else extends false finally for
	function if in instanceof let new null of return super switch this throw true try typeof undefined use var void while
	yield show`)

var scriptTypes = wordSet(`Array BinData Boolean Code DBRef Date Decimal128 Double EJSON ISODate Int32 JSON Long Map Math MaxKey MinKey
	Number NumberDecimal NumberInt NumberLong Object ObjectId Promise RegExp Set String Symbol Timestamp UUID`)

// classifyScript is classify for the MongoDB shell.
func classifyScript(text string, out []class) {
	last := byte(0) // the last byte that is not a space, for "/"
	for i := 0; i < len(text); {
		c, end, rest := classOperator, i+1, text[i:]
		switch b := text[i]; {
		case strings.IndexByte(" \t\r\n", b) >= 0:
			i++
			continue
		case strings.HasPrefix(rest, "//"):
			c, end = classComment, len(text)
			if n := strings.IndexByte(rest, '\n'); n >= 0 {
				end = i + n
			}
			if strings.HasPrefix(strings.TrimSpace(text[i+2:end]), "@conn ") {
				c = classConn
			}
		case strings.HasPrefix(rest, "/*"):
			c, end = classComment, len(text)
			if n := strings.Index(rest[2:], "*/"); n >= 0 {
				end = i + n + 4
			}
		case b == '"' || b == '\'' || b == '`' || b == '/' && (last == 0 || strings.IndexByte("(,=:[!&|?{};+", last) >= 0):
			c = classString
			for end < len(text) && text[end] != b && (text[end] != '\n' || b == '`') {
				if text[end] == '\\' {
					end++
				}
				end++
			}
			end = min(end+1, len(text))
			if b != '/' && b != '`' && strings.HasPrefix(strings.TrimLeft(text[end:], " \t"), ":") {
				c = className
			}
		case b >= '0' && b <= '9':
			for end < len(text) && (wordByte(text[end]) || text[end] == '.') {
				end++
			}
			c = classNumber
		case wordByte(b):
			for end < len(text) && wordByte(text[end]) {
				end++
			}
			word, next := text[i:end], strings.TrimLeft(text[end:], " \t")
			switch {
			case strings.HasPrefix(next, ":") && last != '?':
				if c = className; word[0] == '$' {
					c = classKeyword
				}
			case scriptWords[word]:
				c = classKeyword
			case scriptTypes[word]:
				c = classType
			case strings.HasPrefix(next, "("):
				c = classFunction
			default:
				c = classNone
			}
		}
		setClass(out[i:end], c)
		if c != classComment && c != classConn {
			last = text[end-1]
		}
		i = end
	}
}

// The names that the list offers in the shell and in a query.
const (
	dbFunctions = `adminCommand aggregate createCollection createUser createView currentOp dropDatabase dropUser
		getCollection getCollectionInfos getCollectionNames getName getSiblingDB getUsers hello hostInfo killOp
		runCommand serverStatus setProfilingLevel stats version`
	collFunctions = `aggregate bulkWrite countDocuments createIndex createIndexes dataSize deleteMany deleteOne distinct drop
		dropIndex dropIndexes estimatedDocumentCount explain find findOne findOneAndDelete findOneAndReplace
		findOneAndUpdate getIndexes hideIndex insertMany insertOne isCapped latencyStats renameCollection replaceOne
		stats storageSize totalIndexSize totalSize unhideIndex updateMany updateOne validate`
	cursorFunctions = `allowDiskUse batchSize collation comment count explain forEach hasNext hint limit map maxTimeMS next
		projection skip sort toArray`
	shellNames = `BinData Code Date Decimal128 Double EJSON ISODate Int32 Long MaxKey MinKey ObjectId Timestamp UUID console
		const db false function let new null print printjson show true use var`
	queryOperators = `$all $and $bitsAllClear $bitsAllSet $bitsAnyClear $bitsAnySet $elemMatch $eq $exists $expr $geoIntersects
		$geoWithin $gt $gte $in $jsonSchema $lt $lte $mod $ne $near $nearSphere $nin $nor $not $or $regex $size $text $type $where`
	updateOperators = `$addToSet $bit $currentDate $each $inc $max $min $mul $pop $position $pull $pullAll $push $rename $set
		$setOnInsert $slice $sort $unset`
	expressionOperators = `$abs $accumulator $add $anyElementTrue $arrayElemAt $arrayToObject $avg $bottom $bottomN $ceil $cmp $concat
		$concatArrays $cond $convert $count $dateAdd $dateDiff $dateFromParts $dateFromString $dateSubtract $dateToParts
		$dateToString $dateTrunc $dayOfMonth $dayOfWeek $dayOfYear $denseRank $divide $exp $filter $first $firstN $floor
		$function $getField $hour $ifNull $indexOfArray $isArray $isNumber $last $lastN $let $literal $ln $log $map $maxN
		$median $mergeObjects $millisecond $minN $minute $month $multiply $objectToArray $percentile $pow $rand $range $rank
		$reduce $regexFind $regexFindAll $regexMatch $replaceAll $replaceOne $reverseArray $round $second $setDifference
		$setField $setIntersection $setIsSubset $setUnion $shift $sortArray $split $sqrt $stdDevPop $stdDevSamp $strLenCP
		$substrCP $subtract $sum $switch $toBool $toDate $toDecimal $toDouble $toInt $toLong $toLower $toObjectId $toString
		$toUpper $top $topN $trim $trunc $week $year $zip`
)

var collectionBefore = regexp.MustCompile(`\bdb(?:\.getSiblingDB\(\s*["']([^"']+)["']\s*\))?(?:\.getCollection\(\s*["']([^"']+)["']\s*\)|\.([A-Za-z_][\w$]*)|\[\s*["']([^"']+)["']\s*\])`)

// suggestScript is suggest for the shell and for the texts of a collection.
func (a *App) suggestScript(c *completion, tables []db.Table) suggestion {
	src, offset := c.text, c.offset
	from := offset
	for from > 0 && (wordByte(src[from-1]) || src[from-1] == '.') {
		from--
	}
	to := offset
	for to < len(src) && wordByte(src[to]) {
		to++
	}
	quote := byte(0)
	if from > 0 && (src[from-1] == '"' || src[from-1] == '\'') {
		quote = src[from-1]
	}
	prefix := src[from:offset]
	var s suggestion
	database, coll := "", ""
	if c.state != nil && c.state.mg != nil {
		database = c.state.mg.Place()
	}
	add := func(names, what string, order int) {
		for name := range strings.FieldsSeq(names) {
			s.items = append(s.items, candidate{name: name, text: name, kind: kindKeyword, order: order, what: what})
		}
	}
	p, _ := a.pane().(*collPane)
	if a.dialog != nil && a.dialog.edit != nil {
		p = a.dialog.edit.pane
	} else if a.dialog != nil && a.dialog.sheet != nil {
		p = a.dialog.sheet.pane
	}
	inShell := p == nil && a.dialog == nil
	if inShell {
		// "db." and what comes after it are functions and collections.
		if head, name := src[:from], prefix; quote == 0 {
			dot := strings.LastIndexByte(name, '.')
			before := head
			if dot >= 0 {
				before += name[:dot]
			}
			switch {
			case dot < 0:
			case before == "db" || strings.HasSuffix(before, "db") && !wordByte(byteAt(before, len(before)-3)) || strings.HasSuffix(strings.TrimRight(before, " "), ")") && siblingAtEnd.MatchString(before):
				if m := siblingAtEnd.FindStringSubmatch(before); m != nil {
					database = m[1]
				}
				from += dot + 1
				for _, t := range tables {
					if t.Schema != database || t.Name == "" {
						continue
					}
					text := t.Name
					if !scriptName.MatchString(text) {
						text = `getCollection("` + strings.ReplaceAll(text, `"`, `\"`) + `")`
					}
					s.items = append(s.items, candidate{name: t.Name, text: text, kind: kindTable, what: "collection"})
				}
				add(dbFunctions, "function", 1)
				return rankNames(s, src, from, to, offset)
			default:
				from += dot + 1
				if m := collectionBefore.FindStringIndex(before); m != nil && lastMatchEnds(before) {
					add(collFunctions, "function", 0)
				} else {
					add(cursorFunctions, "function", 0)
				}
				return rankNames(s, src, from, to, offset)
			}
		}
		// The fields are from the last collection before the cursor.
		if all := collectionBefore.FindAllStringSubmatch(src[:from], -1); len(all) > 0 {
			m := all[len(all)-1]
			database, coll = cmp.Or(m[1], database), cmp.Or(m[2], m[3], m[4])
		}
	} else if p != nil {
		database, coll = p.database, p.coll
	}
	dollar := strings.HasPrefix(prefix, "$")
	for _, t := range tables {
		if t.Schema != database || t.Name != coll || coll == "" {
			continue
		}
		s.need = append(s.need, t)
		for _, col := range t.Columns {
			name := col.Name
			text := name
			if quote == 0 && !scriptName.MatchString(name) {
				text = `"` + strings.ReplaceAll(name, `"`, `\"`) + `"`
			}
			s.items = append(s.items, candidate{name: name, text: text, what: "field"})
			if quote != 0 && dollar { // "$total" in an expression
				s.items = append(s.items, candidate{name: "$" + name, text: "$" + name, what: "field"})
			}
		}
	}
	if quote == 0 {
		add(queryOperators, "operator", 1)
		if inShell {
			add(updateOperators, "operator", 2)
			add(shellNames, "keyword", 1)
		} else {
			add("ISODate ObjectId Long Decimal128 UUID true false null", "keyword", 2)
		}
		if a.dialog != nil || inShell {
			add(updateOperators+" "+expressionOperators, "operator", 3)
			for _, st := range stageKinds {
				add(st.name, "stage", 2)
			}
		}
	}
	return rankNames(s, src, from, to, offset)
}

var (
	siblingAtEnd = regexp.MustCompile(`\bdb\.getSiblingDB\(\s*["']([^"']+)["']\s*\)$`)
	scriptName   = regexp.MustCompile(`^[A-Za-z_][\w$]*$`)
)

func byteAt(s string, i int) byte {
	if i < 0 {
		return ' '
	}
	return s[i]
}

// lastMatchEnds tells if the text ends with a collection such as db.orders.
func lastMatchEnds(s string) bool {
	all := collectionBefore.FindAllStringIndex(s, -1)
	return len(all) > 0 && all[len(all)-1][1] == len(s)
}

// rankNames sorts the names, and removes the ones that do not match.
func rankNames(s suggestion, src string, from, to, offset int) suggestion {
	s.from, s.to = from, to
	want := strings.ToLower(src[from:offset])
	rank := func(c candidate) int {
		name := strings.ToLower(c.name)
		switch {
		case strings.HasPrefix(name, want), want != "" && strings.HasPrefix(name, "$"+want):
			return 0
		case strings.Contains(name, want) && c.what != "keyword":
			return 1
		}
		return 2
	}
	seen := map[string]bool{}
	s.items = slices.DeleteFunc(s.items, func(c candidate) bool {
		had := seen[c.text]
		seen[c.text] = true
		return had || rank(c) == 2
	})
	slices.SortStableFunc(s.items, func(x, y candidate) int {
		return cmp.Or(rank(x)-rank(y), x.order-y.order, strings.Compare(strings.ToLower(x.name), strings.ToLower(y.name)))
	})
	return s
}

// colored gives a text of the shell its colors, in w columns. The text is one
// line.
func colored(text string, w int) string {
	text = cleanCell(head(text, w))
	classes := make([]class, len(text))
	classifyScript(text, classes)
	var b strings.Builder
	last := classNone
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		if classes[i] != last {
			b.WriteString(reset + th.syntax[classes[i]])
			last = classes[i]
		}
		b.WriteString(text[i : i+size])
		i += size
	}
	return fitMark(b.String()+reset, w)
}

// shortCount writes a number in few columns, for example 12 k.
func shortCount(n int64) string {
	for _, u := range []struct {
		size int64
		name string
	}{{1e9, " G"}, {1e6, " M"}, {1e4, " k"}} {
		if n >= u.size {
			if u.size == 1e4 {
				return groups(n/1000) + " k"
			}
			return groups(n/u.size) + u.name
		}
	}
	return groups(n)
}

// groups writes a number with spaces between the thousands.
func groups(n int64) string {
	if n < 0 {
		return "-" + groups(-n)
	}
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + " " + s[i:]
	}
	return s
}

// bytesText writes a size.
func bytesText(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f, i := float64(n), 0
	for f >= 1024 && i < len(units)-1 {
		f, i = f/1024, i+1
	}
	if i == 0 || f >= 100 {
		return groups(int64(f+0.5)) + " " + units[i]
	}
	return strings.TrimSuffix(strconv.FormatFloat(f, 'f', 1, 64), ".0") + " " + units[i]
}
