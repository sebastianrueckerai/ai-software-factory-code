package schema

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func migrationNameFindings(fsys fs.FS) []string {
	var out []string
	for _, set := range sets {
		entries, err := fs.ReadDir(fsys, "migrations/"+set)
		if err != nil {
			out = append(out, err.Error())
			continue
		}
		seen := map[string]string{}
		for _, e := range entries {
			name := set + "/" + e.Name()
			if f := nameFault(set, e.Name()); f != "" {
				out = append(out, name+": "+f)
				continue
			}
			prefix, _, _ := strings.Cut(e.Name(), "_")
			if first, ok := seen[prefix]; ok {
				out = append(out, name+" shares "+prefix+" with "+first)
			}
			seen[prefix] = name
		}
	}
	return out
}

// A new migration is named by its UTC time, so parallel branches never
// pick the same name; the numbered names up to factoryd/0036 and
// gateway/0010 are recorded in schema_migrations and stay.
func TestMigrationNames(t *testing.T) {
	if f := migrationNameFindings(files); len(f) > 0 {
		t.Fatalf("shipped migrations: %v", f)
	}
	for _, tc := range []struct {
		name  string
		plant []string
		bad   string // the planted file the one finding names; "" for none
	}{
		{"a timestamp name passes", []string{"factoryd/20261001120000_lanes.sql"}, ""},
		{"the next number", []string{"factoryd/0037_lanes.sql"}, "factoryd/0037_lanes.sql"},
		{"the gateway's next number", []string{"gateway/0011_x.sql"}, "gateway/0011_x.sql"},
		{"a frozen number again", []string{"factoryd/0036_again.sql"}, "factoryd/0036_again.sql"},
		{"thirteen digits", []string{"factoryd/2026100112000_x.sql"}, "factoryd/2026100112000_x.sql"},
		{"an upper-case slug", []string{"factoryd/20261001120000_Lanes.sql"}, "factoryd/20261001120000_Lanes.sql"},
		{"no slug", []string{"factoryd/20261001120000.sql"}, "factoryd/20261001120000.sql"},
		{"month 13", []string{"factoryd/20261301120000_x.sql"}, "factoryd/20261301120000_x.sql"},
		{"two equal timestamps", []string{"factoryd/20261001120000_a.sql", "factoryd/20261001120000_b.sql"}, "factoryd/20261001120000_b.sql"},
		{"equal timestamps in two sets", []string{"factoryd/20261001120000_a.sql", "gateway/20261001120000_a.sql"}, ""},
		{"an upper-case extension", []string{"factoryd/20261203130000_x.SQL"}, "factoryd/20261203130000_x.SQL"},
		{"a hidden file", []string{"factoryd/.20261203130000_x.sql"}, "factoryd/.20261203130000_x.sql"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.CopyFS(dir, files); err != nil {
				t.Fatal(err)
			}
			for _, p := range tc.plant {
				if err := os.WriteFile(filepath.Join(dir, "migrations", p), []byte("SELECT 1;\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f := migrationNameFindings(os.DirFS(dir))
			switch {
			case tc.bad == "" && len(f) != 0:
				t.Fatalf("findings = %v, want none", f)
			case tc.bad != "" && (len(f) != 1 || !strings.Contains(f[0], tc.bad)):
				t.Fatalf("findings = %v, want one naming %s", f, tc.bad)
			}
		})
	}
}

// Migrate applies no entry of a set whose name is no migration's, so a
// file that the checks of a migration pass by, such as one ending in
// .SQL, stops the boot and every test that migrates a database.
func TestMigrationsRefuseAMisnamedEntry(t *testing.T) {
	if _, err := migrations(files); err != nil {
		t.Fatalf("shipped migrations: %v", err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, files); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "migrations", "factoryd", "20261203130000_x.SQL"), []byte("DROP TABLE tasks;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	names, err := migrations(os.DirFS(dir))
	if err == nil || !strings.Contains(err.Error(), "migration factoryd/20261203130000_x.SQL: not <UTC yyyymmddhhmmss>_<slug>.sql") {
		t.Fatalf("migrations = %d names, %v; want the refusal naming factoryd/20261203130000_x.SQL", len(names), err)
	}
}
