package forge_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

var appRepo = kernel.Repo{Owner: "acme", Name: "app"}

// projectRepo is acme/app, owned by the projects user through its
// organisation, holding main with two files.
func projectRepo(t *testing.T) (*forgetest.Forgejo, *forge.Forgejo) {
	t.Helper()
	f, fg := newForge(t)
	f.AddOrg("acme", projectsUser)
	newRepo(t, f, "acme/app", map[string]string{"README.md": "hi\n", "deploy/base/kustomization.yaml": "resources: []\n"})
	return f, fg
}

func TestBranchProtectionRoundTrip(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	if _, ok, err := fg.ProjectBranchProtection(ctx, appRepo, "main"); err != nil || ok {
		t.Fatalf("none yet: %v %v", ok, err)
	}
	want := forge.BranchProtection{
		EnablePush: true, EnablePushWhitelist: true, PushWhitelistUsernames: []string{"factory-agent"},
		EnableMergeWhitelist: true, MergeWhitelistUsernames: []string{"merger"}, EnableApprovalsWhitelist: true,
		ApprovalsWhitelistUsernames: []string{"gate"}, RequiredApprovals: 1, ApplyToAdmins: true, BlockOnRejectedReviews: true,
		DismissStaleApprovals: true, EnableStatusCheck: true, ProtectedFilePatterns: ".forgejo/**", UnprotectedFilePatterns: "docs/**",
		PushWhitelistDeployKeys: true,
	}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "main", want, false); err != nil {
		t.Fatal(err)
	}
	if got := f.Repo("acme/app").Protections["main"]["rule_name"]; got != "main" {
		t.Errorf("rule_name %v", got)
	}
	got, ok, err := fg.ProjectBranchProtection(ctx, appRepo, "main")
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %+v %v %v", got, ok, err)
	}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "main", want, false); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("creating twice: %v", err)
	}

	edit := forge.BranchProtection{EnablePush: true, RequiredApprovals: 2}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "main", edit, true); err != nil {
		t.Fatal(err)
	}
	got, _, _ = fg.ProjectBranchProtection(ctx, appRepo, "main")
	wantEdit := forge.BranchProtection{EnablePush: true, RequiredApprovals: 2,
		PushWhitelistUsernames: []string{}, MergeWhitelistUsernames: []string{}, ApprovalsWhitelistUsernames: []string{}}
	if !reflect.DeepEqual(got, wantEdit) {
		t.Errorf("edited %+v, want absent lists sent empty: %+v", got, wantEdit)
	}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "absent", edit, true); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("editing a protection that is not there: %v", err)
	}
}
