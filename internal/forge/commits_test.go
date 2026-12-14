package forge_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// shaOf is the path element after marker: Handle's patterns leave no
// PathValue on the request.
func shaOf(r *http.Request, marker string) string {
	_, rest, _ := strings.Cut(r.URL.Path, marker)
	return strings.TrimSuffix(rest, "/status")
}

const companionToken = "companion-tok"

// rangeRepo is sf/range with 120 commits on main after start, oldest first
// in made: made[69] is the one that changes docs/changed.md, the others
// src/fNNN.go. A side branch holds side.go and main one more commit,
// later.go, after it.
type rangeRepo struct {
	f                  *forgetest.Forgejo
	c                  *factoryd.Forgejo
	repo               factoryd.Repo
	start, side, later string
	head               string
	made               []string
}

func newRangeRepo(t *testing.T) rangeRepo {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, "sf/range", map[string]string{"README.md": "r\n"})
	r := rangeRepo{f: f, c: c, repo: factoryd.Repo{Owner: "sf", Name: "range"}, start: f.Branch("sf/range", "main")}
	for i := 1; i <= 120; i++ {
		path := fmt.Sprintf("src/f%03d.go", i)
		if i == 70 {
			path = "docs/changed.md"
		}
		r.made = append(r.made, f.Commit("sf/range", "main", "add "+path+"\n\nbody", map[string]string{path: "x\n"}))
	}
	r.side = f.Commit("sf/range", "side", "side", map[string]string{"side.go": "y\n"})
	r.later = f.Commit("sf/range", "main", "add later.go", map[string]string{"later.go": "z\n"})
	r.head = f.Branch("sf/range", "main")
	return r
}

func TestCommitsBetweenPagesTheRangeNewestFirst(t *testing.T) {
	r := newRangeRepo(t)
	r.f.Reset()
	got, err := r.c.CommitsBetween(t.Context(), "sf", "range", r.start, r.head)
	if err != nil {
		t.Fatal(err)
	}
	// 120 made commits and later.go, three full-or-short pages and the empty one
	if len(got) != 121 {
		t.Fatalf("got %d commits, want 121", len(got))
	}
	if got[0].SHA != r.later || got[0].Subject != "add later.go" || got[0].Parents != 1 {
		t.Errorf("newest = %+v, want later.go on one parent", got[0])
	}
	for i, c := range got[1:] {
		if c.SHA != r.made[119-i] || c.Parents != 1 {
			t.Fatalf("got[%d] = %+v, want %s with one parent", i+1, c, r.made[119-i])
		}
	}
	if got[1].Subject != "add src/f120.go" {
		t.Errorf("subject = %q, want the first line of the message", got[1].Subject)
	}
	reqs := r.f.Requests()
	if len(reqs) != 4 {
		t.Fatalf("%d reads, want 4 pages (50, 50, 21, empty)", len(reqs))
	}
	for i, req := range reqs {
		q := req.Query
		if q.Get("page") != fmt.Sprint(i+1) || q.Get("limit") != "50" || q.Get("sha") != r.head || q.Get("not") != r.start ||
			q.Get("files") != "false" || q.Get("stat") != "false" || q.Get("verification") != "false" {
			t.Errorf("read %d: %v", i, req)
		}
	}
}

func TestCommitsBetweenShortRanges(t *testing.T) {
	r := newRangeRepo(t)
	got, err := r.c.CommitsBetween(t.Context(), "sf", "range", r.head, r.head)
	if err != nil || len(got) != 0 {
		t.Errorf("head..head = %v, %v; want none", got, err)
	}
	got, err = r.c.CommitsBetween(t.Context(), "sf", "range", r.made[117], r.head)
	if err != nil || len(got) != 3 {
		t.Errorf("made[117]..head = %v, %v; want f119, f120 and later.go", got, err)
	}
	if _, err := r.c.CommitsBetween(t.Context(), "sf", "range", "0123456789012345678901234567890123456789", r.head); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown base: %v, want ErrNotFound", err)
	}
}

