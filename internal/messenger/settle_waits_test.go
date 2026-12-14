package messenger_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestAPlansWaitAskStaysOpenUntilItsCaseEnds(t *testing.T) {
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	const question = "A dependency failed: #5 (links-api), card t-a, ended failed with no replacement"
	dependency := string(factoryd.CaseDependencyFailed)
	birth := kernel.Event{ID: 1, Kind: factoryd.EventQuestionAsked, TaskID: "t-plan", At: at, Actor: factoryd.FactoryDecider,
		Detail: map[string]any{"question": question, "case_id": float64(7), "case_kind": dependency}}
	m := factoryd.ChatMessage{Kind: factoryd.MessageEscalation, BirthKind: factoryd.EventQuestionAsked, TaskID: "t-plan", At: at.Add(time.Second), Content: "#1 needs you: " + question}
	if s := factoryd.SettleOf(m, []kernel.Event{birth}, "done", false); !s.Open {
		t.Fatalf("the ask on the done plan = %+v, want it open", s)
	}
	withdrawn := kernel.Event{ID: 2, Kind: factoryd.EventQuestionWithdrawn, TaskID: "t-plan", At: at.Add(time.Hour), Actor: factoryd.FactoryDecider,
		Detail: map[string]any{"case_id": float64(7), "case_kind": dependency, "reason": "the plan no longer waits on that card"}}
	if s := factoryd.SettleOf(m, []kernel.Event{birth, withdrawn}, "done", false); s.Open || s.Word != "withdrawn" {
		t.Fatalf("the ask after its case ended = %+v, want it withdrawn", s)
	}
	// a direct card's own dependency ask holds no case of the plan's
	direct := kernel.Event{ID: 1, Kind: factoryd.EventQuestionAsked, TaskID: "t-c", At: at, Actor: factoryd.FactoryDecider,
		Detail: map[string]any{"question": question, "case_id": float64(8), "case_kind": dependency}}
	dm := factoryd.ChatMessage{Kind: factoryd.MessageEscalation, BirthKind: factoryd.EventQuestionAsked, TaskID: "t-c", At: at.Add(time.Second), Content: "#9 needs you: " + question}
	for _, status := range []string{"running", "waiting-deps"} {
		if s := factoryd.SettleOf(dm, []kernel.Event{direct}, status, false); s.Open || s.Word != "moved on" {
			t.Fatalf("the direct card's ask on status %s = %+v, want it moved on", status, s)
		}
	}

	plan := kernel.Task{ID: "t-plan", Status: "done", Track: policy.TrackPlan}
	if !factoryd.PlanWaitAsk(m, []kernel.Event{birth}, plan) {
		t.Error("PlanWaitAsk = false for the dependency ask beside the ended plan")
	}
	if factoryd.PlanWaitAsk(m, []kernel.Event{birth}, kernel.Task{ID: "t-plan", Status: "running", Track: policy.TrackPlan}) {
		t.Error("PlanWaitAsk = true for a plan still running")
	}
	if factoryd.PlanWaitAsk(m, []kernel.Event{birth}, kernel.Task{ID: "t-c", Status: "done", Track: "direct"}) {
		t.Error("PlanWaitAsk = true for a direct card")
	}
	other := birth
	other.Detail = map[string]any{"question": question, "case_id": float64(7), "case_kind": string(factoryd.CaseMonitorFlag)}
	if factoryd.PlanWaitAsk(m, []kernel.Event{other}, plan) {
		t.Error("PlanWaitAsk = true for a monitor's ask")
	}
}

