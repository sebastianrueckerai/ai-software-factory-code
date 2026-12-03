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
	return IsMigration(p) && strings.HasSuffix(p, RemovalSuffix)
}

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
	doesDrop    = "drops a table, a column, a default or another object"
	doesRename  = "renames a table, a column or another object"
	doesType    = "changes the type of a column"
	doesSetNull = "sets NOT NULL on an existing column"
	doesAddNull = "adds a NOT NULL column without a default to an existing table"
)

// OnlyAddsRefusal is the refusal of a contraction in the file at p.
func OnlyAddsRefusal(p string, c Contraction) string {
	return fmt.Sprintf("migration %s: the statement `%s` %s. "+
		"A migration only adds, because the release that rolled last still runs on the new schema during a roll and after a revert. "+
		"If that release still uses what the statement removes, add a new column or table beside the old one instead. "+
		"If that release no longer uses it, move the statement into a removal: a migration of its own named "+
		"internal/schema/migrations/<set>/<UTC yyyymmddhhmmss>_<slug>%s, in a push that changes no code.",
		p, c.Statement, c.Does, RemovalSuffix)
}

// Contractions scans a migration's SQL for the statements the release
// before it cannot run beside. It reads every statement outside comments
// and string literals, and the statements in the body of a DO block or a
// function, where one may also follow BEGIN, THEN, ELSE or LOOP. A drop
// of an index, a constraint, a trigger, a function, a view, a policy or a
// rule that the same file creates again under its name is a replacement
// and passes. A table the same file creates is new to the release before
// it, and no statement on it contracts. The scan cannot see SQL that a
// string holds, such as the text of an EXECUTE.
func Contractions(text string) []Contraction {
	stmts := statements(tokenize(text, 0, len(text), nil))
	created := map[string]bool{}
	tables := map[string]bool{}
	for _, s := range stmts {
		s.creates(created, tables)
	}
	var out []Contraction
	for _, s := range stmts {
		for i := range s {
			if i > 0 && !slices.Contains([]string{"begin", "then", "else", "loop"}, s.word(i-1)) {
				continue
			}
			if does, what, ok := s.judge(text, i, created, tables); ok {
				if does != "" {
					out = append(out, Contraction{Statement: what, Does: does})
				}
				break
			}
		}
	}
	return out
}

type lexeme struct {
	word       string // a word lower-cased, a quoted identifier as written, "" for a sign
	sign       byte
	start, end int
}

type stmt []lexeme

