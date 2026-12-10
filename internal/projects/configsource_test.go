//go:build projects_policy

package projects_test

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestTheSourceReadsTheHeadOfMainAndTheFilesOfFactoryAtItWithoutTheSchemaDirectory(t *testing.T) {
	rig := newPolicyRig(t)
	want := policyTreeFiles(policyDocYAML)
	all := maps.Clone(want)
	all["schema/policy.schema.json"] = []byte("{}\n")
	rig.push(all)
	rig.forge.Commit(policyInfraRepo, "main", "elsewhere", map[string]string{"k8s/other.yaml": "kind: Service\n"})
	head := rig.forge.Branch(policyInfraRepo, "main")
	ctx := context.Background()

	got, err := rig.src.Head(ctx)
	if err != nil || got != head {
		t.Fatalf("Head = %q, %v, want %s", got, err, head)
	}
	files, err := rig.src.Files(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.EqualFunc(files, want, bytes.Equal) {
		t.Fatalf("Files = %v, want %v", slices.Sorted(maps.Keys(files)), slices.Sorted(maps.Keys(want)))
	}
	reqs := rig.forge.Requests()
	if len(reqs) == 0 {
		t.Fatal("the source made no request")
	}
	for _, q := range reqs {
		if q.Auth != "token cfg-tok" {
			t.Errorf("%s %s sent %q, want the config token", q.Method, q.Path, q.Auth)
		}
	}
}

func TestTheSourceAnswersOneFileByItsPathInTheDirectoryOrTheRepository(t *testing.T) {
	rig := newPolicyRig(t)
	head := rig.push(policyTreeFiles(policyDocYAML))
	ctx := context.Background()
	got, err := rig.src.File(ctx, head, "processes/maintenance.yaml")
	if err != nil || !bytes.Equal(got, policyTreeFiles(policyDocYAML)["processes/maintenance.yaml"]) {
		t.Fatalf("File = %q, %v", got, err)
	}
	got, err = rig.src.RepoFile(ctx, head, "k8s/app.yaml")
	if err != nil || string(got) != "kind: Deployment\n" {
		t.Fatalf("RepoFile = %q, %v", got, err)
	}
	if _, err := rig.src.File(ctx, head, "nothing.yaml"); err == nil {
		t.Fatal("File of a missing path = nil, want an error")
	}
}

func TestTheSourceSaysWhetherTheHeadHoldsAFileOfTheDirectory(t *testing.T) {
	rig := newPolicyRig(t)
	rig.push(policyTreeFiles(policyDocYAML))
	ctx := context.Background()
	for path, want := range map[string]bool{"policy.yaml": true, "projects/ai-software-factory-infra.yaml": true, "projects/gone.yaml": false} {
		if got, err := rig.src.Holds(ctx, path); err != nil || got != want {
			t.Errorf("Holds(%s) = %v, %v, want %v", path, got, err, want)
		}
	}
	rig.down.Store(true)
	if got, err := rig.src.Holds(ctx, "policy.yaml"); err == nil || got {
		t.Errorf("Holds while Forgejo is down = %v, %v, want an error", got, err)
	}
}

func TestTheSourceRefusesASymbolicLinkInTheDirectory(t *testing.T) {
	rig := newPolicyRig(t)
	rig.push(policyTreeFiles(policyDocYAML))
	head := rig.forge.CommitSymlink(policyInfraRepo, "main", "link", "factory/processes/linked.yaml", "maintenance.yaml")
	if _, err := rig.src.Files(context.Background(), head); err == nil || !strings.Contains(err.Error(), "processes/linked.yaml: the tree holds regular files only") {
		t.Fatalf("Files with a symbolic link = %v", err)
	}
}

func TestTheSourceNamesWhatIsMissingAtACommit(t *testing.T) {
	rig := newPolicyRig(t)
	ctx := context.Background()
	noDir := rig.forge.Branch(policyInfraRepo, "main")
	if _, err := rig.src.Files(ctx, noDir); err == nil || !strings.Contains(err.Error(), "has no directory factory/") {
		t.Fatalf("Files of a commit without factory/ = %v", err)
	}
	if _, err := rig.src.Files(ctx, "0123456789abcdef0123456789abcdef01234567"); err == nil {
		t.Fatal("Files of an unknown commit = nil, want an error")
	}
	own := *rig.src
	own.Branch = "nope"
	if _, err := own.Head(ctx); err == nil {
		t.Fatal("Head of a missing branch = nil, want an error")
	}
	rig.forge.Fail("GET /api/v1/repos/{owner}/{repo}/branches/{branch...}", 200, `{"commit":{}}`)
	if _, err := rig.src.Head(ctx); err == nil || !strings.Contains(err.Error(), "no head commit") {
		t.Fatalf("Head of an answer without a commit = %v, want no head commit", err)
	}
}

func TestTheSourceRefusesATreeOfMoreThanOnePage(t *testing.T) {
	rig := newPolicyRig(t)
	head := rig.push(policyTreeFiles(policyDocYAML))
	rig.forge.Edit(func() { rig.forge.TreeItems = 2 })
	_, err := rig.src.Files(context.Background(), head)
	if err == nil || !strings.Contains(err.Error(), "more than one page") {
		t.Fatalf("Files of a tree over the page size = %v, want more than one page", err)
	}
}

func TestTheSourceReadsAPullRequestOfTheRepositoryWithTheConfigToken(t *testing.T) {
	rig := newPolicyRig(t)
	rig.push(policyTreeFiles(policyDocYAML))
	rig.forge.Commit(policyInfraRepo, "fix", "a change", map[string]string{"factory/policy.yaml": "changed\n"})
	pr, err := rig.fj.CreatePullRequest(context.Background(), "sf", "ai-software-factory-infra", "fix", "main", "Change it", "body")
	if err != nil {
		t.Fatal(err)
	}
	got, err := rig.src.PullRequest(context.Background(), pr.Number)
	if err != nil || got.Number != pr.Number || got.State != "open" || got.Merged || got.Base != "main" {
		t.Fatalf("PullRequest = %+v, %v, want #%d open on main", got, err, pr.Number)
	}
	var _ factoryd.ConfigSource = rig.src
}
