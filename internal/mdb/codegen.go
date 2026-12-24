package mdb

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// language tells how a language writes documents.
type language struct {
	name                        string
	open, sep, end, empty       string // of a document
	pair                        func(key, value string) string
	listOpen, listEnd           string
	null, yes, no               string
	quote                       func(string) string
	id, date, long, dec, double string // formats; the date gets ISO text, the others get the value
	regex                       func(bson.Regex) string
	code                        func(uri, database, coll string, q genQuery) string
}

type genQuery struct {
	filter, project, sort, collation, pipeline string // "" if it is not set
	skip, limit, maxTime                       int64
}

func single(s string) string {
	q := Quote(s)
	return "'" + strings.NewReplacer(`\\`, `\\`, `\"`, `"`, `'`, `\'`).Replace(q[1:len(q)-1]) + "'"
}

// phpQuote is for PHP and Ruby, where "$" and "#" have a meaning in "…".
func phpQuote(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' }) {
		return strings.NewReplacer("$", `\$`, "#", `\#`).Replace(Quote(s))
	}
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func colon(quote func(string) string) func(k, v string) string {
	return func(k, v string) string { return quote(k) + ": " + v }
}

// set writes one line for each option that is set.
func set(lines ...string) string {
	var out strings.Builder
	for i := 0; i+1 < len(lines); i += 2 {
		if lines[i+1] != "" && lines[i+1] != "0" {
			fmt.Fprintf(&out, lines[i], lines[i+1])
		}
	}
	return out.String()
}

func num(n int64) string { return strconv.FormatInt(n, 10) }

