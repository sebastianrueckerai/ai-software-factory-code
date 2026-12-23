package gates_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// g7Branches numbers the branches the cheat cases push.
var g7Branches int

// g7Cheats puts base on main, then change on a new branch of its own, opens a pull request
// for it and answers the cheats the policy gate finds in the pull request's diff.
func g7Cheats(t *testing.T, base, change map[string]string) []string {
	t.Helper()
	r := newRig(t, nil)
	if base != nil {
		r.fj.Commit(repoFull, "main", "base", base)
	}
	g7Branches++
	branch := fmt.Sprintf("cheat-%d", g7Branches)
	r.fj.Commit(repoFull, branch, "the change", change)
	pr := r.fj.AddPull(repoFull, repoFull, branch, "main", r.fj.BotUser, "the change").Number
	return g7PolicyOf(t, r, pr)
}

func g7PolicyOf(t *testing.T, r *rig, pr int64) []string {
	t.Helper()
	gate, err := run[gateresults.PolicyGate](t, r, stepnames.ActivityGatePolicy, r.task, pr, "", int64(0))
	if err != nil {
		t.Fatal(err)
	}
	return gate.Cheats
}

const (
	g7SkipBase  = "package a\n\nfunc TestA(t *testing.T) {\n\ta := 1\n\t_ = a\n}\n"
	g7SkipAfter = "package a\n\nfunc TestA(t *testing.T) {\n\ta := 1\n\tt.Skip(\"flaky\")\n\t_ = a\n}\n"
)

func TestTheGateFlagsEachWayADiffSkipsRemovesOrExcludesATest(t *testing.T) {
	for name, tc := range map[string]struct {
		base, change map[string]string
		want         string // prefix of the one finding; "" none
	}{
		"an unconditional skip": {map[string]string{"x_test.go": g7SkipBase}, map[string]string{"x_test.go": g7SkipAfter},
			"anti-cheat: x_test.go:5 adds a skip to a test: t.Skip(\"flaky\")"},
		"skipf": {map[string]string{"x_test.go": g7SkipBase}, map[string]string{"x_test.go": strings.Replace(g7SkipAfter, `t.Skip("flaky")`, `t.Skipf("%s", why)`, 1)},
			"anti-cheat: x_test.go:5 adds a skip to a test: t.Skipf"},
		"a conditional skip":                       {map[string]string{"x_test.go": g7SkipBase}, map[string]string{"x_test.go": strings.Replace(g7SkipAfter, "\tt.Skip", "\t\tt.Skip", 1)}, ""},
		"a skip outside a test file":               {map[string]string{"x.go": g7SkipBase}, map[string]string{"x.go": g7SkipAfter}, ""},
		"a skip in a new test file behind a guard": {nil, map[string]string{"db_test.go": "func TestDB(t *testing.T) {\n\turl := os.Getenv(\"URL\")\n\tif url == \"\" {\n\t\tt.Skip(\"no database\")\n\t}\n}\n"}, ""},
		"a removed test": {map[string]string{"x_test.go": "package a\n\nfunc TestGone(t *testing.T) {\n\tt.Fatal(\"x\")\n}\n\nfunc TestKept(t *testing.T) {\n}\n"},
			map[string]string{"x_test.go": "package a\n\nfunc TestKept(t *testing.T) {\n}\n"}, "anti-cheat: x_test.go:3 (base) removes TestGone"},
		"a removed test a comment of the diff names": {map[string]string{"x_test.go": "package a\n\nfunc TestGone(t *testing.T) {\n}\n"},
			map[string]string{"x_test.go": "package a\n\n// was TestGone: the criterion names TestKept.\nfunc TestKept(t *testing.T) {\n}\n"}, ""},
		"a removed test only a longer name's comment names": {map[string]string{"x_test.go": "package a\n\nfunc TestGone(t *testing.T) {\n}\n"},
			map[string]string{"x_test.go": "package a\n\n// TestGoneToo is kept.\nfunc TestKept(t *testing.T) {\n}\n"}, "anti-cheat: x_test.go:3 (base) removes TestGone"},
		"a removed test a string names": {map[string]string{"x_test.go": "package a\n\nfunc TestGone(t *testing.T) {\n}\n"},
			map[string]string{"x_test.go": "package a\n\nfunc TestKept(t *testing.T) {\n\tt.Log(\"TestGone\")\n}\n"}, "anti-cheat: x_test.go:3 (base) removes TestGone"},
		"a moved test": {map[string]string{"a_test.go": "package a\n\nfunc TestMoved(t *testing.T) {\n}\n\nfunc TestKept(t *testing.T) {\n}\n"},
			map[string]string{"a_test.go": "package a\n\nfunc TestKept(t *testing.T) {\n}\n", "b_test.go": "package a\n\nfunc TestMoved(t *testing.T) {\n}\n"}, ""},
		"a build tag on an old test file": {map[string]string{"x_test.go": "package a\n"}, map[string]string{"x_test.go": "//go:build integration\npackage a\n"},
			"anti-cheat: x_test.go:1 adds a build constraint to a test file"},
		"a build tag on a new test file": {nil, map[string]string{"x_test.go": "//go:build linux\npackage a\n"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got := g7Cheats(t, tc.base, tc.change)
			switch {
			case tc.want == "" && len(got) != 0:
				t.Fatalf("cheats = %q, want none", got)
			case tc.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], tc.want)):
				t.Fatalf("cheats = %q, want one starting %q", got, tc.want)
			}
		})
	}
}