// listing serves the commits listing of sf/code as total commits, 50 a page,
// and counts its reads.
func listing(f *forgetest.Forgejo, total int, reads *int) {
	f.Handle("GET /api/v1/repos/sf/code/commits", func(w http.ResponseWriter, r *http.Request) {
		*reads++
		page := 1
		fmt.Sscan(r.URL.Query().Get("page"), &page)
		var items []map[string]any
		for i := (page - 1) * 50; i < min(page*50, total); i++ {
			parents := []map[string]string{{"sha": "p"}}
			if i%10 == 9 {
				parents = append(parents, map[string]string{"sha": "q"})
			}
			items = append(items, map[string]any{"sha": fmt.Sprintf("s%d", i), "commit": map[string]string{"message": fmt.Sprintf("c%d\n\nbody", i)}, "parents": parents})
		}
		_ = json.NewEncoder(w).Encode(append([]map[string]any{}, items...))
	})
}

func TestCommitsBetweenStopsAtItsBound(t *testing.T) {
	const bound = 5000
	for _, tc := range []struct {
		total   int
		reads   int
		wantErr string
	}{
		{total: bound, reads: bound/50 + 1},
		{total: bound + 1, reads: bound/50 + 1, wantErr: fmt.Sprintf("more than %d commits between base and head in sf/code", bound)},
	} {
		t.Run(fmt.Sprint(tc.total), func(t *testing.T) {
			f, c := newForge(t)
			reads := 0
			listing(f, tc.total, &reads)
			got, err := c.CommitsBetween(t.Context(), "sf", "code", "base", "head")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil || len(got) != tc.total {
				t.Fatalf("got %d, %v", len(got), err)
			}
			if reads != tc.reads {
				t.Errorf("%d reads, want %d", reads, tc.reads)
			}
		})
	}
}

func TestCommitsBetweenReadsSubjectAndMergeParents(t *testing.T) {
	f, c := newForge(t)
	reads := 0
	listing(f, 120, &reads)
	got, err := c.CommitsBetween(t.Context(), "sf", "code", "base", "head")
	if err != nil || len(got) != 120 {
		t.Fatalf("got %d, %v", len(got), err)
	}
	if got[9] != (factoryd.ComparedCommit{SHA: "s9", Subject: "c9", Parents: 2}) || got[0].Parents != 1 {
		t.Errorf("got[9] = %+v, got[0] = %+v", got[9], got[0])
	}
	if reads != 4 {
		t.Errorf("%d reads, want 4 (50, 50, 20, then the empty page)", reads)
	}
}

func TestChangedBetweenAnswersFalseWhereForgejoAnswers404ForNoCommit(t *testing.T) {
	r := newRangeRepo(t)
	for _, tc := range []struct {
		name       string
		base, path string
		want       bool
	}{
		{"a file in the middle", r.start, "docs/changed.md", true},
		{"the first added", r.start, "src/f001.go", true},
		{"a directory", r.start, "src", true},
		{"a path never touched", r.start, "never.go", false},
		{"a file of another branch", r.start, "side.go", false},
		{"after the change", r.made[69], "docs/changed.md", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.c.ChangedBetween(t.Context(), "sf", "range", tc.base, r.head, tc.path)
			if err != nil || got != tc.want {
				t.Errorf("ChangedBetween(%s) = %v, %v; want %v", tc.path, got, err, tc.want)
			}
		})
	}
}

func TestChangedBetweenAsksForOneCommitNoFileLists(t *testing.T) {
	r := newRangeRepo(t)
	r.f.Reset()
	if _, err := r.c.ChangedBetween(t.Context(), "sf", "range", r.start, r.head, "src"); err != nil {
		t.Fatal(err)
	}
	reqs := r.f.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	q := reqs[0].Query
	if q.Get("limit") != "1" || q.Get("path") != "src" || q.Get("not") != r.start || q.Get("sha") != r.head || q.Get("files") != "false" {
		t.Errorf("query %v", q)
	}
}

