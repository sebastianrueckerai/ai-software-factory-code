package messenger_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// pokeFaceRow is the ask row the face of case c on card writes as it reaches
// the human, as the store reads it back, choices the case's own.
func pokeFaceRow(card kernel.Task, c factoryd.Case, choices ...string) map[string]any {
	same := func(s string) string { return s }
	face := factoryd.FaceRow(c, card, factoryd.FactsOf(c), "", nil, same, same)
	ask, _ := face["ask"].(string)
	b, _ := json.Marshal(factoryd.AskRow(c, card, c.Problem, ask, 0, face, choices, nil, same))
	var read map[string]any
	_ = json.Unmarshal(b, &read)
	return read
}

func pokeCriteriaRow(plan kernel.Task, kind string, open, unchecked []string, of int) map[string]any {
	return pokeFaceRow(plan, factoryd.OnOpen(factoryd.Case{ID: 7, TaskID: plan.ID, Kind: factoryd.CasePlanCriteria, Status: factoryd.CaseAtHuman,
		Facts: map[string]any{"approval": 30, "approval_kind": kind}}, open, unchecked, of))
}

func pokeMergeRow(card kernel.Task, spec factoryd.MergeSpec) map[string]any {
	b, _ := json.Marshal(spec)
	c, err := factoryd.RequestCase(factoryd.ApprovalRequest{ID: 31, Kind: factoryd.ApprovalMerge, TaskID: card.ID, PRNumber: 612, Spec: b})
	if err != nil {
		panic(err)
	}
	c.ID, c.Status = 8, factoryd.CaseAtHuman
	return pokeFaceRow(card, c)
}

