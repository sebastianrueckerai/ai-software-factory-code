package factoryd

import (
	"errors"
	"strings"
	"testing"
)

// fakeRulesGit answers the two calls the test rule makes: the recursive
// listing and one show per file. Keys are "ls-tree -r --name-only <ref>"
// and "show <ref>:<path>".
type fakeRulesGit map[string]string

func (f fakeRulesGit) Git(dir string, args ...string) (string, error) {
	key := strings.Join(args, " ")
	out, ok := f[key]
	if !ok {
		return "", errors.New("fakeRulesGit: no answer for " + key)
	}
	return out, nil
}

func (f fakeRulesGit) RunGit(dir string, env []string, args ...string) (string, error) {
	return f.Git(dir, args...)
}

const goBase = `package foo

func TestA(t *testing.T) {}
func TestB(t *testing.T) {}
func helper(t *testing.T) {}
`

const goHeadLost = `package foo

func TestA(t *testing.T) {}
`

const goHeadRenamed = `package foo

func TestA(t *testing.T) {}
func TestB2(t *testing.T) {}
`

const goHeadAdded = `package foo

func TestA(t *testing.T) {}
func TestB(t *testing.T) {}
func TestC(t *testing.T) {}
`

const jsBase = `describe("x", () => {
  it("opens the page", () => {});
  test('saves the form', () => {});
})
`

const jsHeadLost = `describe("x", () => {
  test('saves the form', () => {});
})
`

func listing(files ...string) string { return strings.Join(files, "\n") + "\n" }

func rulesFake(baseFiles, headFiles map[string]string) fakeRulesGit {
	f := fakeRulesGit{}
	var bl, hl []string
	for path, body := range baseFiles {
		bl = append(bl, path)
		f["show base:"+path] = body
	}
	for path, body := range headFiles {
		hl = append(hl, path)
		f["show head:"+path] = body
	}
	f["ls-tree -r --name-only base"] = listing(bl...)
	f["ls-tree -r --name-only head"] = listing(hl...)
	return f
}

// A base with TestA and TestB and a head with TestA alone is refused with
// the plan's sentence; a rename of TestB to TestB2 is refused the same
// way; a deleted file and an added TestC pass; a lost it( title refuses.
func TestRefuseRemovedTests(t *testing.T) {
	files := func(base, head map[string]string) fakeRulesGit {
		return rulesFake(base, head)
	}
	err := RefuseRemovedTests(files(map[string]string{"internal/foo/bar_test.go": goBase}, map[string]string{"internal/foo/bar_test.go": goHeadLost}), "own", "base", "head")
	if err == nil {
		t.Fatal("a lost TestB must refuse the push")
	}
	if want := "refusing to push: internal/foo/bar_test.go lost TestB, which the base holds: put it back, or call escalate if the card needs it gone"; err.Error() != want {
		t.Errorf("refusal = %q, want %q", err.Error(), want)
	}
	err = RefuseRemovedTests(files(map[string]string{"internal/foo/bar_test.go": goBase}, map[string]string{"internal/foo/bar_test.go": goHeadRenamed}), "own", "base", "head")
	if err == nil || !strings.Contains(err.Error(), "lost TestB") {
		t.Errorf("a rename is a loss: err = %v", err)
	}
	err = RefuseRemovedTests(files(map[string]string{"internal/foo/bar_test.go": goBase, "web/app.test.ts": jsBase}, map[string]string{"web/app.test.ts": jsHeadLost}), "own", "base", "head")
	if err == nil || !strings.Contains(err.Error(), "web/app.test.ts lost opens the page") {
		t.Errorf("a lost it( title must refuse: err = %v", err)
	}
	for name, head := range map[string]string{"deleted": "", "added": goHeadAdded} {
		base := map[string]string{"internal/foo/bar_test.go": goBase}
		hf := map[string]string{}
		if head != "" {
			hf["internal/foo/bar_test.go"] = head
		}
		if err := RefuseRemovedTests(files(base, hf), "own", "base", "head"); err != nil {
			t.Errorf("%s: err = %v, want nil", name, err)
		}
	}
}
