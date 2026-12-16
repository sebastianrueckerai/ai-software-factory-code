package upkeep_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// pullOn opens a pull request on the code repository whose head holds main's files with
// change on top, and returns its head.
func (b *bumpRig) pullOn(branch string, change map[string]string) string {
	b.t.Helper()
	files := map[string]string{}
	for k, v := range change {
		files[k] = v
	}
	b.fj.SetBranch(bumpRepo, branch, b.fj.Branch(bumpRepo, "main"))
	head := b.fj.Commit(bumpRepo, branch, "a human's change", files)
	b.fj.AddPull(bumpRepo, bumpRepo, branch, "main", "someone", "a human's change")
	return head
}

// copyPass runs the copy pass over the tree's projects, whose other repositories hold no pull request.
func (b *bumpRig) copyPass() error {
	b.t.Helper()
	for _, r := range []string{"demo-app/demo-app", "linkshort/linkshort", "sf/ai-software-factory-infra"} {
		if b.fj.Repo(r) == nil {
			b.fj.AddRepo(r, map[string]string{"README.md": "x\n"})
			b.fj.Grant(r, b.fj.BotUser, "write")
		}
	}
	return b.runner.CopyUpstreamHeads(b.t.Context())
}

func (b *bumpRig) upstreamStatuses(head string) []forgetest.Status {
	var out []forgetest.Status
	for _, s := range b.fj.Repo(bumpRepo).Statuses[head] {
		if s.Context == "factory/upstream" {
			out = append(out, s)
		}
	}
	return out
}

// A human's pull request that adds a build input gets its head copied into the store before
// its checks read it: success when the copy made every line, failure naming the lines it
// could not make, and the later copy of a head clears the earlier failure. A head with nothing
// new to copy gets no status and runs no pod.
func TestAHumansPullRequestGetsItsNewBuildInputsCopiedAndAStatus(t *testing.T) {
	b := newBumpRig(t)
	b.copyLogs = []string{""}
	head := b.pullOn("adds-input", map[string]string{"upstream-files.txt": bumpGosecLine})
	if err := b.copyPass(); err != nil {
		t.Fatal(err)
	}
	got := b.upstreamStatuses(head)
	if len(got) != 1 || got[0].State != "success" || len(b.copies) != 1 {
		t.Fatalf("statuses %+v, copy pods %d; want one success after one copy", got, len(b.copies))
	}
	if err := b.copyPass(); err != nil || len(b.copies) != 1 {
		t.Fatalf("a head already copied was copied again: %v, pods %d", err, len(b.copies))
	}

	other := newBumpRig(t)
	other.copyLogs, other.copyExit = []string{bumpCopyFailed}, 1
	failing := other.pullOn("adds-input", map[string]string{"upstream-files.txt": bumpGosecLine})
	if err := other.copyPass(); err != nil {
		t.Fatal(err)
	}
	st := other.upstreamStatuses(failing)
	if len(st) != 1 || st[0].State != "failure" || !strings.Contains(st[0].Description, "upstream-") {
		t.Fatalf("statuses %+v, want one failure naming the lines the copy could not make", st)
	}

	quiet := newBumpRig(t)
	same := quiet.pullOn("no-change", map[string]string{"README.md": "x\n"})
	if err := quiet.copyPass(); err != nil {
		t.Fatal(err)
	}
	if st := quiet.upstreamStatuses(same); len(st) != 0 || len(quiet.copies) != 0 {
		t.Fatalf("statuses %+v, pods %d; want none for a head with nothing new", st, len(quiet.copies))
	}

	infra := newBumpRig(t)
	const infraRepo = "sf/ai-software-factory-infra"
	registryAt := func(d string) map[string]string {
		return map[string]string{"upstream-images.txt": "docker.io/library/registry:3@sha256:" + strings.Repeat(d, 64) + "\n"}
	}
	infra.fj.AddRepo(infraRepo, registryAt("8"))
	infra.fj.Grant(infraRepo, infra.fj.BotUser, "write")
	infra.fj.SetBranch(infraRepo, "lists", infra.fj.Branch(infraRepo, "main"))
	lists := infra.fj.Commit(infraRepo, "lists", "the lists follow", registryAt("9"))
	infra.fj.AddPull(infraRepo, infraRepo, "lists", "main", "someone", "the lists follow")
	if err := infra.copyPass(); err != nil {
		t.Fatal(err)
	}
	if st := infra.fj.Repo(infraRepo).Statuses[lists]; len(st) != 0 || len(infra.copies) != 0 {
		t.Fatalf("statuses %+v, pods %d; want none for a repository whose main holds no copy script", st, len(infra.copies))
	}
}
