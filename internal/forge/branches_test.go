package forge_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

func TestBranchHeadSHAAndDefaultBranchHeadSHA(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	main := f.Branch("sf/r", "main")
	other := f.Commit("sf/r", "feature/x", "on x", map[string]string{"x": "1"})
	ctx := t.Context()
	if got, err := c.BranchHeadSHA(ctx, "sf", "r", "main"); err != nil || got != main {
		t.Errorf("main = %q, %v; want %s", got, err, main)
	}
	f.Reset()
	if got, err := c.BranchHeadSHA(ctx, "sf", "r", "feature/x"); err != nil || got != other {
		t.Errorf("feature/x = %q, %v; want %s", got, err, other)
	}
	if got := f.Requests()[0].Path; got != "/api/v1/repos/sf/r/branches/feature%2Fx" {
		t.Errorf("a slash in the branch name went as %q, want it escaped", got)
	}
	if _, err := c.BranchHeadSHA(ctx, "sf", "r", "nope"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing branch: %v, want ErrNotFound", err)
	}
	f.Handle("GET /api/v1/repos/sf/odd/branches/main", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[`)) })
	if _, err := c.BranchHeadSHA(ctx, "sf", "odd", "main"); err == nil || !strings.Contains(err.Error(), "forgejo branch head sf/odd/main") {
		t.Errorf("a broken answer: %v", err)
	}
	// the default branch is the repository's own, read when the caller does not know it
	f.AddRepo("sf/trunk", nil)
	f.Grant("sf/trunk", f.BotUser, "read")
	f.Repo("sf/trunk").DefaultBranch = "trunk"
	trunk := f.Commit("sf/trunk", "trunk", "first", map[string]string{"a": "1"})
	for _, branch := range []string{"", "trunk"} {
		if got, err := c.DefaultBranchHeadSHA(ctx, "sf", "trunk", branch); err != nil || got != trunk {
			t.Errorf("DefaultBranchHeadSHA(%q) = %q, %v; want %s", branch, got, err, trunk)
		}
	}
	if _, err := c.DefaultBranchHeadSHA(ctx, "sf", "absent", ""); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an absent repository: %v", err)
	}
}

func TestRepoDefaultBranch(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	if got, err := c.RepoDefaultBranch(t.Context(), "sf", "r"); err != nil || got != "main" {
		t.Errorf("= %q, %v; want main", got, err)
	}
	if _, err := c.RepoDefaultBranch(t.Context(), "sf", "absent"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an absent repository: %v", err)
	}
	f.Handle("GET /api/v1/repos/sf/odd", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[`)) })
	if _, err := c.RepoDefaultBranch(t.Context(), "sf", "odd"); err == nil || !strings.Contains(err.Error(), "forgejo repo default branch sf/odd") {
		t.Errorf("a broken answer: %v", err)
	}
}

func TestDeleteBranchLooksBeforeItDeletes(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	f.Commit("sf/r", "factory/t1", "work", map[string]string{"b": "1"})
	f.Reset()
	if err := c.DeleteBranch(t.Context(), "sf", "r", "factory/t1"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.Calls("GET", "DELETE"), "\n"); !strings.HasPrefix(got, "GET /api/v1/repos/sf/r/branches/factory%2Ft1") || !strings.Contains(got, "DELETE /api/v1/repos/sf/r/branches/factory%2Ft1") {
		t.Errorf("calls = %q, want the lookup then the delete of the escaped branch", got)
	}
	if got := f.Branch("sf/r", "factory/t1"); got != "" {
		t.Errorf("the branch still points at %s", got)
	}
	f.Reset()
	if err := c.DeleteBranch(t.Context(), "sf", "r", "factory/t1"); err != nil {
		t.Errorf("a branch that was never pushed or is gone: %v", err)
	}
	if got := f.Calls("DELETE"); len(got) != 0 {
		t.Errorf("deleted a branch that is absent: %v", got)
	}
}

func TestDeleteBranchOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		get, del     int
		calls        int
		wantErr, not bool
	}{
		{"vanished between the lookup and the delete", 200, 404, 2, false, false},
		{"refused", 200, 500, 2, true, false},
		{"the lookup is refused", 403, 204, 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newForge(t)
			calls := 0
			f.Handle("GET /api/v1/repos/sf/r/branches/b", func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(tc.get)
				_, _ = w.Write([]byte(`{"commit":{"id":"abc"}}`))
			})
			f.Handle("DELETE /api/v1/repos/sf/r/branches/b", func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(tc.del)
			})
			err := c.DeleteBranch(t.Context(), "sf", "r", "b")
			if (err != nil) != tc.wantErr || calls != tc.calls {
				t.Errorf("err = %v after %d calls; want error %v after %d", err, calls, tc.wantErr, tc.calls)
			}
		})
	}
}

func TestDeleteBranchRefusesTheDefaultBranch(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	if err := c.DeleteBranch(t.Context(), "sf", "r", "main"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("err = %v, want ErrRefused", err)
	}
	if f.Branch("sf/r", "main") == "" {
		t.Error("main is gone")
	}
}

func TestCopyBranch(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	repo := factoryd.Repo{Owner: "sf", Name: "r"}
	work := f.Commit("sf/r", "work", "w", map[string]string{"w": "1"})
	ctx := t.Context()
	if err := c.CopyBranch(ctx, repo, "work", "copy"); err != nil {
		t.Fatal(err)
	}
	if got := f.Branch("sf/r", "copy"); got != work {
		t.Errorf("copy at %q, want %s", got, work)
	}
	f.Commit("sf/r", "work", "more", map[string]string{"w": "2"})
	f.Reset()
	if err := c.CopyBranch(ctx, repo, "work", "copy"); err != nil {
		t.Errorf("a target that exists is kept: %v", err)
	}
	if f.Branch("sf/r", "copy") != work || len(f.Calls()) != 0 {
		t.Errorf("an existing copy was touched: at %s, calls %v", f.Branch("sf/r", "copy"), f.Calls())
	}
	if err := c.CopyBranch(ctx, repo, "absent", "copy2"); err != nil {
		t.Errorf("a source that does not exist is nothing to do: %v", err)
	}
	if f.Branch("sf/r", "copy2") != "" {
		t.Error("made a branch from a source that does not exist")
	}
	f.Fail("GET /api/v1/repos/sf/locked/branches/to", 403, `{"message":"no"}`)
	if err := c.CopyBranch(ctx, factoryd.Repo{Owner: "sf", Name: "locked"}, "a", "to"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a refused lookup: %v, want ErrRefused", err)
	}
}

func TestCreateBranchAt(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	repo := factoryd.Repo{Owner: "sf", Name: "r"}
	first := f.Branch("sf/r", "main")
	f.Commit("sf/r", "main", "second", map[string]string{"a": "2"})
	if err := c.CreateBranchAt(t.Context(), repo, "old", first); err != nil {
		t.Fatal(err)
	}
	if got := f.Branch("sf/r", "old"); got != first {
		t.Errorf("old at %q, want the commit %s", got, first)
	}
	if err := c.CreateBranchAt(t.Context(), repo, "viaBranch", "main"); err != nil || f.Branch("sf/r", "viaBranch") != f.Branch("sf/r", "main") {
		t.Errorf("at a branch name: %v", err)
	}
	if err := c.CreateBranchAt(t.Context(), repo, "old", first); err == nil {
		t.Error("a branch that exists: no error")
	}
	if err := c.CreateBranchAt(t.Context(), repo, "x", "0123456789012345678901234567890123456789"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown ref: %v, want ErrNotFound", err)
	}
}