func TestAnEventBecomesItsPokeRow(t *testing.T) {
	card := kernel.Task{ID: "t-1", Kind: "agent", IssueNumber: 603, Objective: "Session store: pick the table's store\n\nAcceptance:\n- one store", SpentEUR: 0.214, Track: "direct"}
	child := card
	child.Parent = "t-plan"
	plan := kernel.Task{ID: "t-plan", Kind: "agent", IssueNumber: 558, Objective: "Members page", Track: "plan"}
	held := kernel.Task{ID: "t-h", Kind: "human", Status: "waiting-agent", Objective: "main is still red", Source: kernel.SourceStillRed}
	faced := held
	faced.Status, faced.IssueNumber = "waiting-human", 70
	agentDid := func(kind, level string, more map[string]any) kernel.Event {
		d := map[string]any{"autonomy": level, "merge_rule": "human", "decider": "agent"}
		for k, v := range more {
			d[k] = v
		}
		return kernel.Event{Kind: kind, TaskID: "t-1", Actor: "sebastian", Detail: d}
	}
	const named = "#603 (Session store: pick the table's store)"
	holdEnded := func(status string) kernel.Event {
		return kernel.Event{Kind: kernel.EventCardHoldStranded, TaskID: "t-1", Detail: map[string]any{"release_task": "t-9", "release": "#31 (plan #30)", "release_issue": float64(31), "status": status}}
	}
	stranded, failedRelease := holdEnded("closed"), holdEnded("failed")
	heldOn := func(release string) kernel.Task {
		c := card
		c.Status, c.Hold = "queued", &kernel.CardHold{Reason: "after the pg split", Release: release, By: "sebastian"}
		return c
	}
	withStatus := func(status string) kernel.Task { c := card; c.Status = status; return c }
	asked := func(task string, detail map[string]any) kernel.Event {
		return kernel.Event{Kind: kernel.EventQuestionAsked, TaskID: task, Detail: detail}
	}
	withdrawn := func(detail map[string]any) kernel.Event {
		return kernel.Event{Kind: kernel.EventQuestionWithdrawn, TaskID: "t-1", Detail: detail}
	}
	ended := func(detail map[string]any) kernel.Event {
		return kernel.Event{Kind: kernel.EventTaskEnded, TaskID: "t-1", Detail: detail}
	}
	const gate = "policy: policy version 669: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml, .forgejo/workflows/pr.yml"
	retry := []string{"Try the failed card again", "Not now"}
	for _, tt := range []struct {
		name string
		e    kernel.Event
		t    kernel.Task
		want factoryd.ChatMessage
		ok   bool
	}{
		{"a question with no why names the question", asked("t-1", map[string]any{"question": "Which store?", "source": "agent", "choices": []any{"Postgres", "SQLite"}}), card,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: named + " needs you. Which store?", Choices: []string{"Postgres", "SQLite"}}, true},
		{"a question with its why", asked("t-1", map[string]any{"question": "Which store?", "why": "Both stores pass the load test", "source": "agent"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: named + " needs you. Both stores pass the load test."}, true},
		{"a session cap names its why, not the budget", asked("t-1", map[string]any{"question": "The card used all 3 sessions. How should it go on?",
			"why": "A card runs only the sessions it was given, and this one has used all 3.", "case_kind": string(factoryd.CaseSessionCap),
			"offers":      []any{map[string]any{"value": "extend", "label": "Give more room", "effect": "Gives the card more sessions or agent time, and it goes on."}},
			"preselected": map[string]any{"action": "extend"}, "recommended_by": "the factory agent"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: named + " needs you. A card runs only the sessions it was given, and this one has used all 3. The factory agent suggests “Give more room”."}, true},
		{"a withdrawn question", withdrawn(map[string]any{"question": "Which store?", "reason": "the checks failed"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " needs you no more: the checks failed."}, true},
		{"a monitor case's withdrawn question", withdrawn(map[string]any{"case_id": float64(12), "case_kind": string(factoryd.CaseMonitorFlag), "reason": "the wait ended", "problem": "The card waits past its bound."}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "The flag on " + named + " needs you no more: the wait ended."}, true},
		{"a case's withdrawn face is the card's own", withdrawn(map[string]any{"case_id": float64(14), "case_kind": string(factoryd.CaseSessionCap), "question": "Which store?", "reason": "reviewer sebastian requested changes"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " needs you no more: reviewer sebastian requested changes."}, true},
		{"a withdrawal past a notice's length drops the card's title", withdrawn(map[string]any{"reason": "factoryd closed pull request #12: the branch it came from was deleted, and no other branch holds its commits any more"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "#603 needs you no more: factoryd closed pull request #12: the branch it came from was deleted, and no other branch holds its commits any more."}, true},
		{"rung 0's withdrawal on a roll card keeps its reason", kernel.Event{Kind: kernel.EventQuestionWithdrawn, TaskID: "t-r", Detail: map[string]any{"case_kind": string(factoryd.CaseGateStop),
			"reason": "every check on head 1a2b3c4 is green, so the factory resumed the checks wait"}},
			kernel.Task{ID: "t-r", Kind: "agent", IssueNumber: 2255, Source: kernel.SourceRoll, Objective: "Deploy the new images factoryd, gateway, worker, ci-runner"},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "#2255 needs you no more: every check on head 1a2b3c4 is green, so the factory resumed the checks wait."}, true},
		{"a withdrawal past a notice's length even by number drops its reason", withdrawn(map[string]any{"reason": "factoryd closed pull request #12: the branch it came from was deleted on the fork, no other branch of the fork or of the repository holds its commits any more, and none can be pushed again"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " needs you no more."}, true},
		{"a merge request pokes nobody", kernel.Event{Kind: kernel.EventApprovalRequested, TaskID: "t-1", Detail: map[string]any{"kind": "merge", "pr": float64(612), "class": "high"}}, card, factoryd.ChatMessage{}, false},
		{"an agent's merge request on red checks", kernel.Event{Kind: kernel.EventApprovalRequested, TaskID: "t-1", Detail: map[string]any{"kind": "merge", "pr": float64(612), "class": "normal", "factory": false, "red_checks": true, "checks": "red"}}, card, factoryd.ChatMessage{}, false},
		{"a factory merge request on red checks", kernel.Event{Kind: kernel.EventApprovalRequested, TaskID: "t-1", Detail: map[string]any{"kind": "merge", "pr": float64(612), "class": "normal", "factory": true, "red_checks": true, "checks": "red"}}, card, factoryd.ChatMessage{}, false},
		{"a merge's face", asked("t-1", pokeMergeRow(card, factoryd.MergeSpec{RiskClass: "high", HeadSHA: "c1"})), card,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: named + " needs you. Merge “Session store: pick the table's store”? The change is high risk, and the factory's rules let only a human merge it.", Choices: []string{"Merge it"}}, true},
		{"the face of a merge the review approved suggests it", asked("t-1", pokeMergeRow(card, factoryd.MergeSpec{RiskClass: "high", HeadSHA: "c1",
			Review: factoryd.Review{Verdict: "approve", Summary: "The change is small and tested."}})), card,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: named + " needs you. Merge “Session store: pick the table's store”? The change is high risk, and the factory's rules let only a human merge it. The model review suggests “Merge it”.", Choices: []string{"Merge it"}}, true},
		{"the face of an agent's merge on red checks offers no merge", asked("t-1", pokeMergeRow(card, factoryd.MergeSpec{RiskClass: "normal", HeadSHA: "c1", RedChecks: true})), card,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: named + " needs you. The checks of “Session store: pick the table's store” are red. Send it back to its agent? It cannot merge until its checks pass."}, true},
		{"the face of a factory merge on red checks offers the rerun", asked("t-1", pokeMergeRow(card, factoryd.MergeSpec{RiskClass: "normal", HeadSHA: "c1", RedChecks: true, Factory: true})), card,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: named + " needs you. The checks of “Session store: pick the table's store” are red. Run them again, or close it? It cannot merge until its checks pass, and no agent works on a pull request the factory opened.",
				Choices: []string{"Run the failed checks again"}}, true},
		{"the face of a merge whose promise a human judges first opens on its page", asked("t-1", pokeMergeRow(card, factoryd.MergeSpec{RiskClass: "high", HeadSHA: "c1",
			Review: factoryd.Review{Verdict: "approve"}, HumanOpen: []string{"pages_read"}})), card,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: named + " needs you. Is this promise met by “Session store: pick the table's store”? The pull request merges only once the promise a human judges has a verdict."}, true},
		{"a plan pokes nobody", kernel.Event{Kind: kernel.EventApprovalRequested, TaskID: "t-plan", Detail: map[string]any{"kind": "plan", "revision": float64(2), "cards": float64(6)}}, plan, factoryd.ChatMessage{}, false},
		{"a planner's question pokes nobody", asked("t-plan", map[string]any{"question": "Which database?", "revision": float64(2),
			"index": float64(1), "case_id": float64(31), "choices": []any{"Postgres", "SQLite"}}), plan, factoryd.ChatMessage{}, false},
		{"a planner's confirmation pokes nobody", asked("t-plan", factoryd.ConfirmationRow(factoryd.PlanQuestion{Kind: factoryd.QuestionConfirmation,
			Text: "Confirmation of the spec and the criteria of plan revision 2:\nConfirm the plan fixes them."}, 2, 1)), plan, factoryd.ChatMessage{}, false},
		{"a plan question's face", asked("t-plan", pokeFaceRow(plan, factoryd.Case{ID: 31, TaskID: plan.ID, Kind: factoryd.CasePlanQuestion, Status: factoryd.CaseAtHuman,
			Problem: "Which database?", Facts: map[string]any{"question": "Which database?", "revision": 2, "index": 1, "choices": []any{"Postgres", "SQLite"}}}, "Postgres", "SQLite")), plan,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: "#558 (Members page) needs you. Which database? The planner needs your answer before it can finish the plan.",
				Choices: []string{"Postgres", "SQLite"}}, true},
		{"a plan confirmation's face says why", asked("t-plan", pokeFaceRow(plan, factoryd.Case{ID: 32, TaskID: plan.ID, Kind: factoryd.CasePlanConfirmation, Status: factoryd.CaseAtHuman,
			Problem: "Confirmation of the spec and the criteria of plan revision 2:\nConfirm the plan fixes them.", Facts: map[string]any{"revision": 2, "index": 2, "kind": factoryd.QuestionConfirmation}})), plan,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: "#558 (Members page) needs you. Confirm plan “Members page” so its cards can start? The plan's cards and promises are fixed only once a human confirms them."}, true},
		{"a held human card's ask", asked("t-h", map[string]any{"question": "Main is still red at abc1234. Fix it, or revert?",
			"source": kernel.SourceStillRed, "held": true, "case_id": float64(40)}), held, factoryd.ChatMessage{}, false},
		{"a human card's face", asked("t-h", pokeFaceRow(faced, factoryd.Case{ID: 40, TaskID: "t-h", Kind: factoryd.CaseRedMain, Status: factoryd.CaseAtHuman,
			Problem: "Main is still red at abc1234. Fix it, or revert?", Facts: map[string]any{"ask": "Main is still red at abc1234. Fix it, or revert?",
				"why": "The remedy merged and main stayed red.", "source": kernel.SourceStillRed}})), faced,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: "#70 (main is still red) needs you. The remedy merged and main stayed red."}, true},
		{"a held card's withdrawal", kernel.Event{Kind: kernel.EventQuestionWithdrawn, TaskID: "t-h", Detail: map[string]any{"reason": "the factory closed pull request #1: x", "held": true}}, held, factoryd.ChatMessage{}, false},
		{"a criteria gap", kernel.Event{Kind: kernel.EventApprovalRequested, TaskID: "t-plan", Detail: map[string]any{"kind": "criteria", "open": []any{"c1", "c2"}, "of": float64(3),
			"problem": factoryd.CriteriaGapReason([]string{"c1", "c2"})}}, plan, factoryd.ChatMessage{}, false},
		{"criteria never judged", kernel.Event{Kind: kernel.EventApprovalRequested, TaskID: "t-plan", Detail: map[string]any{"kind": "criteria_rerun", "open": []any{"a", "b", "c"},
			"unchecked": []any{"a", "b", "c"}, "of": float64(3), "problem": "criteria never judged: the criteria gate has not settled a, b. c is yours to settle on this card"}}, plan, factoryd.ChatMessage{}, false},
		{"a criteria gap's face", asked("t-plan", pokeCriteriaRow(plan, factoryd.ApprovalCriteria, []string{"c1", "c2"}, nil, 3)), plan,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: "#558 (Members page) needs you. Plan “Members page” finished, but 2 of 3 promises are not met. Settle each one. " +
				"Until both are settled, the plan stays open and holds production deploys."}, true},
		{"the face of criteria never judged", asked("t-plan", pokeCriteriaRow(plan, factoryd.ApprovalCriteriaRerun, []string{"a", "b", "c"}, []string{"a", "b", "c"}, 3)), plan,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: "#558 (Members page) needs you. Plan “Members page” finished, but no test checked its 3 promises. Settle each one. " +
				"Until all 3 are settled, the plan stays open and holds production deploys."}, true},
		{"a resource request pokes nobody", kernel.Event{Kind: kernel.EventApprovalRequested, TaskID: "t-1", Detail: map[string]any{"kind": "resource"}}, card, factoryd.ChatMessage{}, false},
		{"a failure whose reason does not fit", ended(map[string]any{"state": "failed", "reason": gate}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " failed.", Choices: retry}, true},
		{"a failure that fits names its reason's first line", ended(map[string]any{"state": "failed", "reason": "checks: the checks failed on c1.\noutput tail:\nFAIL TestStore"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " failed: the checks failed on c1.", Choices: retry}, true},
		{"a failure whose reason is no code word's", ended(map[string]any{"state": "failed", "reason": "the runner lost its disk"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " failed: the runner lost its disk.", Choices: retry}, true},
		{"a long title is cut at a word", ended(map[string]any{"state": "done"}),
			kernel.Task{ID: "t-1", Kind: "agent", IssueNumber: 603, Objective: "Board export: keep the nightly snapshots in Postgres and SQLite beside the export", SpentEUR: 0.214},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. #603 (Board export: keep the nightly snapshots in Postgres and SQLite…) is done and live. It cost 0.21 EUR."}, true},
		{"a card done", ended(map[string]any{"state": "done"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. " + named + " is done and live. It cost 0.21 EUR."}, true},
		{"a plan's card done", ended(map[string]any{"state": "done"}), child, factoryd.ChatMessage{}, false},
		{"a plan done filing its cards", kernel.Event{Kind: kernel.EventTaskEnded, TaskID: "t-plan", Detail: map[string]any{"state": "done"}}, plan, factoryd.ChatMessage{}, false},
		{"a merge waits for the chain", kernel.Event{Kind: kernel.EventPullRequestMerged, TaskID: "t-1", Detail: map[string]any{"pr": float64(9), "by": factoryd.MergeUser}}, withStatus("merged"),
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. " + named + " is merged. The checks on main run now."}, true},
		{"a merge already done informs nobody", kernel.Event{Kind: kernel.EventPullRequestMerged, TaskID: "t-1", Detail: map[string]any{"pr": float64(9), "by": factoryd.MergeUser}}, withStatus("done"), factoryd.ChatMessage{}, false},
		{"a closed card", ended(map[string]any{"state": "closed"}), card, factoryd.ChatMessage{}, false},
		{"a chat task", ended(map[string]any{"state": "failed"}), kernel.Task{ID: "t-1", Kind: factoryd.KindChat}, factoryd.ChatMessage{}, false},
		{"a plan done", kernel.Event{Kind: kernel.EventAllChildrenDone, TaskID: "t-plan", Detail: map[string]any{"cards": float64(6)}}, plan,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. The plan #558 (Members page) is done: all 6 cards."}, true},
		{"a chat budget spent", kernel.Event{Kind: kernel.EventChatBudgetSpent, TaskID: "t-chat-linkshort-2000-01", Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
			Detail: map[string]any{"budget_eur": float64(15), "spent_eur": 14.96, "suggest_eur": float64(3)}}, kernel.Task{ID: "t-chat-linkshort-2000-01", Kind: factoryd.KindChat},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "The chat's budget for this month is used up: 14.96 of 15.00 EUR spent. Its turns wait until it is funded or the month turns."}, true},
		{"a level change", kernel.Event{Kind: kernel.EventAutonomyChanged, Actor: "sebastian", Detail: map[string]any{"from": "manual", "to": "assisted"}}, kernel.Task{},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. sebastian set the autonomy from manual to assisted."}, true},
		{"a cap change", kernel.Event{Kind: kernel.EventAutonomyChanged, Actor: "sebastian", Detail: map[string]any{"from": "assisted", "to": "assisted", "queue_cap": float64(5)}}, kernel.Task{},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. sebastian set the queue cap to 5."}, true},
		{"a level change that changed nothing", kernel.Event{Kind: kernel.EventAutonomyChanged, Actor: "sebastian", Detail: map[string]any{"from": "assisted", "to": "assisted"}}, kernel.Task{}, factoryd.ChatMessage{}, false},
		{"the agent's retry", agentDid(kernel.EventCardRetried, "assisted", map[string]any{}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. The agent tried " + named + " again.", Decider: "assisted level · retried by the agent"}, true},
		{"the agent's filing at full auto", agentDid(kernel.EventCardFiled, "autonomous", map[string]any{"merge_rule": "auto"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. The agent filed " + named + ".", Decider: "full auto level · filed by the agent"}, true},
		{"the agent's grant", agentDid(kernel.EventSessionGranted, "assisted", map[string]any{}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. The agent gave " + named + " one more session.", Decider: "assisted level · granted by the agent"}, true},
		{"the agent's filing at manual", agentDid(kernel.EventCardFiled, "manual", map[string]any{}), card, factoryd.ChatMessage{}, false},
		{"the member's retry", kernel.Event{Kind: kernel.EventCardRetried, TaskID: "t-1", Detail: map[string]any{"autonomy": "assisted", "decider": "member"}}, card, factoryd.ChatMessage{}, false},
		{"a stranded hold", stranded, heldOn("t-9"),
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " stays on hold: its release card #31 (plan #30) was closed. Release the hold or hold it again."}, true},
		{"a hold whose release card failed", failedRelease, heldOn("t-9"),
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " stays on hold: its release card #31 (plan #30) failed. Retry #31 or release the hold."}, true},
		{"a hold released before the pass", stranded, withStatus("queued"), factoryd.ChatMessage{}, false},
		{"a hold a retry's card took over", stranded, heldOn("t-9-r1"), factoryd.ChatMessage{}, false},
		{"an event no poke reads", kernel.Event{Kind: kernel.EventCardCommented, TaskID: "t-1"}, card, factoryd.ChatMessage{}, false},
		{"a routine run with no poke", kernel.Event{Kind: kernel.EventRoutineRan, TaskID: "t-1", Detail: map[string]any{"routine": "digest"}}, card, factoryd.ChatMessage{}, false},
		{"a routine run's poke", kernel.Event{Kind: kernel.EventRoutineRan, TaskID: "t-1", Detail: map[string]any{"routine": "digest", "run": float64(3), "schedule": "every Monday", "poke": "The digest is ready."}}, card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "The digest is ready.", Decider: "routine digest · run 3 · every Monday"}, true},
		{"a question the factory answered as it asked", asked("t-1", map[string]any{"question": "Which store?", "settled": "answered"}), card, factoryd.ChatMessage{}, false},
		{"a plan question's row of the planner", asked("t-1", map[string]any{"question": "Which store?", "revision": float64(2)}), card, factoryd.ChatMessage{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := factoryd.PokeOf(tt.e, tt.t, kernel.Task{})
			if ok != tt.ok {
				t.Fatalf("PokeOf ok = %v, want %v", ok, tt.ok)
			}
			if !ok {
				return
			}
			tt.want.Role = "assistant"
			tt.want.BirthKind = tt.e.Kind
			if tt.e.Kind != kernel.EventAutonomyChanged && tt.e.Kind != kernel.EventChatBudgetSpent {
				tt.want.TaskID = tt.e.TaskID
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("PokeOf = %+v,\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestADeliveryLevelFollowsTheRowsKind(t *testing.T) {
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{"code": {Repository: "sf/code", Notify: []string{"sebastian"}}}}
	for _, tt := range []struct {
		name string
		m    factoryd.ChatMessage
		want string
	}{
		{"a chat budget spent", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: kernel.EventChatBudgetSpent}, factoryd.LevelNeedsYou},
		{"a stranded hold", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: kernel.EventCardHoldStranded}, factoryd.LevelNeedsYou},
		{"an escalation", factoryd.ChatMessage{Kind: factoryd.MessageEscalation, BirthKind: kernel.EventQuestionAsked}, factoryd.LevelNeedsYou},
		{"the chat's ask", factoryd.ChatMessage{Kind: factoryd.MessageAsk}, factoryd.LevelNeedsYou},
		{"a card ended", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: kernel.EventTaskEnded}, factoryd.LevelAll},
		{"a plan done", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: kernel.EventAllChildrenDone}, factoryd.LevelAll},
		{"a merge", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: kernel.EventPullRequestMerged}, ""},
		{"a level change", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: kernel.EventAutonomyChanged}, ""},
	} {
		got := factoryd.AskPlan(tree, "sf/code", tt.m)
		if got.RowLevel != tt.want || !got.On || !slices.Equal(got.Derived, []string{"sebastian"}) {
			t.Errorf("%s: plan = %+v, want level %q, on, derived [sebastian]", tt.name, got, tt.want)
		}
	}
}

func TestAPlanFallsBackToApproversAndHonoursAProjectsSwitch(t *testing.T) {
	no := false
	tree := policy.Tree{Document: policy.Document{Approvers: []string{"anna"}}, Projects: map[string]policy.ProjectConfig{
		"quiet": {Repository: "sf/quiet", Notify: []string{"sebastian"}, Messengers: &no},
		"bare":  {Repository: "sf/bare"},
	}}
	m := factoryd.ChatMessage{Kind: factoryd.MessageEscalation}
	if got := factoryd.AskPlan(tree, "sf/quiet", m); got.On || !slices.Equal(got.Derived, []string{"sebastian"}) {
		t.Errorf("the quiet project's plan = %+v, want delivery off", got)
	}
	if got := factoryd.AskPlan(tree, "sf/bare", m); !got.On || !slices.Equal(got.Derived, []string{"anna"}) {
		t.Errorf("a project with no notify list = %+v, want the approvers", got)
	}
	if got := factoryd.AskPlan(tree, "sf/unknown", m); !got.On || !slices.Equal(got.Derived, []string{"anna"}) {
		t.Errorf("a repository of no project = %+v, want delivery on to the approvers", got)
	}
}
