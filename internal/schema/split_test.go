package schema

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var leadingKeyword = regexp.MustCompile(`^(?i)(CREATE|ALTER|INSERT|UPDATE|DELETE|DROP|COMMENT|GRANT|WITH|DO)\b`)

// Every statement of every migration file starts with a SQL keyword, so no comment fragment can
// reach the database. WITH and DO count as statements of their own.
func TestEveryMigrationFileSplitsIntoRealStatements(t *testing.T) {
	filesWalked := 0
	for _, set := range sets {
		entries, err := fs.ReadDir(files, "migrations/"+set)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".sql" {
				continue
			}
			name := set + "/" + e.Name()
			text, err := files.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			stmts := splitStatements(string(text))
			if len(stmts) == 0 {
				t.Errorf("%s: no statements", name)
			}
			for i, s := range stmts {
				if !leadingKeyword.MatchString(s) {
					t.Errorf("%s statement %d does not start with a SQL keyword: %q", name, i, firstLine(s))
				}
			}
			filesWalked++
		}
	}
	if filesWalked == 0 {
		t.Fatal("no migration files walked")
	}
}

func firstLine(s string) string {
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		return s[:nl]
	}
	return s
}
