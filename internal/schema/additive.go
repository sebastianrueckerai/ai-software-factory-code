package schema

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// RemovalSuffix ends the name of a removal: a migration that may drop,
// rename, change a type or set NOT NULL, because the release that rolled
// last no longer uses what it removes.
const RemovalSuffix = "_removal.sql"

// PolicySchemaPath is the policy schema, which every boot applies whole.
const PolicySchemaPath = "internal/policy/schema.sql"

// MustOnlyAdd reports whether the file at p, relative to the code
// repository's root, may only add to the schema: a migration of a set
// that is no removal, or the policy schema.
func MustOnlyAdd(p string) bool {
	return p == PolicySchemaPath || (IsMigration(p) && !strings.HasSuffix(p, RemovalSuffix))
}

// IsRemoval reports whether p is a migration of a set named a removal.
func IsRemoval(p string) bool {
	return IsMigration(p) && NamedRemoval(p)
}

// NamedRemoval reports whether migration p of any project is named a removal.
func NamedRemoval(p string) bool { return strings.HasSuffix(p, RemovalSuffix) }

// IsMigration reports whether p is a migration of a set: any file in a
// set's directory, as Migrate reads each entry there, whatever its name.
func IsMigration(p string) bool {
	dir, name := path.Split(p)
	return name != "" && slices.ContainsFunc(sets, func(set string) bool {
		return dir == "internal/schema/migrations/"+set+"/"
	})
}

// A Contraction is a statement that the release before its migration
// cannot run beside: the statement, its white space folded, and what it
// does.
type Contraction struct {
	Statement string
	Does      string
}

const (
	doesDrop      = "drops a table, a column, a default or another object"
	doesTruncate  = "empties a table"
	doesRename    = "renames a table, a column or another object"
	doesType      = "changes the type of a column"
	doesSetNull   = "sets NOT NULL on an existing column"
	doesAddNull   = "adds a NOT NULL column without a default to an existing table"
	doesConstrain = "adds a constraint or a unique index to an existing table, which refuses each later write that breaks it, NOT VALID or not"
	doesExecute   = "runs SQL from a string, which the scan cannot read"
	doesProgram   = "runs a program on the database server"
	doesPath      = "sets the search path, which the scan cannot follow"
)

// OnlyAddsRefusal is the refusal of a contraction in the file at p.
func OnlyAddsRefusal(p string, c Contraction) string {
	instead := "If that release still uses what the statement removes, add a new column or table beside the old one instead. " +
		"If that release no longer uses it, move the statement into a removal"
	switch c.Does {
	case doesConstrain:
		instead = "A constraint on a new column goes in its ADD COLUMN. " +
			"If that release writes nothing that the constraint refuses, move the statement into a removal"
	case doesExecute:
		instead = "Write the statements out in the file, where the scan reads them. If the statement must stay as it is, move it into a removal"
	case doesPath:
		instead = "Name each table with its schema instead. If the statement must stay as it is, move it into a removal"
	case doesProgram:
		instead = "Write the data into the migration itself. If the statement must stay as it is, move it into a removal"
	}
	return fmt.Sprintf("migration %s: the statement `%s` %s. "+
		"A migration only adds, because the release that rolled last still runs on the new schema during a roll and after a revert. "+
		"%s: a migration of its own named internal/schema/migrations/<set>/<UTC yyyymmddhhmmss>_<slug>%s, in a push that changes no code.",
		p, c.Statement, c.Does, instead, RemovalSuffix)
}

