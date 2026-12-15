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

// A new migration is named by its UTC time, so parallel branches never pick the same name; the
// numbered names up to factoryd/0036 and gateway/0010 are recorded in schema_migrations and stay.
func TestMigrationNames(t *testing.T) {
	if f := migrationNameFindings(files); len(f) > 0 {
		t.Fatalf("shipped migrations: %v", f)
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
