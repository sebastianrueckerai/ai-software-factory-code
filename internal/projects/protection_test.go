package projects_test

import (
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A project's main takes pushes and merges from its approvers and the merge
// bot alone, binds admins too, and needs one approval unless the project
// merges on its own; its deploy branch takes pushes from the deploy key alone
// and none that touch the workflows.
func TestAProjectsBranchesAreProtectedFromEveryoneButTheirWriters(t *testing.T) {
	approvers := []string{"sebastian"}
	main := forge.BranchProtection{
		EnablePush: true, EnablePushWhitelist: true, PushWhitelistUsernames: []string{"sebastian", "factory-merge"},
		EnableMergeWhitelist: true, MergeWhitelistUsernames: []string{"sebastian", "factory-merge"},
		EnableApprovalsWhitelist: true, ApprovalsWhitelistUsernames: []string{"sebastian", "factory-gate"},
		RequiredApprovals: 1, ApplyToAdmins: true, BlockOnRejectedReviews: true, DismissStaleApprovals: true,
	}
	if got := factoryd.Protection(policy.MergeHuman, approvers); !reflect.DeepEqual(got, main) {
		t.Errorf("main of a project a human merges:\n got %+v\nwant %+v", got, main)
	}
	auto := main
	auto.RequiredApprovals = 0
	if got := factoryd.Protection(policy.MergeAuto, approvers); !reflect.DeepEqual(got, auto) {
		t.Errorf("main of a project on auto:\n got %+v\nwant %+v", got, auto)
	}
	deploy := forge.BranchProtection{
		EnablePush: true, EnablePushWhitelist: true, PushWhitelistDeployKeys: true,
		EnableMergeWhitelist: true, ApplyToAdmins: true, ProtectedFilePatterns: ".forgejo/**;.gitea/**;.github/**",
	}
	if got := factoryd.DeployProtection(); !reflect.DeepEqual(got, deploy) {
		t.Errorf("deploy branch:\n got %+v\nwant %+v", got, deploy)
	}
}