// Contractions scans a migration's SQL for the statements the release
// before it cannot run beside, in the file's order. It reads every
// statement outside comments and string literals, and the statements in
// the body of a DO block or a function, where one may also follow BEGIN,
// THEN, ELSE, LOOP or ATOMIC. A name without a schema is in public; a
// temporary table or view counts for nothing. A table the file has
// created before a statement is new to the release before it, and no
// statement on it contracts. A drop of an index, a function or procedure
// with its argument list, a view, or a trigger, policy, rule or
// constraint on its table, that a later statement of the file creates
// again, is a replacement and passes, unless it cascades. A constraint
// or a unique index added to an existing table contracts, unless it
// replaces one the file dropped before. Dynamic SQL in a body (EXECUTE),
// COPY with a PROGRAM and a set search path, also one kept for later
// sessions, contract too: the scan cannot read what they do.
func Contractions(text string) []Contraction {
	sc := scan{src: text, tables: map[string]bool{}, dropped: map[string]bool{}}
	for _, s := range statements(tokenize(text, 0, len(text), false, nil)) {
		sc.statement(s)
	}
	var out []Contraction
	for _, f := range sc.found {
		if !f.replaceable || len(f.open) > 0 {
			out = append(out, f.Contraction)
		}
	}
	return out
}

type lexeme struct {
	word       string // a word lower-cased, a quoted identifier as written, "" for a sign
	sign       byte   // one of ( ) , ; . or ' for a string literal
	body       bool   // in the body of a DO block or a function
	start, end int
}

type stmt []lexeme

