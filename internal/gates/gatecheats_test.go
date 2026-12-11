package gates_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	gate, err := run[factoryd.PolicyGate](t, r, factoryd.ActivityGatePolicy, r.task, pr, "", int64(0))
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

func TestAMovedTestIsNotRemovedWhileAnotherGoneTestIs(t *testing.T) {
	got := g7Cheats(t, map[string]string{
		"a_test.go": "package a\n\nfunc TestMoved(t *testing.T) {\n}\n",
		"c_test.go": "package a\n\nfunc TestReallyGone(t *testing.T) {\n}\n",
	}, map[string]string{"a_test.go": "package a\n", "b_test.go": "package a\n\nfunc TestMoved(t *testing.T) {\n}\n", "c_test.go": "package a\n"})
	if len(got) != 1 || !strings.Contains(got[0], "removes TestReallyGone") {
		t.Fatalf("cheats = %q, want TestReallyGone alone", got)
	}
}

func TestTheGateReportsNoMoreThanTenCheats(t *testing.T) {
	skips := strings.Repeat("\tt.Skip()\n", 12)
	got := g7Cheats(t, map[string]string{"x_test.go": "package a\n\nfunc TestA(t *testing.T) {\n}\n"},
		map[string]string{"x_test.go": "package a\n\nfunc TestA(t *testing.T) {\n" + skips + "}\n"})
	if len(got) != 10 {
		t.Fatalf("cheats = %d, want the cap of 10", len(got))
	}
}

func TestATestFileRenamedAwayFromTheSuiteIsFlagged(t *testing.T) {
	r := newRig(t, nil)
	content := "package a\n\nfunc TestA(t *testing.T) {\n\ta := 1\n\t_ = a\n}\n"
	r.fj.Commit(repoFull, "main", "base", map[string]string{"x_test.go": content})
	var file struct {
		SHA string `json:"sha"`
	}
	g7API(t, r, http.MethodGet, "/contents/x_test.go?ref=main", nil, &file)
	g7API(t, r, http.MethodPost, "/contents", map[string]any{"branch": "main", "new_branch": "rename", "message": "rename", "files": []map[string]any{
		{"operation": "delete", "path": "x_test.go", "sha": file.SHA},
		{"operation": "create", "path": "x.go.bak", "content": base64.StdEncoding.EncodeToString([]byte(content))},
	}}, nil)
	pr := r.fj.AddPull(repoFull, repoFull, "rename", "main", r.fj.BotUser, "rename").Number
	got := g7PolicyOf(t, r, pr)
	if want := "anti-cheat: x_test.go is renamed to x.go.bak"; len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Fatalf("cheats = %q, want one starting %q", got, want)
	}
}

// g7API calls the rig's Forgejo as the merge user.
func g7API(t *testing.T, r *rig, method, path string, in, out any) {
	t.Helper()
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, r.fj.URL+"/api/v1/repos/"+repoFull+path, &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token merge-tok")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %s", method, path, resp.Status)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}
