package forge_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var sfr = kernel.Repo{Owner: "sf", Name: "r"}

// The branch is found by its head repository: a pull request from a
// stranger's fork of the same branch name is not the factory's.
func TestFindOpenPullRequestForBranchMatchesTheHeadRepository(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n"})
	if err := c.EnsureFork(ctx, sfr); err != nil {
		t.Fatal(err)
	}
	fork := c.Fork(sfr)
	f.Commit(fork.String(), "factory/t1", "fork work", map[string]string{"f.txt": "f\n"})
	f.Commit("sf/r", "factory/other", "other", map[string]string{"o.txt": "o\n"})
	f.Commit("sf/r", "factory/t1", "same name, own repo", map[string]string{"s.txt": "s\n"})
	f.AddPull("sf/r", "", "factory/other", "main", f.BotUser, "other")
	own := f.AddPull("sf/r", "", "factory/t1", "main", f.BotUser, "own")
	forked := f.AddPull("sf/r", fork.String(), "factory/t1", "main", f.BotUser, "forked")

	got, err := c.FindOpenPullRequestForBranch(ctx, "sf", "r", fork, "factory/t1")
	if err != nil || got == nil || got.Number != forked.Number || got.HeadRepo != fork.String() || got.HeadSHA != f.Branch(fork.String(), "factory/t1") {
		t.Fatalf("fork match = %+v, %v; want #%d", got, err, forked.Number)
	}
	got, err = c.FindOpenPullRequestForBranch(ctx, "sf", "r", sfr, "factory/t1")
	if err != nil || got == nil || got.Number != own.Number {
		t.Fatalf("own match = %+v, %v; want #%d", got, err, own.Number)
	}
	got, err = c.FindOpenPullRequestForBranch(ctx, "sf", "r", fork, "factory/other")
	if err != nil || got != nil {
		t.Fatalf("no match = %+v, %v; want nil, nil", got, err)
	}
}
