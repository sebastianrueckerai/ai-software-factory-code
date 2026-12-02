package codemap

import (
	"embed"
	"path"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
	tsgo "github.com/tree-sitter/tree-sitter-go/bindings/go"
	tsjs "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	tspy "github.com/tree-sitter/tree-sitter-python/bindings/go"
	tsts "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

//go:embed queries/*.scm
var queries embed.FS

// lang is one row of the language table of spec 5.4.
type lang struct {
	name      string
	exts      []string
	grammar   *ts.Language
	query     string
	test      func(base string) bool
	docInBody bool     // the doc is the body's first string, not the comment lines above
	self      []string // the names a method calls its own type by; nil means the receiver's name
	dirScope  bool     // the files of a directory share one scope
}

func jsTest(base string) bool {
	return strings.Contains(base, ".test.") || strings.Contains(base, ".spec.")
}

var langs = []*lang{
	{
		name: "Go", exts: []string{".go"}, grammar: ts.NewLanguage(tsgo.Language()), query: "go.scm",
		test:     func(b string) bool { return strings.HasSuffix(b, "_test.go") },
		dirScope: true,
	},
	{
		name: "TypeScript", exts: []string{".ts", ".mts", ".cts"}, grammar: ts.NewLanguage(tsts.LanguageTypescript()), query: "typescript.scm",
		test: jsTest, self: []string{"this"},
	},
	{
		name: "TypeScript", exts: []string{".tsx"}, grammar: ts.NewLanguage(tsts.LanguageTSX()), query: "tsx.scm",
		test: jsTest, self: []string{"this"},
	},
	{
		name: "JavaScript", exts: []string{".js", ".jsx", ".mjs", ".cjs"}, grammar: ts.NewLanguage(tsjs.Language()), query: "javascript.scm",
		test: jsTest, self: []string{"this"},
	},
	{
		name: "Python", exts: []string{".py"}, grammar: ts.NewLanguage(tspy.Language()), query: "python.scm",
		test:      func(b string) bool { return strings.HasPrefix(b, "test_") || strings.HasSuffix(b, "_test.py") },
		docInBody: true, self: []string{"self", "cls"},
	},
}

// langOf returns the row for p's file ending, or nil.
func langOf(p string) *lang {
	ext := path.Ext(p)
	for _, l := range langs {
		for _, e := range l.exts {
			if e == ext {
				return l
			}
		}
	}
	return nil
}

// langNames is "Go, TypeScript, JavaScript and Python".
func langNames() string {
	var names []string
	for _, l := range langs {
		if len(names) == 0 || names[len(names)-1] != l.name {
			names = append(names, l.name)
		}
	}
	return textutil.AndList(names)
}