func TestAMessageFindsItsAskByItsWhy(t *testing.T) {
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	flag := kernel.Event{ID: 1, Kind: factoryd.EventQuestionAsked, TaskID: "t-1", At: at, Actor: factoryd.FactoryDecider,
		Detail: map[string]any{"question": "Close the card's issue?", "why": "the card ended while its issue stays open", "case_id": float64(7),
			"case_kind": string(factoryd.CaseMonitorFlag), "flag": "issue_open_after_end"}}
	own := kernel.Event{ID: 2, Kind: factoryd.EventQuestionAsked, TaskID: "t-1", At: at, Actor: factoryd.FactoryDecider,
		Detail: map[string]any{"question": "Allow more sessions?", "why": "its work is not done, and it has no session left", "case_id": float64(8)}}
	m, ok := factoryd.PokeOf(flag, kernel.Task{ID: "t-1", IssueNumber: 4}, kernel.Task{})
	if !ok || m.Content != "#4 needs you. The card ended while its issue stays open." {
		t.Fatalf("the flag's message = %q, %v", m.Content, ok)
	}
	m.At = at.Add(time.Second)
	if s := factoryd.SettleOf(m, []kernel.Event{flag, own}, "running", false); !s.Open {
		t.Fatalf("the flag's message while the card runs = %+v, want it open on its case", s)
	}
}

func TestACriteriaFaceStaysOpenWhileItsRequestPends(t *testing.T) {
	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	const question = "criteria not met once every card of the plan ended: c1, c3"
	birth := kernel.Event{ID: 1, Kind: factoryd.EventQuestionAsked, TaskID: "t-plan", At: at, Actor: factoryd.FactoryDecider,
		Detail: map[string]any{"question": question, "case_id": float64(7), "case_kind": string(factoryd.CasePlanCriteria)}}
	m := factoryd.ChatMessage{Kind: factoryd.MessageEscalation, BirthKind: factoryd.EventQuestionAsked, TaskID: "t-plan", At: at.Add(time.Second), Content: "#1 needs you: " + question}
	if s := factoryd.SettleOf(m, []kernel.Event{birth}, "done", true); !s.Open {
		t.Fatalf("the face on the done plan, its request pending = %+v, want it open", s)
	}
	if s := factoryd.SettleOf(m, []kernel.Event{birth}, "done", false); s.Open || s.Word != "moved on" {
		t.Fatalf("the face once its request is decided = %+v, want it moved on", s)
	}
}

func TestAMergeFaceStaysOpenWhileItsRequestPends(t *testing.T) {
	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	const question = "Merge PR #9, standard risk."
	birth := kernel.Event{ID: 1, Kind: factoryd.EventQuestionAsked, TaskID: "t-1", At: at, Actor: factoryd.FactoryDecider,
		Detail: map[string]any{"question": question, "case_id": float64(7), "case_kind": string(factoryd.CaseMergeApproval)}}
	m := factoryd.ChatMessage{Kind: factoryd.MessageEscalation, BirthKind: factoryd.EventQuestionAsked, TaskID: "t-1", At: at.Add(time.Second), Content: "#12 needs you: " + question}
	if s := factoryd.SettleOf(m, []kernel.Event{birth}, "in-review", true); !s.Open {
		t.Fatalf("the face on the card in review, its request pending = %+v, want it open", s)
	}
	approved := kernel.Event{ID: 2, Kind: factoryd.EventMergeApproved, TaskID: "t-1", At: at.Add(time.Minute), Actor: "sebastian", Detail: map[string]any{"pr": float64(9)}}
	if s := factoryd.SettleOf(m, []kernel.Event{birth, approved}, "in-review", false); s.Open || s.Word != "approved" || s.By != "sebastian" {
		t.Fatalf("the face after the human's approve = %+v, want it approved by sebastian", s)
	}
	if s := factoryd.SettleOf(m, []kernel.Event{birth}, "in-review", false); s.Open || s.Word != "moved on" {
		t.Fatalf("the face once its request is decided = %+v, want it moved on", s)
	}
}

func TestApprovalWaitsNamesAPendingRequestsCard(t *testing.T) {
	pending := []factoryd.ApprovalRequest{{ID: 1, TaskID: "t-a"}, {ID: 2, TaskID: "t-b"}}
	if !factoryd.ApprovalWaits(pending, "t-b") || factoryd.ApprovalWaits(pending, "t-c") || factoryd.ApprovalWaits(nil, "t-a") {
		t.Error("ApprovalWaits must be true for t-b alone")
	}
}