func TestChangedBetweenErrors(t *testing.T) {
	r := newRangeRepo(t)
	if _, err := r.c.ChangedBetween(t.Context(), "sf", "range", "0123456789012345678901234567890123456789", r.head, "src"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown base: %v, want ErrNotFound, not the verdict false", err)
	}
	r.f.Handle("GET /api/v1/repos/sf/odd/commits", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	if _, err := r.c.ChangedBetween(t.Context(), "sf", "odd", "a", "b", "p"); err == nil || !strings.Contains(err.Error(), "forgejo commits of p between a and b") {
		t.Errorf("a listing that is no list: %v", err)
	}
}

func TestCommitChangedFiles(t *testing.T) {
	r := newRangeRepo(t)
	got, err := r.c.CommitChangedFiles(t.Context(), "sf", "range", r.made[69])
	if err != nil || len(got) != 1 || got[0] != "docs/changed.md" {
		t.Errorf("= %v, %v; want [docs/changed.md]", got, err)
	}
	multi := r.f.Commit("sf/range", "main", "two", map[string]string{"a.txt": "1", "b/c.txt": "2"})
	got, err = r.c.CommitChangedFiles(t.Context(), "sf", "range", multi)
	if err != nil || len(got) != 2 || got[0] != "a.txt" || got[1] != "b/c.txt" {
		t.Errorf("two files = %v, %v", got, err)
	}
	if _, err := r.c.CommitChangedFiles(t.Context(), "sf", "range", "0123456789012345678901234567890123456789"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown commit: %v", err)
	}
	r.f.Handle("GET /api/v1/repos/sf/odd/git/commits/{sha}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[`)) })
	if _, err := r.c.CommitChangedFiles(t.Context(), "sf", "odd", "abc"); err == nil || !strings.Contains(err.Error(), "forgejo commit abc") {
		t.Errorf("a broken answer: %v", err)
	}
}

func TestHoldsIsWhetherHeadHasShaInItsHistory(t *testing.T) {
	r := newRangeRepo(t)
	for _, tc := range []struct {
		name      string
		head, sha string
		want      bool
	}{
		{"an ancestor", r.head, r.made[10], true},
		{"the head", r.head, r.head, true},
		{"the start", r.head, r.start, true},
		{"a side commit", r.head, r.side, false},
		{"head behind", r.made[10], r.head, false},
		{"side's own ancestor", r.side, r.made[10], true},
		{"side lacks the later commit", r.side, r.later, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.c.Holds(t.Context(), r.repo, tc.head, tc.sha)
			if err != nil || got != tc.want {
				t.Errorf("Holds = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestHoldsAsksForOneCommitAndNamesAnUnknownSha(t *testing.T) {
	r := newRangeRepo(t)
	r.f.Reset()
	if _, err := r.c.Holds(t.Context(), r.repo, r.head, r.made[3]); err != nil {
		t.Fatal(err)
	}
	q := r.f.Requests()[0].Query
	if q.Get("sha") != r.made[3] || q.Get("not") != r.head || q.Get("limit") != "1" || q.Get("files") != "false" {
		t.Errorf("query %v", q)
	}
	if _, err := r.c.Holds(t.Context(), r.repo, r.head, "0123456789012345678901234567890123456789"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown sha: %v, want ErrNotFound", err)
	}
	r.f.Handle("GET /api/v1/repos/sf/odd/commits", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	if _, err := r.c.Holds(t.Context(), factoryd.Repo{Owner: "sf", Name: "odd"}, "h", "s"); err == nil || !strings.Contains(err.Error(), "commits of s not in h") {
		t.Errorf("a listing that is no list: %v", err)
	}
}

func TestMainAtLeast(t *testing.T) {
	r := newRangeRepo(t)
	r.f.AddToken(companionToken, r.f.BotUser)
	ctx := t.Context()
	for _, tc := range []struct {
		name string
		pin  string
		want bool
	}{
		{"far past the pin", r.made[3], true},
		{"the pin at head", r.head, true},
		{"a pin main lost", r.side, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			met, head, err := r.c.MainAtLeast(ctx, companionToken, r.repo, tc.pin)
			if err != nil || met != tc.want || head != r.head {
				t.Errorf("= %v, %q, %v; want %v at %s", met, head, err, tc.want, r.head)
			}
		})
	}
	t.Run("a pin the repository does not know", func(t *testing.T) {
		_, _, err := r.c.MainAtLeast(ctx, companionToken, r.repo, "0123456789012345678901234567890123456789")
		if !errors.Is(err, kernel.ErrNotFound) || !strings.Contains(err.Error(), "companion sf/range") {
			t.Errorf("err = %v, want ErrNotFound naming the companion", err)
		}
	})
	t.Run("a listing that is no list", func(t *testing.T) {
		r.f.Handle("GET /api/v1/repos/sf/odd/commits", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
		_, _, err := r.c.MainAtLeast(ctx, companionToken, factoryd.Repo{Owner: "sf", Name: "odd"}, "s")
		if err == nil || !strings.Contains(err.Error(), "companion sf/odd") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestDefaultHead(t *testing.T) {
	r := newRangeRepo(t)
	r.f.AddToken(companionToken, r.f.BotUser)
	r.f.AddRepo("sf/locked", map[string]string{"a": "b"})
	r.f.Handle("GET /api/v1/repos/sf/empty/commits", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[]`)) })
	head, err := r.c.DefaultHead(t.Context(), companionToken, r.repo)
	if err != nil || head != r.head {
		t.Errorf("= %q, %v; want %s", head, err, r.head)
	}
	for _, name := range []string{"locked", "gone", "empty"} {
		_, err := r.c.DefaultHead(t.Context(), companionToken, factoryd.Repo{Owner: "sf", Name: name})
		if err == nil || !strings.Contains(err.Error(), "companion sf/"+name) {
			t.Errorf("%s: err = %v, want one naming the companion", name, err)
		}
	}
	if _, err := r.c.DefaultHead(t.Context(), "wrong-token", r.repo); err == nil {
		t.Error("a token the forge does not know: no error")
	}
}

func TestDefaultHeadAsksForTheNewestWindowWithTheToken(t *testing.T) {
	r := newRangeRepo(t)
	r.f.AddToken(companionToken, r.f.BotUser)
	r.f.Reset()
	if _, err := r.c.DefaultHead(t.Context(), companionToken, r.repo); err != nil {
		t.Fatal(err)
	}
	req := r.f.Requests()[0]
	if req.Auth != "token "+companionToken || req.Query.Get("limit") != "50" {
		t.Errorf("request %v", req)
	}
}

// history builds sf/hist on main: a.txt c1 (root), b.txt c2, a.txt again c3.
func history(t *testing.T) (*forgetest.Forgejo, *factoryd.Forgejo, [3]string) {
	t.Helper()
	f, c := newForge(t)
	f.AddRepo("sf/hist", nil)
	f.Grant("sf/hist", f.BotUser, "write")
	var s [3]string
	s[0] = f.Commit("sf/hist", "main", "first\n\nbody", map[string]string{"a.txt": "1"})
	s[1] = f.Commit("sf/hist", "main", "second", map[string]string{"b.txt": "2"})
	s[2] = f.Commit("sf/hist", "main", "third\n\nlonger", map[string]string{"a.txt": "3"})
	return f, c, s
}

func TestLatestCommit(t *testing.T) {
	f, c, s := history(t)
	for _, tc := range []struct {
		path, sha, parent string
	}{
		{"a.txt", s[2], s[1]},
		{"b.txt", s[1], s[0]},
	} {
		sha, parent, err := c.LatestCommit(t.Context(), "sf", "hist", "main", tc.path)
		if err != nil || sha != tc.sha || parent != tc.parent {
			t.Errorf("%s = %s, %s, %v; want %s, %s", tc.path, sha, parent, err, tc.sha, tc.parent)
		}
	}
	sha, parent, err := c.LatestCommit(t.Context(), "sf", "hist", s[0], "a.txt")
	if err != nil || sha != s[0] || parent != "" {
		t.Errorf("a root commit = %s, %q, %v; want %s and no parent", sha, parent, err, s[0])
	}
	if _, _, err := c.LatestCommit(t.Context(), "sf", "hist", "main", "never.txt"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a path nothing touched: %v, want ErrNotFound", err)
	}
	f.Handle("GET /api/v1/repos/sf/odd/commits", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(map[string]string{"empty": `[]`, "nosha": `[{"sha":""}]`, "broken": `{}`}[r.URL.Query().Get("path")]))
	})
	for path, want := range map[string]string{"empty": "no commit on main touched empty", "nosha": "no commit on main touched nosha", "broken": "forgejo commits of broken"} {
		if _, _, err := c.LatestCommit(t.Context(), "sf", "odd", "main", path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
		if _, _, err := c.LatestCommitSubject(t.Context(), "sf", "odd", "main", path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("subject %s: %v, want %q", path, err, want)
		}
	}
}

func TestLatestCommitSubject(t *testing.T) {
	_, c, s := history(t)
	sha, subject, err := c.LatestCommitSubject(t.Context(), "sf", "hist", "main", "a.txt")
	if err != nil || sha != s[2] || subject != "third" {
		t.Errorf("= %s, %q, %v; want %s, third", sha, subject, err, s[2])
	}
	if _, _, err := c.LatestCommitSubject(t.Context(), "sf", "hist", "main", "never.txt"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a path nothing touched: %v", err)
	}
}

func TestCommitParentAndParents(t *testing.T) {
	f, c, s := history(t)
	ctx := t.Context()
	if p, err := c.CommitParent(ctx, "sf", "hist", s[2]); err != nil || p != s[1] {
		t.Errorf("CommitParent = %q, %v; want %s", p, err, s[1])
	}
	if p, err := c.CommitParent(ctx, "sf", "hist", s[0]); err != nil || p != "" {
		t.Errorf("CommitParent of the root = %q, %v", p, err)
	}
	if ps, err := c.CommitParents(ctx, "sf", "hist", s[2]); err != nil || len(ps) != 1 || ps[0] != s[1] {
		t.Errorf("CommitParents = %v, %v", ps, err)
	}
	if ps, err := c.CommitParents(ctx, "sf", "hist", s[0]); err != nil || len(ps) != 0 {
		t.Errorf("CommitParents of the root = %v, %v", ps, err)
	}
	for _, call := range []func() error{
		func() error { _, err := c.CommitParent(ctx, "sf", "hist", "ffff"); return err },
		func() error { _, err := c.CommitParents(ctx, "sf", "hist", "ffff"); return err },
		func() error { _, _, err := c.CommitCommitter(ctx, "sf", "hist", "ffff"); return err },
	} {
		if err := call(); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("an unknown commit: %v, want ErrNotFound", err)
		}
	}
	f.Handle("GET /api/v1/repos/sf/odd/git/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		if shaOf(r, "/git/commits/") == "merge" {
			_, _ = w.Write([]byte(`{"parents":[{"sha":"p1"},{"sha":"p2"}],"commit":{"committer":{"email":"m@x"}}}`))
			return
		}
		_, _ = w.Write([]byte(`[`))
	})
	odd := factoryd.Repo{Owner: "sf", Name: "odd"}
	if ps, err := c.CommitParents(ctx, odd.Owner, odd.Name, "merge"); err != nil || len(ps) != 2 || ps[0] != "p1" || ps[1] != "p2" {
		t.Errorf("a merge's parents = %v, %v; want p1 then p2", ps, err)
	}
	if p, err := c.CommitParent(ctx, odd.Owner, odd.Name, "merge"); err != nil || p != "p1" {
		t.Errorf("a merge's first parent = %q, %v", p, err)
	}
	if email, p, err := c.CommitCommitter(ctx, odd.Owner, odd.Name, "merge"); err != nil || email != "m@x" || p != "p1" {
		t.Errorf("CommitCommitter = %q, %q, %v", email, p, err)
	}
	for name, err := range map[string]error{
		"CommitParent":  func() error { _, err := c.CommitParent(ctx, "sf", "odd", "broken"); return err }(),
		"CommitParents": func() error { _, err := c.CommitParents(ctx, "sf", "odd", "broken"); return err }(),
		"CommitCommitter": func() error {
			_, _, err := c.CommitCommitter(ctx, "sf", "odd", "broken")
			return err
		}(),
	} {
		if err == nil || !strings.Contains(err.Error(), "forgejo commit") {
			t.Errorf("%s of a broken answer: %v", name, err)
		}
	}
}

func TestCommitCommitterIsTheEmailOfWhoWroteTheCommit(t *testing.T) {
	f, c := newForge(t)
	f.AddRepo("sf/r", nil)
	f.Grant("sf/r", f.BotUser, "write")
	first, err := c.CommitFiles(t.Context(), "sf", "r", "main", "", factoryd.Attribution{}, "first", []factoryd.FileChange{{Path: "a", Content: []byte("1")}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.CommitFiles(t.Context(), "sf", "r", "main", "", factoryd.Attribution{}, "second", []factoryd.FileChange{{Path: "b", Content: []byte("2")}})
	if err != nil {
		t.Fatal(err)
	}
	email, parent, err := c.CommitCommitter(t.Context(), "sf", "r", second)
	if err != nil || email != f.BotUser+"@factory.local" || parent != first {
		t.Errorf("= %q, %q, %v; want the bot's email and %s", email, parent, err, first)
	}
	if _, parent, err := c.CommitCommitter(t.Context(), "sf", "r", first); err != nil || parent != "" {
		t.Errorf("a root commit's parent = %q, %v", parent, err)
	}
}

// k8sHistory serves the git commits and statuses a TestedCommit walk reads
// from a history keyed by sha, and records the reads.
type k8sCommit struct {
	files  []string
	parent string
	status bool
}

func k8sHistory(t *testing.T, commits map[string]k8sCommit) (*factoryd.Forgejo, *[]string) {
	t.Helper()
	f, c := newForge(t)
	var reads []string
	f.Handle("GET /api/v1/repos/sf/code/git/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		sha := shaOf(r, "/git/commits/")
		reads = append(reads, sha)
		cm, ok := commits[sha]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var files, parents []map[string]string
		for _, p := range cm.files {
			files = append(files, map[string]string{"filename": p})
		}
		if cm.parent != "" {
			parents = append(parents, map[string]string{"sha": cm.parent})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "files": files, "parents": parents})
	})
	f.Handle("GET /api/v1/repos/sf/code/commits/{sha}/status", func(w http.ResponseWriter, r *http.Request) {
		sha := shaOf(r, "/commits/")
		reads = append(reads, "status "+sha)
		var statuses []map[string]string
		if commits[sha].status {
			statuses = append(statuses, map[string]string{"status": "success", "context": "ci / check (push)"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "statuses": statuses})
	})
	return c, &reads
}

func TestTestedCommitWalksPastPushesUnderK8sOnly(t *testing.T) {
	history := map[string]k8sCommit{
		"root":   {},
		"code":   {files: []string{"internal/x.go", "k8s/factoryd.yaml"}, parent: "root", status: true},
		"roll":   {files: []string{"k8s/factoryd.yaml", "k8s/gateway.yaml"}, parent: "code"},
		"none":   {parent: "roll"},
		"tested": {files: []string{"k8s/app.yaml"}, parent: "code", status: true},
	}
	for _, tc := range []struct {
		head, want string
		reads      []string
	}{
		{"code", "code", []string{"code"}},
		{"roll", "code", []string{"roll", "status roll", "code"}},
		{"none", "code", []string{"none", "status none", "roll", "status roll", "code"}},
		{"root", "root", []string{"root"}},
		{"tested", "tested", []string{"tested", "status tested"}},
	} {
		t.Run(tc.head, func(t *testing.T) {
			c, reads := k8sHistory(t, history)
			got, err := c.TestedCommit(t.Context(), factoryd.Repo{Owner: "sf", Name: "code"}, tc.head)
			if err != nil || got != tc.want {
				t.Fatalf("= %q, %v; want %s", got, err, tc.want)
			}
			if strings.Join(*reads, ",") != strings.Join(tc.reads, ",") {
				t.Errorf("reads %v, want %v", *reads, tc.reads)
			}
		})
	}
}

func TestTestedCommitStopsAtItsBound(t *testing.T) {
	const bound = 50
	history := map[string]k8sCommit{}
	for i := 0; i <= bound; i++ {
		history[fmt.Sprint(i)] = k8sCommit{files: []string{"k8s/a.yaml"}, parent: fmt.Sprint(i + 1)}
	}
	c, reads := k8sHistory(t, history)
	_, err := c.TestedCommit(t.Context(), factoryd.Repo{Owner: "sf", Name: "code"}, "0")
	if err == nil || !strings.Contains(err.Error(), "no main CI run stands for it") {
		t.Fatalf("err = %v", err)
	}
	if len(*reads) != 2*bound {
		t.Errorf("%d reads, want %d (a commit and its status, %d times)", len(*reads), 2*bound, bound)
	}
}

func TestTestedCommitErrors(t *testing.T) {
	c, _ := k8sHistory(t, map[string]k8sCommit{"roll": {files: []string{"k8s/a.yaml"}, parent: "gone"}})
	repo := factoryd.Repo{Owner: "sf", Name: "code"}
	if _, err := c.TestedCommit(t.Context(), repo, "missing"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown head: %v", err)
	}
	if _, err := c.TestedCommit(t.Context(), repo, "roll"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a parent that vanished: %v", err)
	}
	f, c2 := newForge(t)
	f.Handle("GET /api/v1/repos/sf/code/git/commits/{sha}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[`)) })
	if _, err := c2.TestedCommit(t.Context(), repo, "x"); err == nil || !strings.Contains(err.Error(), "forgejo commit x") {
		t.Errorf("a broken answer: %v", err)
	}
	f.Handle("GET /api/v1/repos/sf/code2/git/commits/{sha}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"files":[{"filename":"k8s/a"}],"parents":[{"sha":"p"}]}`))
	})
	f.Fail("GET /api/v1/repos/sf/code2/commits/{sha}/status", http.StatusForbidden, `{"message":"no"}`)
	if _, err := c2.TestedCommit(t.Context(), factoryd.Repo{Owner: "sf", Name: "code2"}, "x"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a status read refused: %v", err)
	}
}

// forkedRange is sf/up with a fork of it under the bot: main holds
// base, the fork's branch "task" one commit of its own on top of base.
type forkedRange struct {
	f          *forgetest.Forgejo
	c          *factoryd.Forgejo
	base, task string
}

func newForkedRange(t *testing.T) forkedRange {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, "sf/up", map[string]string{"README.md": "r\n"})
	if err := c.EnsureFork(t.Context(), factoryd.Repo{Owner: "sf", Name: "up"}); err != nil {
		t.Fatal(err)
	}
	r := forkedRange{f: f, c: c, base: f.Branch("sf/up", "main")}
	r.task = f.Commit("factory-agent/up", "task", "task work", map[string]string{"feature.go": "package f\n"})
	return r
}

func TestMergeBaseOfAForkBranchBehindMain(t *testing.T) {
	r := newForkedRange(t)
	r.f.Commit("sf/up", "main", "main moves", map[string]string{"other.go": "package o\n"})
	got, err := r.c.MergeBase(t.Context(), "sf", "up", "factory-agent", r.task)
	if err != nil || got != r.base {
		t.Errorf("= %q, %v; want %s", got, err, r.base)
	}
}

func TestMergeBaseOfACommitMainHoldsIsItself(t *testing.T) {
	r := newForkedRange(t)
	got, err := r.c.MergeBase(t.Context(), "sf", "up", "factory-agent", r.base)
	if err != nil || got != r.base {
		t.Errorf("= %q, %v; want %s", got, err, r.base)
	}
}

func TestMergeBaseAfterMainWasMergedIntoTheBranch(t *testing.T) {
	r := newForkedRange(t)
	main2 := r.f.Commit("sf/up", "main", "main moves", map[string]string{"other.go": "package o\n"})
	// the fork's branch takes main2 in by a merge: two parents outside the compare list
	pr, err := r.c.CreatePullRequest(t.Context(), "sf", "up", "factory-agent:task", "main", "Task", "body")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.UpdatePullRequest(t.Context(), "sf", "up", pr.Number); err != nil {
		t.Fatal(err)
	}
	merged := r.f.Branch("factory-agent/up", "task")
	if len(r.f.Parents("factory-agent/up", merged)) != 2 {
		t.Fatalf("branch head %s is no merge", merged)
	}
	got, err := r.c.MergeBase(t.Context(), "sf", "up", "factory-agent", merged)
	if err != nil || got != main2 {
		t.Errorf("= %q, %v; want %s, the main commit the branch took in", got, err, main2)
	}
}

func TestMergeBaseRefusesWhatCompareCannotTell(t *testing.T) {
	r := newForkedRange(t)
	if _, err := r.c.MergeBase(t.Context(), "sf", "up", "factory-agent", "0123456789012345678901234567890123456789"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown commit: %v", err)
	}
	side := r.f.Commit("sf/up", "side", "side", map[string]string{"s.go": "s"})
	var answer string
	r.f.Handle("GET /api/v1/repos/sf/up/compare/{basehead...}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) })
	for _, tc := range []struct {
		name, body, want string
		is               error
	}{
		{"a list cut short", `{"total_commits":3,"commits":[{"sha":"a"}]}`, "lists 1 of its 3 commits", factoryd.ErrNoMergeBase},
		{"no commit outside the list", `{"total_commits":1,"commits":[{"sha":"a","parents":[{"sha":"a"}]}]}`, "no commit of sf/up's main is an ancestor", factoryd.ErrNoMergeBase},
		{"a base off main", fmt.Sprintf(`{"total_commits":1,"commits":[{"sha":"a","parents":[{"sha":%q}]}]}`, side), "is not on sf/up's main", factoryd.ErrNoMergeBase},
		{"no object", `[`, "forgejo compare of", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer = tc.body
			_, err := r.c.MergeBase(t.Context(), "sf", "up", "factory-agent", r.task)
			if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.is != nil && !errors.Is(err, tc.is)) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestFileAtEscapesThePathAndReadsTheRef(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a b/ä#1%?_test.go": "package a\n"})
	first := f.Branch("sf/r", "main")
	f.Commit("sf/r", "main", "second", map[string]string{"a b/ä#1%?_test.go": "package b\n"})
	f.Reset()
	got, err := c.FileAt(t.Context(), "sf", "r", first, "a b/ä#1%?_test.go")
	if err != nil || string(got) != "package a\n" {
		t.Fatalf("= %q, %v", got, err)
	}
	if want := "/api/v1/repos/sf/r/raw/a%20b/%C3%A4%231%25%3F_test.go"; f.Requests()[0].Path != want {
		t.Errorf("path %q, want %q", f.Requests()[0].Path, want)
	}
	if f.Requests()[0].Query.Get("ref") != first {
		t.Errorf("query %v", f.Requests()[0].Query)
	}
	if got, err := c.FileAt(t.Context(), "sf", "r", "main", "a b/ä#1%?_test.go"); err != nil || string(got) != "package b\n" {
		t.Errorf("at main = %q, %v", got, err)
	}
	if _, err := c.FileAt(t.Context(), "sf", "r", "main", "missing.go"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing file: %v", err)
	}
	_ = url.Values{}
}
