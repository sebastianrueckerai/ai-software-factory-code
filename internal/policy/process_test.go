package policy_test

import (
	"os"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy/policytest"
)

// hasLines reports whether want stands in got as whole lines.
func hasLines(got, want string) bool {
	return strings.Contains("\n"+got+"\n", "\n"+want+"\n")
}

// Every static refusal of the check (stage11-design.md section 3), one
// subtest each: the valid fixture tree plus one change, the exact line.
func TestProcessRefusals(t *testing.T) {
	for name, tc := range policytest.Refusals {
		t.Run(name, func(t *testing.T) {
			files := fixtureTree(t)
			tc.Change(files)
			_, err := policy.ParseTree(files)
			if err == nil {
				t.Fatal("the tree passes")
			}
			if tc.Exact && err.Error() != strings.Join(tc.Want, "\n") {
				t.Errorf("ParseTree error =\n%v\nwant exactly:\n%s", err, strings.Join(tc.Want, "\n"))
			}
			for _, want := range tc.Want {
				if !hasLines(err.Error(), want) {
					t.Errorf("ParseTree error lacks the line\n%s\ngot:\n%v", want, err)
				}
			}
		})
	}
}

// The infra repository's factory/ passes, with INFRA_FACTORY_DIR set to it.
func TestShippedTreePasses(t *testing.T) {
	dir := os.Getenv("INFRA_FACTORY_DIR")
	if dir == "" {
		t.Skip("INFRA_FACTORY_DIR unset")
	}
	files, err := policy.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.ParseTree(files); err != nil {
		t.Fatal(err)
	}
	if err := policy.CheckSchemas(files); err != nil {
		t.Fatal(err)
	}
}
