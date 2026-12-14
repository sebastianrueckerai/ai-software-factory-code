package forge_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// serveDiff answers the diff of pull request 7 of sf/repo with the body
// its setter last set.
func serveDiff(f *forgetest.Forgejo, body string) (set func(string)) {
	var mu sync.Mutex
	f.Handle("GET /api/v1/repos/sf/repo/pulls/7.diff", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(body))
	})
	return func(b string) { mu.Lock(); body = b; mu.Unlock() }
}

// diffOf is the diff of one added file name, exactly size bytes long.
func diffOf(name string, size int) string {
	head := "diff --git a/" + name + " b/" + name + "\nnew file mode 100644\n--- /dev/null\n+++ b/" + name + "\n@@ -0,0 +1 @@\n+"
	return head + strings.Repeat("x", size-len(head)-1) + "\n"
}

// The diff of a real pull request carries each changed file with its
// lines, and the file list splits per file with its added and removed
// counts.
func TestPullRequestDiffAndItsFileSplit(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"keep.txt": "one\ntwo\nthree\n", "gone.txt": "g\n"})
	f.Commit("sf/r", "factory/t1", "w", map[string]string{"keep.txt": "one\n2\nthree\nfour\n", "new.txt": "n\n"})
	pr := f.AddPull("sf/r", "", "factory/t1", "main", f.BotUser, "T")

	diff, err := c.PullRequestDiff(ctx, "sf", "r", pr.Number, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"diff --git a/keep.txt b/keep.txt", "-two", "+2", "+four", "diff --git a/new.txt b/new.txt", "+n"} {
		if !strings.Contains(diff, want) {
			t.Fatalf("diff lacks %q:\n%s", want, diff)
		}
	}
	files, err := c.PullRequestFileDiffs(ctx, "sf", "r", pr.Number)
	if err != nil || len(files) != 2 {
		t.Fatalf("files %+v, %v; want two", files, err)
	}
	by := map[string][2]int{}
	for _, d := range files {
		if !strings.HasPrefix(d.Text, "diff --git a/"+d.Path) {
			t.Fatalf("text of %s opens %q", d.Path, d.Text[:30])
		}
		by[d.Path] = [2]int{d.Added, d.Removed}
	}
	if by["keep.txt"] != [2]int{2, 1} || by["new.txt"] != [2]int{1, 0} {
		t.Fatalf("counts %v, want keep.txt +2 -1 and new.txt +1 -0", by)
	}
	if _, err := c.PullRequestDiff(ctx, "sf", "r", 99, 10); err == nil {
		t.Fatal("the diff of a missing pull request read")
	}
	if _, err := c.PullRequestFileDiffs(ctx, "sf", "r", 99); err == nil {
		t.Fatal("the file diffs of a missing pull request read")
	}
}

// A diff longer than max is cut at max with a note of what was cut; one
// that fits is whole.
func TestPullRequestDiffIsCutAtMax(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	serveDiff(f, "0123456789")
	for _, tc := range []struct {
		max  int
		want string
	}{
		{20, "0123456789"},
		{10, "0123456789"},
		{4, "0123\n… (diff cut at 4 of 10 bytes)"},
		{0, "\n… (diff cut at 0 of 10 bytes)"},
	} {
		got, err := c.PullRequestDiff(ctx, "sf", "repo", 7, tc.max)
		if err != nil || got != tc.want {
			t.Errorf("max %d: %q, %v; want %q", tc.max, got, err, tc.want)
		}
	}
}