// tokenize appends the words and the signs ( ) , ; . of text[from:to].
// It skips comments, string literals and numbers. A dollar-quoted body
// after DO or AS is code, and its tokens follow between two ";".
func tokenize(text string, from, to int, toks []lexeme) []lexeme {
	for i := from; i < to; {
		c := text[i]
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
		case c == '\'':
			i++
			for i < to {
				if text[i] == '\'' {
					if i+1 < to && text[i+1] == '\'' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			i++
		case c == '"':
			end := strings.IndexByte(text[i+1:to], '"')
			if end < 0 {
				return toks
			}
			toks = append(toks, lexeme{word: text[i+1 : i+1+end], start: i, end: i + end + 2})
			i += end + 2
		case c == '$':
			open, tag, ok := dollarTagAt(text[:to], i)
			if !ok {
				i++
				continue
			}
			end := strings.Index(text[open:to], tag)
			if end < 0 {
				return toks
			}
			if n := len(toks); n > 0 && (toks[n-1].word == "do" || toks[n-1].word == "as") {
				toks = append(toks, lexeme{sign: ';', start: i, end: open})
				toks = tokenize(text, open, open+end, toks)
				toks = append(toks, lexeme{sign: ';', start: open + end, end: open + end + len(tag)})
			}
			i = open + end + len(tag)
		case c == '_' || (c|0x20) >= 'a' && (c|0x20) <= 'z':
			j := i + 1
			for j < to && (isIdentByte(text[j]) || text[j] == '$') {
				j++
			}
			toks = append(toks, lexeme{word: strings.ToLower(text[i:j]), start: i, end: j})
			i = j
		case c >= '0' && c <= '9':
			for i < to && (isIdentByte(text[i]) || text[i] == '.') {
				i++
			}
		case strings.IndexByte("(),;.", c) >= 0:
			toks = append(toks, lexeme{sign: c, start: i, end: i + 1})
			i++
		default:
			i++
		}
	}
	return toks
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

// name reads a name at i, qualified or not: its last part and the index
// after it.
func (s stmt) name(i int) (string, int) {
	n := ""
	for i < len(s) && s[i].sign == 0 {
		n = s[i].word
		if i+1 < len(s) && s[i+1].sign == '.' {
			i += 2
			continue
		}
		return n, i + 1
	}
	return n, i
}

// replaceable are the objects whose drop passes when the file creates the
// name again.
var replaceable = []string{"index", "constraint", "trigger", "function", "procedure", "view", "policy", "rule"}

// creates records the names the statement creates: the replaceable
// objects in created, in tables each table that a CREATE TABLE without
// IF NOT EXISTS makes, which no release before the file knows.
func (s stmt) creates(created, tables map[string]bool) {
	for i := range s {
		switch {
		case s.at(i, "create"):
			j := s.skip(s.skip(i+1, "or", "replace"), "unique")
			j = s.skip(s.skip(j, "temporary"), "temp")
			j = s.skip(s.skip(j, "unlogged"), "materialized")
			j = s.skip(j, "constraint")
			kind := s.word(j)
			j = s.skip(j+1, "concurrently")
			fresh := !s.at(j, "if", "not", "exists")
			j = s.skip(j, "if", "not", "exists")
			if s.at(j, "on") {
				continue
			}
			n, _ := s.name(j)
			switch {
			case kind == "table" && fresh:
				tables[n] = true
			case slices.Contains(replaceable, kind):
				created[n] = true
			}
		case s.at(i, "add", "constraint"):
			n, _ := s.name(i + 2)
			created[n] = true
		}
	}
}

// judge reads the statement of src from its lexeme i on. ok is false when
// no ALTER or DROP starts at i. Else does names the contraction, "" for
// none, and what is its text: for an ALTER TABLE its head and the one
// action that contracts.
func (s stmt) judge(src string, i int, created, tables map[string]bool) (does, what string, ok bool) {
	switch {
	case s.at(i, "alter", "table"):
		table, j := s.name(s.skip(s.skip(i+2, "if", "exists"), "only"))
		if tables[table] {
			return "", "", true
		}
		for _, a := range s[j:].actions() {
			if does := a.judgeAction(created); does != "" {
				return does, s[i:j].text(src) + " " + a.text(src), true
			}
		}
		return "", "", true
	case s.at(i, "alter") && s.word(i+1) != "":
		if slices.ContainsFunc(s[i:], func(l lexeme) bool { return l.word == "rename" }) {
			return doesRename, s[i:].text(src), true
		}
		return "", "", true
	case s.at(i, "drop") && s.word(i+1) != "":
		if !slices.Contains(replaceable, s.word(i+1)) {
			return doesDrop, s[i:].text(src), true
		}
		for j := s.skip(s.skip(i+2, "concurrently"), "if", "exists"); ; {
			n, next := s.name(j)
			if !created[n] {
				return doesDrop, s[i:].text(src), true
			}
			if next >= len(s) || s[next].sign != ',' {
				return "", "", true
			}
			j = next + 1
		}
	}
	return "", "", false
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

// judgeAction judges one action of an ALTER TABLE on an existing table.
func (a stmt) judgeAction(created map[string]bool) string {
	switch {
	case a.at(0, "rename"), a.at(0, "set", "schema"):
		return doesRename
	case a.at(0, "drop", "constraint"):
		if n, _ := a.name(a.skip(2, "if", "exists")); created[n] {
			return ""
		}
		return doesDrop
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
		if j == 1 && slices.Contains([]string{"constraint", "primary", "unique", "check", "foreign", "exclude"}, a.word(1)) {
			return ""
		}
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
