package policy_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A tree without a chat block gives every project DefaultChat, and the
// operator purpose calls its model on a chat task, which calls the pulse's
// alias too.
func TestChatDefaults(t *testing.T) {
	tree, err := policy.ParseTree(fixtureTree(t))
	if err != nil {
		t.Fatal(err)
	}
	want := policy.ChatConfig{Model: policy.Big, MCPModel: policy.Big, WakeModel: policy.Big, VisionModel: "vision", MonthlyEUR: 10,
		Confirm: []string{"new_card", "request_image", "answer", "tell_card", "retry", "request_changes",
			"approve_merge", "deny_merge", "invite", "github_export", "github_sync", "close", "edit", "give_room", "set_dependency", "replan",
			"promote_resource", "release_resource", "write_doc", "set_autonomy", "routine_write", "routine_delete", "routine_run", "routine_skip", "set_pool"}}
	if got := tree.Document.ChatOf(tree.Projects["linkshort"]); !reflect.DeepEqual(got, want) {
		t.Fatalf("ChatOf(linkshort) = %+v, want %+v", got, want)
	}
	if got := tree.Document.FactoryModel([]string{policy.ClassChat}, policy.PurposeOperator); got != policy.Big {
		t.Fatalf("FactoryModel(chat, operator) = %q, want operator", got)
	}
	if got := tree.Document.FactoryModels([]string{policy.ClassChat}); !reflect.DeepEqual(got, []string{policy.Big, policy.Premium, policy.Small, "supervisor", "vision"}) {
		t.Fatalf("FactoryModels(chat) = %v, want the operator and pulse models, the typed answers' ladder, the classes' supervisor and the look", got)
	}
	if got := tree.Document.FactoryModel([]string{policy.ClassChat}, policy.PurposeVision); got != "vision" {
		t.Fatalf("FactoryModel(chat, vision) = %q, want vision", got)
	}
	if got := tree.Document.FactoryModel([]string{"coder"}, policy.PurposeVision); got != "" {
		t.Fatalf("FactoryModel(coder, vision) = %q, want none: the fixture's coder names no vision_model", got)
	}
	if !slices.Contains(policy.Purposes, policy.PurposeVision) {
		t.Fatalf("Purposes = %v, want vision among them", policy.Purposes)
	}
	if got := tree.Document.FactoryModel([]string{"coder"}, policy.PurposeOperator); got != "" {
		t.Fatalf("FactoryModel(coder, operator) = %q, want none: only a chat task calls the operator", got)
	}
	if got := tree.Document.FactoryModel([]string{policy.ClassChat}, policy.PurposeResearch); got != policy.Big {
		t.Fatalf("FactoryModel(chat, research) = %q, want the mid tier, hard-coded", got)
	}
	if got := tree.Document.FactoryModel([]string{"coder"}, policy.PurposeResearch); got != "" {
		t.Fatalf("FactoryModel(coder, research) = %q, want none: only a chat task researches", got)
	}
	if !slices.Contains(policy.Purposes, policy.PurposeResearch) {
		t.Fatalf("Purposes = %v, want research among them", policy.Purposes)
	}
	if !slices.Contains(policy.ChatTools, "research") {
		t.Fatalf("ChatTools = %v, want research among them", policy.ChatTools)
	}
}
