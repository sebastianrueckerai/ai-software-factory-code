package policy_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Hand-derived from the plan (roadmap 239): manual holds every action
// tool, assisted takes the starts and filings off, autonomous keeps only
// the always-confirm set, full auto is autonomous with merges following
// merge_rule.

var wantManual = []string{"new_card", "request_image", "answer", "tell_card", "retry", "request_changes",
	"approve_merge", "deny_merge", "invite", "github_export", "github_sync", "close", "edit", "give_room", "set_dependency", "replan",
	"promote_resource", "release_resource", "write_doc", "set_autonomy", "routine_write", "routine_delete", "routine_run", "routine_skip", "set_pool"}

var wantAssisted = []string{"answer", "tell_card", "request_changes",
	"approve_merge", "deny_merge", "invite", "github_export", "github_sync", "close", "edit", "give_room", "set_dependency", "replan",
	"promote_resource", "release_resource", "write_doc", "set_autonomy", "routine_write", "routine_delete", "routine_skip", "set_pool"}

var wantAutonomous = []string{"approve_merge", "deny_merge", "invite", "promote_resource", "release_resource",
	"github_export", "github_sync", "write_doc", "set_autonomy", "routine_write", "routine_delete", "set_pool"}

var wantFullAuto = []string{"invite", "promote_resource", "release_resource",
	"github_export", "github_sync", "set_autonomy", "routine_write", "routine_delete", "set_pool"}

func TestConfirmFor(t *testing.T) {
	base := policy.DefaultChat.Confirm
	for _, tt := range []struct {
		level, merge string
		want         []string
	}{
		{policy.AutonomyManual, policy.MergeHuman, wantManual},
		{"", policy.MergeHuman, wantManual},
		{policy.AutonomyAssisted, policy.MergeHuman, wantAssisted},
		{policy.AutonomyAutonomous, policy.MergeHuman, wantAutonomous},
		{policy.AutonomyAutonomous, policy.MergeAuto, wantFullAuto},
	} {
		if got := policy.ConfirmFor(tt.level, tt.merge, base); !slices.Equal(got, tt.want) {
			t.Errorf("ConfirmFor(%q, %q) = %v, want %v", tt.level, tt.merge, got, tt.want)
		}
	}
}