// tokenize appends the words and the signs ( ) , ; . and ' of
// text[from:to]. It skips comments and numbers. A string literal in the
// place of code, after DO or AS or anywhere in a DO statement, is a body:
// its tokens follow, marked, between two ";". Any other string literal is
// one ' sign.
func tokenize(text string, from, to int, body bool, toks []lexeme) []lexeme {
	for i := from; i < to; {
		c := text[i]
		if open, closing, end, ok := literalAt(text[:to], i); ok {
			if codeNext(toks) {
				toks = append(toks, lexeme{sign: ';', body: true, start: i, end: open})
				toks = tokenize(text, open, closing, true, toks)
				toks = append(toks, lexeme{sign: ';', body: true, start: closing, end: end})
			} else {
				toks = append(toks, lexeme{sign: '\'', body: body, start: i, end: end})
			}
			i = end
			continue
		}
		switch {
		case c == '-' && i+1 < to && text[i+1] == '-':
			for i < to && text[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < to && text[i+1] == '*':
			end := strings.Index(text[i+2:to], "*/")
			if end < 0 {
				return toks
			}
			i += end + 4
		case c == '"':
			end := strings.IndexByte(text[i+1:to], '"')
			if end < 0 {
				return toks
			}
			toks = append(toks, lexeme{word: text[i+1 : i+1+end], body: body, start: i, end: i + end + 2})
			i += end + 2
		case c == '_' || (c|0x20) >= 'a' && (c|0x20) <= 'z':
			j := i + 1
			for j < to && (isIdentByte(text[j]) || text[j] == '$') {
				j++
			}
			toks = append(toks, lexeme{word: strings.ToLower(text[i:j]), body: body, start: i, end: j})
			i = j
		case c >= '0' && c <= '9':
			for i < to && (isIdentByte(text[i]) || text[i] == '.') {
				i++
			}
		case strings.IndexByte("(),;.", c) >= 0:
			toks = append(toks, lexeme{sign: c, body: body, start: i, end: i + 1})
			i++
		default:
			i++
		}
	}
	return toks
}

// codeNext reports whether a string literal after toks is code: it
// follows DO or AS, or its statement starts with DO.
func codeNext(toks []lexeme) bool {
	n := len(toks)
	if n == 0 {
		return false
	}
	if w := toks[n-1].word; w == "do" || w == "as" {
		return true
	}
	head := n - 1
	for head > 0 && toks[head-1].sign != ';' {
		head--
	}
	return toks[head].word == "do"
}

// statements cuts tokens at each ";" and drops the empty pieces.
func statements(toks []lexeme) []stmt {
	var out []stmt
	start := 0
	for i, t := range toks {
		if t.sign == ';' {
			if i > start {
				out = append(out, stmt(toks[start:i]))
			}
			start = i + 1
		}
	}
	if start < len(toks) {
		out = append(out, stmt(toks[start:]))
	}
	return out
}

// text is the source of the lexemes, its white space folded.
func (s stmt) text(src string) string {
	return strings.Join(strings.Fields(src[s[0].start:s[len(s)-1].end]), " ")
}

func (s stmt) word(i int) string {
	if i < 0 || i >= len(s) {
		return ""
	}
	return s[i].word
}

// at reports whether the words from i on are words.
func (s stmt) at(i int, words ...string) bool {
	for k, w := range words {
		if s.word(i+k) != w {
			return false
		}
	}
	return true
}

// skip passes the words at i when they are there.
func (s stmt) skip(i int, words ...string) int {
	if s.at(i, words...) {
		return i + len(words)
	}
	return i
}

// find is the index of the first word w from i on, len(s) for none.
func (s stmt) find(i int, w string) int {
	for i < len(s) && s.word(i) != w {
		i++
	}
	return i
}

// qname reads a name at i, qualified or not: the name with its schema,
// public when it names none, and the index after it.
func (s stmt) qname(i int) (string, int) {
	var parts []string
	for i < len(s) && s[i].word != "" {
		parts = append(parts, s[i].word)
		i++
		if i >= len(s) || s[i].sign != '.' {
			break
		}
		i++
	}
	if len(parts) == 1 {
		parts = []string{"public", parts[0]}
	}
	return strings.Join(parts, "."), i
}

// args reads the argument list of a function at i, if one is there: its
// words and signs up to each argument's DEFAULT, and the index after it.
func (s stmt) args(i int) (string, int) {
	if i >= len(s) || s[i].sign != '(' {
		return "", i
	}
	var b strings.Builder
	depth, dflt := 0, false
	for ; i < len(s); i++ {
		switch {
		case s[i].sign == '(':
			depth++
		case s[i].sign == ')':
			depth--
		case s[i].sign == ',' && depth == 1:
			dflt = false
		case s[i].word == "default":
			dflt = true
		}
		if dflt && depth > 0 {
			continue
		}
		if s[i].word != "" {
			b.WriteString(" " + s[i].word)
		} else {
			b.WriteByte(s[i].sign)
		}
		if depth == 0 {
			return b.String(), i + 1
		}
	}
	return b.String(), i
}

// replaceable are the objects whose drop passes when the file creates the
// same object again after it.
var replaceable = []string{"index", "function", "procedure", "view", "trigger", "policy", "rule"}

// starters are the words a statement of a body may follow.
var starters = []string{"begin", "then", "else", "loop", "atomic"}

type finding struct {
	Contraction
	replaceable bool     // a drop that the file may answer by creating its objects again
	open        []string // the objects of such a drop not created again yet
}

// scan walks a file's statements in order.
type scan struct {
	src     string
	tables  map[string]bool // the tables the file created so far
	dropped map[string]bool // the objects the file dropped so far
	found   []finding
}

func (sc *scan) add(s stmt, does string) {
	sc.found = append(sc.found, finding{Contraction: Contraction{Statement: s.text(sc.src), Does: does}})
}

// drop records a drop of the objects keys: it passes once the file
// creates each again, unless it cascades.
func (sc *scan) drop(s stmt, keys []string, cascade bool) {
	for _, k := range keys {
		sc.dropped[k] = true
	}
	sc.found = append(sc.found, finding{Contraction{Statement: s.text(sc.src), Does: doesDrop}, !cascade, keys})
}

// created records that the file creates the object key again.
func (sc *scan) created(key string) {
	for i := range sc.found {
		sc.found[i].open = slices.DeleteFunc(sc.found[i].open, func(k string) bool { return k == key })
	}
}

func (sc *scan) statement(s stmt) {
	for k, l := range s {
		if l.body && l.word == "execute" && !slices.Contains([]string{"function", "procedure"}, s.word(k+1)) {
			sc.add(s[k:], doesExecute)
			break
		}
	}
	if s.holds("set_config") && strings.Contains(strings.ToLower(s.text(sc.src)), "search_path") {
		sc.add(s, doesPath)
	}
	for i := range s {
		if i == 0 || slices.Contains(starters, s.word(i-1)) {
			sc.judge(s[i:])
		}
	}
}

// judge reads the statement s from its start, if it is one it judges.
func (sc *scan) judge(s stmt) {
	switch {
	case s.at(0, "create"):
		sc.create(s)
	case s.at(0, "alter", "table"):
		sc.alterTable(s)
	case s.at(0, "alter") && s.word(1) != "":
		switch {
		case s.holds("rename"), s.holds("set", "schema"):
			sc.add(s, doesRename)
		case s.holds("search_path"):
			sc.add(s, doesPath)
		case s.holds("drop") && !s.holds("drop", "not", "null"):
			sc.add(s, doesDrop)
		}
	case s.at(0, "drop") && s.word(1) != "":
		sc.dropStatement(s)
	case s.at(0, "truncate"):
		sc.truncate(s)
	case s.at(0, "copy"):
		if s.holds("program") {
			sc.add(s, doesProgram)
		}
	case s.at(0, "set"):
		if s.word(s.skip(s.skip(1, "session"), "local")) == "search_path" {
			sc.add(s, doesPath)
		}
	}
}

// create records what a CREATE makes: a table that no release before the
// file knows, an object that replaces one the file dropped, and a unique
// index on an existing table, which contracts.
func (sc *scan) create(s stmt) {
	j := s.skip(1, "or", "replace")
	unique, temp := false, false
	for ; slices.Contains([]string{"global", "local", "temporary", "temp", "unique", "unlogged", "materialized", "recursive", "constraint"}, s.word(j)); j++ {
		unique = unique || s.word(j) == "unique"
		temp = temp || s.word(j) == "temp" || s.word(j) == "temporary"
	}
	kind := s.word(j)
	j = s.skip(j+1, "concurrently")
	fresh := !s.at(j, "if", "not", "exists")
	j = s.skip(j, "if", "not", "exists")
	if temp {
		return
	}
	switch kind {
	case "table":
		if n, _ := s.qname(j); fresh {
			sc.tables[n] = true
		}
	case "index":
		on := s.find(j, "on")
		table, _ := s.qname(s.skip(on+1, "only"))
		key := ""
		if on > j {
			schema, _, _ := strings.Cut(table, ".")
			key = "index " + schema + "." + s.word(j)
			sc.created(key)
		}
		if unique && !sc.tables[table] && !sc.dropped[key] {
			sc.add(s, doesConstrain)
		}
	case "function", "procedure":
		n, k := s.qname(j)
		args, _ := s.args(k)
		sc.created(kind + " " + n + args)
	case "view":
		n, _ := s.qname(j)
		sc.created("view " + n)
	case "trigger", "policy":
		table, _ := s.qname(s.find(j, "on") + 1)
		sc.created(kind + " " + s.word(j) + " on " + table)
	case "rule":
		table, _ := s.qname(s.find(j, "to") + 1)
		sc.created("rule " + s.word(j) + " on " + table)
	}
}

// dropStatement judges a DROP: of a replaceable object, each object named
// awaits its creation again.
func (sc *scan) dropStatement(s stmt) {
	kind := s.word(1)
	if !slices.Contains(replaceable, kind) {
		sc.add(s, doesDrop)
		return
	}
	j := s.skip(s.skip(2, "concurrently"), "if", "exists")
	var keys []string
	switch kind {
	case "trigger", "policy", "rule":
		table, _ := s.qname(s.find(j, "on") + 1)
		keys = []string{kind + " " + s.word(j) + " on " + table}
	default:
		for {
			n, next := s.qname(j)
			args := ""
			if kind == "function" || kind == "procedure" {
				args, next = s.args(next)
			}
			keys = append(keys, kind+" "+n+args)
			if next >= len(s) || s[next].sign != ',' {
				break
			}
			j = next + 1
		}
	}
	sc.drop(s, keys, s.has("cascade"))
}

// truncate judges a TRUNCATE: it contracts unless the file created each table it names.
func (sc *scan) truncate(s stmt) {
	for j := s.skip(1, "table"); j < len(s); j++ {
		var table string
		if table, j = s.qname(s.skip(j, "only")); !sc.tables[table] {
			sc.add(s, doesTruncate)
			return
		}
		if j >= len(s) || s[j].sign != ',' {
			return
		}
	}
}

// alterTable judges each action of an ALTER TABLE on a table that the
// file has not created.
func (sc *scan) alterTable(s stmt) {
	table, j := s.qname(s.skip(s.skip(2, "if", "exists"), "only"))
	if sc.tables[table] {
		return
	}
	head := s[:j].text(sc.src)
	for _, a := range s[j:].actions() {
		line := Contraction{Statement: head + " " + a.text(sc.src)}
		switch {
		case a.at(0, "drop", "constraint"):
			key := "constraint " + table + " " + a.word(a.skip(2, "if", "exists"))
			sc.dropped[key] = true
			line.Does = doesDrop
			sc.found = append(sc.found, finding{line, !a.has("cascade"), []string{key}})
			continue
		case a.at(0, "add", "constraint") && sc.dropped["constraint "+table+" "+a.word(2)]:
			sc.created("constraint " + table + " " + a.word(2))
			continue
		case a.at(0, "add") && slices.Contains([]string{"constraint", "primary", "unique", "check", "foreign", "exclude"}, a.word(1)):
			line.Does = doesConstrain
		default:
			line.Does = a.judgeAction()
		}
		if line.Does != "" {
			sc.found = append(sc.found, finding{Contraction: line})
		}
	}
}

// actions cuts an ALTER TABLE's actions at the commas outside parentheses.
func (s stmt) actions() []stmt {
	var out []stmt
	depth, start := 0, 0
	for i, t := range s {
		switch t.sign {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// judgeAction judges one action of an ALTER TABLE on an existing table
// that adds or drops no constraint.
func (a stmt) judgeAction() string {
	switch {
	case a.at(0, "rename"), a.at(0, "set", "schema"):
		return doesRename
	case a.at(0, "drop"):
		return doesDrop
	case a.at(0, "alter"):
		j := a.skip(1, "column") + 1
		switch {
		case a.at(j, "type"), a.at(j, "set", "data", "type"):
			return doesType
		case a.at(j, "set", "not", "null"):
			return doesSetNull
		case a.at(j, "drop") && !a.at(j, "drop", "not", "null"):
			return doesDrop
		}
	case a.at(0, "add"):
		j := a.skip(1, "column")
		def := a[a.skip(j, "if", "not", "exists"):]
		if def.notNull() && !def.has("default") && !def.has("generated") &&
			!slices.Contains([]string{"serial", "bigserial", "smallserial", "serial2", "serial4", "serial8"}, def.word(1)) {
			return doesAddNull
		}
	}
	return ""
}

// notNull reports NOT NULL outside parentheses and not after IS.
func (a stmt) notNull() bool {
	depth := 0
	for i, t := range a {
		switch t.sign {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 && a.at(i, "not", "null") && !a.at(i-1, "is") {
			return true
		}
	}
	return false
}

// holds reports the words anywhere in a.
func (a stmt) holds(words ...string) bool {
	for i := range a {
		if a.at(i, words...) {
			return true
		}
	}
	return false
}

// has reports the word outside parentheses.
func (a stmt) has(w string) bool {
	depth := 0
	for i, t := range a {
		switch t.sign {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 && a.at(i, w) {
			return true
		}
	}
	return false
}
