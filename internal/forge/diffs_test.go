package forge_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// A diff past the 1 MiB read is cut at max or at the read, and says so; the
// whole-diff read keeps what the cut one loses.
func TestPullRequestDiffPastTheReadLimitIsCut(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	body := strings.Repeat("d", 3<<19)
	set := serveDiff(f, body)
	for _, tc := range []struct {
		max, n int
	}{{48 << 10, 48 << 10}, {1 << 20, 1 << 20}, {2 << 20, 1 << 20}} {
		got, err := c.PullRequestDiff(ctx, "sf", "repo", 7, tc.max)
		want := body[:tc.n] + "\n… (diff cut at " + itoa(int64(tc.n)) + " bytes of more than 1 MiB)"
		if err != nil || got != want {
			t.Errorf("max %d: %d bytes, %v; want %d bytes cut at %d", tc.max, len(got), err, len(want), tc.n)
		}
	}
	// the two files of 700 KiB are read whole by the file split
	set(diffOf("a.go", 700<<10) + diffOf("b.go", 700<<10))
	files, err := c.PullRequestFileDiffs(ctx, "sf", "repo", 7)
	if err != nil || len(files) != 2 || files[0].Path != "a.go" || files[1].Path != "b.go" {
		t.Fatalf("files %d, %v", len(files), err)
	}
	for _, d := range files {
		if len(d.Text) != 700<<10 || strings.Contains(d.Text, "diff cut") {
			t.Fatalf("%s: %d bytes, cut note %v", d.Path, len(d.Text), strings.Contains(d.Text, "diff cut"))
		}
	}
}

// The file split reads up to 8 MiB and refuses a byte more with
// ErrDiffTooLong itself, which no retry changes.
func TestPullRequestFileDiffsPastEightMiBIsDiffTooLong(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	set := serveDiff(f, "")
	for _, tc := range []struct {
		name string
		size int
		long bool
	}{{"8 MiB", 8 << 20, false}, {"8 MiB and a byte", 8<<20 + 1, true}} {
		set(diffOf("a.go", tc.size))
		files, err := c.PullRequestFileDiffs(ctx, "sf", "repo", 7)
		switch {
		case tc.long && (err != factoryd.ErrDiffTooLong || files != nil):
			t.Fatalf("%s: %d files, %v; want ErrDiffTooLong", tc.name, len(files), err)
		case !tc.long && (err != nil || len(files) != 1 || len(files[0].Text) != tc.size):
			t.Fatalf("%s: %d files, %v", tc.name, len(files), err)
		}
	}
	if want := "the diff is longer than 8 MiB, the most factoryd reads: review the change yourself, or replan the card"; factoryd.ErrDiffTooLong.Error() != want {
		t.Fatalf("message %q", factoryd.ErrDiffTooLong)
	}
}