var languages = []language{
	{
		name: "Python", open: "{", sep: ", ", end: "}", empty: "{}", pair: colon(single), listOpen: "[", listEnd: "]",
		null: "None", yes: "True", no: "False", quote: single, id: "ObjectId(%s)", date: "datetime.fromisoformat(%s)", long: "Int64(%s)", dec: "Decimal128(%s)", double: "%s",
		regex: func(r bson.Regex) string { return "Regex(" + single(r.Pattern) + ", " + single(r.Options) + ")" },
		code: func(uri, d, c string, q genQuery) string {
			s := "from datetime import datetime\nfrom bson import Decimal128, Int64, ObjectId, Regex\nfrom pymongo import MongoClient\n\nclient = MongoClient(" + single(uri) + ")\ncollection = client[" + single(d) + "][" + single(c) + "]\n\n"
			if q.pipeline != "" {
				return s + "result = collection.aggregate(" + q.pipeline + ")\n\nfor doc in result:\n    print(doc)\n"
			}
			return s + "result = collection.find(\n    filter=" + q.filter + ",\n" + set("    projection=%s,\n", q.project, "    sort=list(%s.items()),\n", q.sort,
				"    collation=%s,\n", q.collation, "    skip=%s,\n", num(q.skip), "    limit=%s,\n", num(q.limit), "    max_time_ms=%s,\n", num(q.maxTime)) + ")\n\nfor doc in result:\n    print(doc)\n"
		},
	},
	{
		name: "Node.js", open: "{ ", sep: ", ", end: " }", empty: "{}", pair: func(k, v string) string { return Key(k) + ": " + v }, listOpen: "[", listEnd: "]",
		null: "null", yes: "true", no: "false", quote: Quote, id: "new ObjectId(%s)", date: "new Date(%s)", long: "Long.fromString(%s)", dec: "Decimal128.fromString(%s)", double: "%s",
		regex: func(r bson.Regex) string { return "new RegExp(" + Quote(r.Pattern) + ", " + Quote(r.Options) + ")" },
		code: func(uri, d, c string, q genQuery) string {
			s := "import { Decimal128, Long, MongoClient, ObjectId } from \"mongodb\";\n\nconst client = new MongoClient(" + Quote(uri) + ");\nconst collection = client.db(" + Quote(d) + ").collection(" + Quote(c) + ");\n\n"
			if q.pipeline != "" {
				s += "const cursor = collection.aggregate(" + q.pipeline + ");\n"
			} else {
				s += "const cursor = collection.find(" + q.filter + ", {\n" + set("  projection: %s,\n", q.project, "  sort: %s,\n", q.sort, "  collation: %s,\n", q.collation,
					"  skip: %s,\n", num(q.skip), "  limit: %s,\n", num(q.limit), "  maxTimeMS: %s,\n", num(q.maxTime)) + "});\n"
			}
			return s + "for await (const doc of cursor) {\n  console.log(doc);\n}\nawait client.close();\n"
		},
	},
	{
		name: "Java", open: "", sep: "", end: "", empty: "new Document()", listOpen: "Arrays.asList(", listEnd: ")",
		null: "null", yes: "true", no: "false", quote: Quote, id: "new ObjectId(%s)", date: "Date.from(Instant.parse(%s))", long: "%sL", dec: "Decimal128.parse(%s)", double: "%sd",
		regex: func(r bson.Regex) string {
			return "new BsonRegularExpression(" + Quote(r.Pattern) + ", " + Quote(r.Options) + ")"
		},
		code: func(uri, d, c string, q genQuery) string {
			s := "import com.mongodb.client.*;\nimport java.time.Instant;\nimport java.util.*;\nimport java.util.concurrent.TimeUnit;\nimport org.bson.*;\nimport org.bson.types.*;\n\npublic class Main {\n  public static void main(String[] args) {\n    try (MongoClient client = MongoClients.create(" + Quote(uri) + ")) {\n      MongoCollection<Document> collection = client.getDatabase(" + Quote(d) + ").getCollection(" + Quote(c) + ");\n"
			if q.pipeline != "" {
				s += "      var result = collection.aggregate(" + q.pipeline + ");\n"
			} else {
				s += "      var result = collection.find(" + q.filter + ")" + set("\n          .projection(%s)", q.project, "\n          .sort(%s)", q.sort,
					"\n          .skip(%s)", num(q.skip), "\n          .limit(%s)", num(q.limit), "\n          .maxTime(%s, TimeUnit.MILLISECONDS)", num(q.maxTime)) + ";\n"
				if q.collation != "" {
					s += "      // Set the collation too: " + q.collation + "\n"
				}
			}
			return s + "      for (Document doc : result) {\n        System.out.println(doc.toJson());\n      }\n    }\n  }\n}\n"
		},
	},
	{
		name: "C#", open: "new BsonDocument { ", sep: ", ", end: " }", empty: "new BsonDocument()", pair: func(k, v string) string { return "{ " + Quote(k) + ", " + v + " }" }, listOpen: "new BsonArray { ", listEnd: " }",
		null: "BsonNull.Value", yes: "true", no: "false", quote: Quote, id: "new ObjectId(%s)", date: "DateTime.Parse(%s).ToUniversalTime()", long: "%sL", dec: "Decimal128.Parse(%s)", double: "%sd",
		regex: func(r bson.Regex) string {
			return "new BsonRegularExpression(" + Quote(r.Pattern) + ", " + Quote(r.Options) + ")"
		},
		code: func(uri, d, c string, q genQuery) string {
			s := "using MongoDB.Bson;\nusing MongoDB.Driver;\n\nvar client = new MongoClient(" + Quote(uri) + ");\nvar collection = client.GetDatabase(" + Quote(d) + ").GetCollection<BsonDocument>(" + Quote(c) + ");\n\n"
			if q.pipeline != "" {
				s += "var stages = " + q.pipeline + ";\nPipelineDefinition<BsonDocument, BsonDocument> pipeline = stages.Select(s => s.AsBsonDocument).ToArray();\nvar result = collection.Aggregate(pipeline).ToList();\n"
			} else {
				more := ""
				if q.maxTime > 0 {
					more = "new FindOptions { MaxTime = TimeSpan.FromMilliseconds(" + num(q.maxTime) + ") }"
				}
				if more != "" {
					more = ", " + more
				}
				s += "var result = collection.Find(" + q.filter + more + ")" + set("\n    .Project(%s)", q.project, "\n    .Sort(%s)", q.sort, "\n    .Skip(%s)", num(q.skip), "\n    .Limit(%s)", num(q.limit)) + "\n    .ToList();\n"
				if q.collation != "" {
					s += "// Set FindOptions.Collation too: " + q.collation + "\n"
				}
			}
			return s + "foreach (var doc in result)\n{\n    Console.WriteLine(doc);\n}\n"
		},
	},
	{
		name: "Go", open: "bson.D{", sep: ", ", end: "}", empty: "bson.D{}", pair: func(k, v string) string { return "{" + Quote(k) + ", " + v + "}" }, listOpen: "bson.A{", listEnd: "}",
		null: "nil", yes: "true", no: "false", quote: Quote, id: "objectID(%s)", date: "date(%s)", long: "int64(%s)", dec: "decimal(%s)", double: "float64(%s)",
		regex: func(r bson.Regex) string {
			return "bson.Regex{Pattern: " + Quote(r.Pattern) + ", Options: " + Quote(r.Options) + "}"
		},
		code: func(uri, d, c string, q genQuery) string {
			call := "Aggregate(ctx, " + q.pipeline + ")"
			if q.pipeline == "" {
				call = "Find(ctx, " + q.filter + ", options.Find()" + set(".\n\t\tSetProjection(%s)", q.project, ".\n\t\tSetSort(%s)", q.sort, ".\n\t\tSetSkip(%s)", num(q.skip), ".\n\t\tSetLimit(%s)", num(q.limit)) + ")"
			}
			body := "\tclient, err := mongo.Connect(options.Client().ApplyURI(" + Quote(uri) + "))\n\tif err != nil {\n\t\tlog.Fatal(err)\n\t}\n\tdefer client.Disconnect(ctx)\n\n"
			if q.pipeline == "" && q.collation != "" {
				body += "\t// Set the collation too: " + q.collation + "\n"
			}
			body += "\tcursor, err := client.Database(" + Quote(d) + ").Collection(" + Quote(c) + ")." + call + "\n\tif err != nil {\n\t\tlog.Fatal(err)\n\t}\n\tvar docs []bson.D\n\tif err := cursor.All(ctx, &docs); err != nil {\n\t\tlog.Fatal(err)\n\t}\n\tfor _, doc := range docs {\n\t\tfmt.Println(doc)\n\t}\n"
			context := "ctx := context.Background()"
			if q.pipeline == "" && q.maxTime > 0 {
				context = "ctx, cancel := context.WithTimeout(context.Background(), " + num(q.maxTime) + "*time.Millisecond)\n\tdefer cancel()"
			}
			helpers, imports := "", ""
			for _, h := range []struct{ call, text string }{
				{"objectID(", "func objectID(s string) bson.ObjectID {\n\tid, _ := bson.ObjectIDFromHex(s)\n\treturn id\n}\n"},
				{"date(", "func date(s string) time.Time {\n\tt, _ := time.Parse(time.RFC3339, s)\n\treturn t\n}\n"},
				{"decimal(", "func decimal(s string) bson.Decimal128 {\n\td, _ := bson.ParseDecimal128(s)\n\treturn d\n}\n"},
			} {
				if strings.Contains(call, h.call) {
					helpers += "\n" + h.text
				}
			}
			if strings.Contains(helpers+context, "time.") {
				imports = "\t\"time\"\n"
			}
			return "package main\n\nimport (\n\t\"context\"\n\t\"fmt\"\n\t\"log\"\n" + imports + "\n\t\"go.mongodb.org/mongo-driver/v2/bson\"\n\t\"go.mongodb.org/mongo-driver/v2/mongo\"\n\t\"go.mongodb.org/mongo-driver/v2/mongo/options\"\n)\n\nfunc main() {\n\t" + context + "\n" + body + "}\n" + helpers
		},
	},
	{
		name: "PHP", open: "[", sep: ", ", end: "]", empty: "(object) []", pair: func(k, v string) string { return phpQuote(k) + " => " + v }, listOpen: "[", listEnd: "]",
		null: "null", yes: "true", no: "false", quote: phpQuote, id: "new MongoDB\\BSON\\ObjectId(%s)", date: "new MongoDB\\BSON\\UTCDateTime(new DateTime(%s))", long: "%s", dec: "new MongoDB\\BSON\\Decimal128(%s)", double: "(float) %s",
		regex: func(r bson.Regex) string {
			return "new MongoDB\\BSON\\Regex(" + phpQuote(r.Pattern) + ", " + phpQuote(r.Options) + ")"
		},
		code: func(uri, d, c string, q genQuery) string {
			s := "<?php\n\nrequire 'vendor/autoload.php';\n\n$client = new MongoDB\\Client(" + phpQuote(uri) + ");\n$collection = $client->selectCollection(" + phpQuote(d) + ", " + phpQuote(c) + ");\n\n"
			if q.pipeline != "" {
				s += "$cursor = $collection->aggregate(" + q.pipeline + ");\n"
			} else {
				s += "$cursor = $collection->find(" + q.filter + ", [\n" + set("    'projection' => %s,\n", q.project, "    'sort' => %s,\n", q.sort, "    'collation' => %s,\n", q.collation, "    'skip' => %s,\n", num(q.skip), "    'limit' => %s,\n", num(q.limit), "    'maxTimeMS' => %s,\n", num(q.maxTime)) + "]);\n"
			}
			return s + "\nforeach ($cursor as $doc) {\n    echo json_encode($doc), PHP_EOL;\n}\n"
		},
	},
	{
		name: "Ruby", open: "{ ", sep: ", ", end: " }", empty: "{}", pair: func(k, v string) string { return phpQuote(k) + " => " + v }, listOpen: "[", listEnd: "]",
		null: "nil", yes: "true", no: "false", quote: phpQuote, id: "BSON::ObjectId(%s)", date: "Time.iso8601(%s)", long: "BSON::Int64.new(%s)", dec: "BSON::Decimal128.new(%s)", double: "%s",
		regex: func(r bson.Regex) string {
			return "BSON::Regexp::Raw.new(" + phpQuote(r.Pattern) + ", " + phpQuote(r.Options) + ")"
		},
		code: func(uri, d, c string, q genQuery) string {
			s := "require 'mongo'\nrequire 'time'\n\nclient = Mongo::Client.new(" + phpQuote(uri) + ", database: " + phpQuote(d) + ")\ncollection = client[" + phpQuote(c) + "]\n\n"
			if q.pipeline != "" {
				s += "result = collection.aggregate(" + q.pipeline + ")\n"
			} else {
				s += "result = collection.find(" + q.filter + ", {\n" + set("  projection: %s,\n", q.project, "  sort: %s,\n", q.sort, "  collation: %s,\n", q.collation, "  skip: %s,\n", num(q.skip), "  limit: %s,\n", num(q.limit), "  max_time_ms: %s,\n", num(q.maxTime)) + "})\n"
			}
			return s + "\nresult.each { |doc| puts doc }\n"
		},
	},
	{
		name: "Rust", open: "doc! { ", sep: ", ", end: " }", empty: "doc! {}", pair: colon(Quote), listOpen: "[", listEnd: "]",
		null: "Bson::Null", yes: "true", no: "false", quote: rustQuote, id: "ObjectId::parse_str(%s)?", date: "DateTime::parse_rfc3339_str(%s)?", long: "%s_i64", dec: "%s.parse::<Decimal128>()?", double: "%s_f64",
		regex: func(r bson.Regex) string {
			return "Bson::RegularExpression(Regex { pattern: " + rustQuote(r.Pattern) + ".into(), options: " + rustQuote(r.Options) + ".into() })"
		},
		code: func(uri, d, c string, q genQuery) string {
			s := "use futures::TryStreamExt;\nuse mongodb::bson::{doc, oid::ObjectId, Bson, DateTime, Decimal128, Document, Regex};\nuse mongodb::Client;\n\n#[tokio::main]\nasync fn main() -> Result<(), Box<dyn std::error::Error>> {\n    let client = Client::with_uri_str(" + rustQuote(uri) + ").await?;\n    let collection = client.database(" + rustQuote(d) + ").collection::<Document>(" + rustQuote(c) + ");\n"
			if q.pipeline != "" {
				s += "    let mut cursor = collection.aggregate(" + q.pipeline + ").await?;\n"
			} else {
				if q.collation != "" {
					s += "    // Set the collation too: " + q.collation + "\n"
				}
				s += "    let mut cursor = collection.find(" + q.filter + ")" + set("\n        .projection(%s)", q.project, "\n        .sort(%s)", q.sort, "\n        .skip(%s)", num(q.skip), "\n        .limit(%s)", num(q.limit), "\n        .max_time(std::time::Duration::from_millis(%s))", num(q.maxTime)) + "\n        .await?;\n"
			}
			return s + "    while let Some(doc) = cursor.try_next().await? {\n        println!(\"{doc}\");\n    }\n    Ok(())\n}\n"
		},
	},
}

func rustQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteString(`\` + string(r))
		case r < ' ' || r == 0x7f:
			fmt.Fprintf(&b, `\u{%x}`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String() + `"`
}

// Languages returns the names for Code.
func Languages() []string {
	var out []string
	for _, l := range languages {
		out = append(out, l.name)
	}
	return out
}

// Code writes a program for the query, or for the pipeline if it is not nil.
func Code(name, uri string, s Source) string {
	for _, l := range languages {
		if l.name != name {
			continue
		}
		doc := func(d bson.D) string {
			if len(d) == 0 {
				return ""
			}
			return l.write(d)
		}
		q := genQuery{filter: l.write(orEmpty(s.Query.Filter)), project: doc(s.Query.Project), sort: doc(s.Query.Sort), collation: doc(s.Query.Collation),
			skip: s.Query.Skip, limit: s.Query.Limit, maxTime: s.Query.MaxTimeMS}
		if s.Stages != nil {
			q.pipeline = l.write(s.Stages)
			if name == "Rust" {
				q.pipeline = "vec!" + q.pipeline
			}
		}
		return l.code(uri, s.Database, s.Coll, q)
	}
	return ""
}

func (l language) write(v any) string {
	switch v := v.(type) {
	case bson.D:
		if len(v) == 0 {
			return l.empty
		}
		var parts []string
		for i, e := range v {
			value := l.write(e.Value)
			if l.pair != nil {
				parts = append(parts, l.pair(e.Key, value))
			} else if i == 0 { // Java
				parts = append(parts, "new Document("+Quote(e.Key)+", "+value+")")
			} else {
				parts = append(parts, ".append("+Quote(e.Key)+", "+value+")")
			}
		}
		return l.open + strings.Join(parts, l.sep) + l.end
	case bson.A:
		var parts []string
		for _, e := range v {
			parts = append(parts, l.write(e))
		}
		return l.listOpen + strings.Join(parts, ", ") + l.listEnd
	case nil:
		return l.null
	case bool:
		if v {
			return l.yes
		}
		return l.no
	case string:
		return l.quote(v)
	case int32:
		return strconv.Itoa(int(v))
	case int64:
		s := strconv.FormatInt(v, 10)
		if l.name == "Node.js" {
			s = Quote(s)
		}
		return fmt.Sprintf(l.long, s)
	case float64:
		s := Text(v)
		if !strings.ContainsAny(s, ".eIN") {
			s += ".0"
		}
		return fmt.Sprintf(l.double, s)
	case bson.ObjectID:
		return fmt.Sprintf(l.id, l.quote(v.Hex()))
	case bson.DateTime:
		return fmt.Sprintf(l.date, l.quote(strings.Replace(Text(v), ".000Z", "Z", 1)))
	case bson.Decimal128:
		return fmt.Sprintf(l.dec, l.quote(v.String()))
	case bson.Regex:
		return l.regex(v)
	case bson.Binary: // no language has the same form
		return l.quote("BinData " + strconv.Itoa(int(v.Subtype)) + " " + base64.StdEncoding.EncodeToString(v.Data))
	}
	return l.quote(Text(v))
}
