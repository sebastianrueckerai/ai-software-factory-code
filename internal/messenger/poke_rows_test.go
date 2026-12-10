package messenger_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// pokeFaceRow is the ask row the face of case c on card writes as it reaches
// the human, as the store reads it back, choices the case's own.
func pokeFaceRow(card factoryd.Task, c factoryd.Case, choices ...string) map[string]any {
	same := func(s string) string { return s }
	face := factoryd.FaceRow(c, card, factoryd.FactsOf(c), "", nil, same, same)
	ask, _ := face["ask"].(string)
	b, _ := json.Marshal(factoryd.AskRow(c, card, c.Problem, ask, 0, face, choices, nil, same))
	var read map[string]any
	_ = json.Unmarshal(b, &read)
	return read
}

func pokeCriteriaRow(plan factoryd.Task, kind string, open, unchecked []string, of int) map[string]any {
	return pokeFaceRow(plan, factoryd.OnOpen(factoryd.Case{ID: 7, TaskID: plan.ID, Kind: factoryd.CasePlanCriteria, Status: factoryd.CaseAtHuman,
		Facts: map[string]any{"approval": 30, "approval_kind": kind}}, open, unchecked, of))
}

func pokeMergeRow(card factoryd.Task, spec factoryd.MergeSpec) map[string]any {
	b, _ := json.Marshal(spec)
	c, err := factoryd.RequestCase(factoryd.ApprovalRequest{ID: 31, Kind: factoryd.ApprovalMerge, TaskID: card.ID, PRNumber: 612, Spec: b})
	if err != nil {
		panic(err)
	}
	c.ID, c.Status = 8, factoryd.CaseAtHuman
	return pokeFaceRow(card, c)
}

func TestAnEventBecomesItsPokeRow(t *testing.T) {
	card := factoryd.Task{ID: "t-1", Kind: "agent", IssueNumber: 603, Objective: "Session store: pick the table's store\n\nAcceptance:\n- one store", SpentEUR: 0.214, Track: "direct"}
	child := card
	child.Parent = "t-plan"
	plan := factoryd.Task{ID: "t-plan", Kind: "agent", IssueNumber: 558, Objective: "Members page", Track: "plan"}
	held := factoryd.Task{ID: "t-h", Kind: "human", Status: "waiting-agent", Objective: "main is still red", Source: factoryd.SourceStillRed}
	faced := held
	faced.Status, faced.IssueNumber = "waiting-human", 70
	agentDid := func(kind, level string, more map[string]any) factoryd.Event {
		d := map[string]any{"autonomy": level, "merge_rule": "human", "decider": "agent"}
		for k, v := range more {
			d[k] = v
		}
		return factoryd.Event{Kind: kind, TaskID: "t-1", Actor: "sebastian", Detail: d}
	}
	const named = "#603 (Session store: pick the table's store)"
	holdEnded := func(status string) factoryd.Event {
		return factoryd.Event{Kind: factoryd.EventCardHoldStranded, TaskID: "t-1", Detail: map[string]any{"release_task": "t-9", "release": "#31 (plan #30)", "release_issue": float64(31), "status": status}}
	}
	stranded, failedRelease := holdEnded("closed"), holdEnded("failed")
	heldOn := func(release string) factoryd.Task {
		c := card
		c.Status, c.Hold = "queued", &factoryd.CardHold{Reason: "after the pg split", Release: release, By: "sebastian"}
		return c
	}
	withStatus := func(status string) factoryd.Task { c := card; c.Status = status; return c }
	asked := func(task string, detail map[string]any) factoryd.Event {
		return factoryd.Event{Kind: factoryd.EventQuestionAsked, TaskID: task, Detail: detail}
	}
	withdrawn := func(detail map[string]any) factoryd.Event {
		return factoryd.Event{Kind: factoryd.EventQuestionWithdrawn, TaskID: "t-1", Detail: detail}
	}
	ended := func(detail map[string]any) factoryd.Event {
		return factoryd.Event{Kind: factoryd.EventTaskEnded, TaskID: "t-1", Detail: detail}
	}
	const gate = "policy: policy version 669: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml, .forgejo/workflows/pr.yml"
	retry := []string{"Try the failed card again", "Not now"}
	for _, tt := range []struct {
		name string
		e    factoryd.Event
		t    factoryd.Task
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
		{"rung 0's withdrawal on a roll card keeps its reason", factoryd.Event{Kind: factoryd.EventQuestionWithdrawn, TaskID: "t-r", Detail: map[string]any{"case_kind": string(factoryd.CaseGateStop),
			"reason": "every check on head 1a2b3c4 is green, so the factory resumed the checks wait"}},
			factoryd.Task{ID: "t-r", Kind: "agent", IssueNumber: 2255, Source: factoryd.SourceRoll, Objective: "Deploy the new images factoryd, gateway, worker, ci-runner"},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "#2255 needs you no more: every check on head 1a2b3c4 is green, so the factory resumed the checks wait."}, true},
		{"a withdrawal past a notice's length even by number drops its reason", withdrawn(map[string]any{"reason": "factoryd closed pull request #12: the branch it came from was deleted on the fork, no other branch of the fork or of the repository holds its commits any more, and none can be pushed again"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " needs you no more."}, true},
		{"a merge request pokes nobody", factoryd.Event{Kind: factoryd.EventApprovalRequested, TaskID: "t-1", Detail: map[string]any{"kind": "merge", "pr": float64(612), "class": "high"}}, card, factoryd.ChatMessage{}, false},
		{"an agent's merge request on red checks", factoryd.Event{Kind: factoryd.EventApprovalRequested, TaskID: "t-1", Detail: map[string]any{"kind": "merge", "pr": float64(612), "class": "normal", "factory": false, "red_checks": true, "checks": "red"}}, card, factoryd.ChatMessage{}, false},
		{"a factory merge request on red checks", factoryd.Event{Kind: factoryd.EventApprovalRequested, TaskID: "t-1", Detail: map[string]any{"kind": "merge", "pr": float64(612), "class": "normal", "factory": true, "red_checks": true, "checks": "red"}}, card, factoryd.ChatMessage{}, false},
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
		{"a plan pokes nobody", factoryd.Event{Kind: factoryd.EventApprovalRequested, TaskID: "t-plan", Detail: map[string]any{"kind": "plan", "revision": float64(2), "cards": float64(6)}}, plan, factoryd.ChatMessage{}, false},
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
			"source": factoryd.SourceStillRed, "held": true, "case_id": float64(40)}), held, factoryd.ChatMessage{}, false},
		{"a human card's face", asked("t-h", pokeFaceRow(faced, factoryd.Case{ID: 40, TaskID: "t-h", Kind: factoryd.CaseRedMain, Status: factoryd.CaseAtHuman,
			Problem: "Main is still red at abc1234. Fix it, or revert?", Facts: map[string]any{"ask": "Main is still red at abc1234. Fix it, or revert?",
				"why": "The remedy merged and main stayed red.", "source": factoryd.SourceStillRed}})), faced,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: "#70 (main is still red) needs you. The remedy merged and main stayed red."}, true},
		{"a held card's withdrawal", factoryd.Event{Kind: factoryd.EventQuestionWithdrawn, TaskID: "t-h", Detail: map[string]any{"reason": "the factory closed pull request #1: x", "held": true}}, held, factoryd.ChatMessage{}, false},
		{"a criteria gap", factoryd.Event{Kind: factoryd.EventApprovalRequested, TaskID: "t-plan", Detail: map[string]any{"kind": "criteria", "open": []any{"c1", "c2"}, "of": float64(3),
			"problem": factoryd.CriteriaGapReason([]string{"c1", "c2"})}}, plan, factoryd.ChatMessage{}, false},
		{"criteria never judged", factoryd.Event{Kind: factoryd.EventApprovalRequested, TaskID: "t-plan", Detail: map[string]any{"kind": "criteria_rerun", "open": []any{"a", "b", "c"},
			"unchecked": []any{"a", "b", "c"}, "of": float64(3), "problem": "criteria never judged: the criteria gate has not settled a, b. c is yours to settle on this card"}}, plan, factoryd.ChatMessage{}, false},
		{"a criteria gap's face", asked("t-plan", pokeCriteriaRow(plan, factoryd.ApprovalCriteria, []string{"c1", "c2"}, nil, 3)), plan,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: "#558 (Members page) needs you. Plan “Members page” finished, but 2 of 3 promises are not met. Settle each one. " +
				"Until both are settled, the plan stays open and holds production deploys."}, true},
		{"the face of criteria never judged", asked("t-plan", pokeCriteriaRow(plan, factoryd.ApprovalCriteriaRerun, []string{"a", "b", "c"}, []string{"a", "b", "c"}, 3)), plan,
			factoryd.ChatMessage{Kind: factoryd.MessageEscalation, Content: "#558 (Members page) needs you. Plan “Members page” finished, but no test checked its 3 promises. Settle each one. " +
				"Until all 3 are settled, the plan stays open and holds production deploys."}, true},
		{"a resource request pokes nobody", factoryd.Event{Kind: factoryd.EventApprovalRequested, TaskID: "t-1", Detail: map[string]any{"kind": "resource"}}, card, factoryd.ChatMessage{}, false},
		{"a failure whose reason does not fit", ended(map[string]any{"state": "failed", "reason": gate}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " failed.", Choices: retry}, true},
		{"a failure that fits names its reason's first line", ended(map[string]any{"state": "failed", "reason": "checks: the checks failed on c1.\noutput tail:\nFAIL TestStore"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " failed: the checks failed on c1.", Choices: retry}, true},
		{"a failure whose reason is no code word's", ended(map[string]any{"state": "failed", "reason": "the runner lost its disk"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " failed: the runner lost its disk.", Choices: retry}, true},
		{"a long title is cut at a word", ended(map[string]any{"state": "done"}),
			factoryd.Task{ID: "t-1", Kind: "agent", IssueNumber: 603, Objective: "Board export: keep the nightly snapshots in Postgres and SQLite beside the export", SpentEUR: 0.214},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. #603 (Board export: keep the nightly snapshots in Postgres and SQLite…) is done and live. It cost 0.21 EUR."}, true},
		{"a card done", ended(map[string]any{"state": "done"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. " + named + " is done and live. It cost 0.21 EUR."}, true},
		{"a plan's card done", ended(map[string]any{"state": "done"}), child, factoryd.ChatMessage{}, false},
		{"a plan done filing its cards", factoryd.Event{Kind: factoryd.EventTaskEnded, TaskID: "t-plan", Detail: map[string]any{"state": "done"}}, plan, factoryd.ChatMessage{}, false},
		{"a merge waits for the chain", factoryd.Event{Kind: factoryd.EventPullRequestMerged, TaskID: "t-1", Detail: map[string]any{"pr": float64(9), "by": factoryd.MergeUser}}, withStatus("merged"),
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. " + named + " is merged. The checks on main run now."}, true},
		{"a merge already done informs nobody", factoryd.Event{Kind: factoryd.EventPullRequestMerged, TaskID: "t-1", Detail: map[string]any{"pr": float64(9), "by": factoryd.MergeUser}}, withStatus("done"), factoryd.ChatMessage{}, false},
		{"a closed card", ended(map[string]any{"state": "closed"}), card, factoryd.ChatMessage{}, false},
		{"a chat task", ended(map[string]any{"state": "failed"}), factoryd.Task{ID: "t-1", Kind: factoryd.KindChat}, factoryd.ChatMessage{}, false},
		{"a plan done", factoryd.Event{Kind: factoryd.EventAllChildrenDone, TaskID: "t-plan", Detail: map[string]any{"cards": float64(6)}}, plan,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. The plan #558 (Members page) is done: all 6 cards."}, true},
		{"a chat budget spent", factoryd.Event{Kind: factoryd.EventChatBudgetSpent, TaskID: "t-chat-linkshort-2000-01", Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
			Detail: map[string]any{"budget_eur": float64(15), "spent_eur": 14.96, "suggest_eur": float64(3)}}, factoryd.Task{ID: "t-chat-linkshort-2000-01", Kind: factoryd.KindChat},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "The chat's budget for this month is used up: 14.96 of 15.00 EUR spent. Its turns wait until it is funded or the month turns."}, true},
		{"a level change", factoryd.Event{Kind: factoryd.EventAutonomyChanged, Actor: "sebastian", Detail: map[string]any{"from": "manual", "to": "assisted"}}, factoryd.Task{},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. sebastian set the autonomy from manual to assisted."}, true},
		{"a cap change", factoryd.Event{Kind: factoryd.EventAutonomyChanged, Actor: "sebastian", Detail: map[string]any{"from": "assisted", "to": "assisted", "queue_cap": float64(5)}}, factoryd.Task{},
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. sebastian set the queue cap to 5."}, true},
		{"a level change that changed nothing", factoryd.Event{Kind: factoryd.EventAutonomyChanged, Actor: "sebastian", Detail: map[string]any{"from": "assisted", "to": "assisted"}}, factoryd.Task{}, factoryd.ChatMessage{}, false},
		{"the agent's retry", agentDid(factoryd.EventCardRetried, "assisted", map[string]any{}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. The agent tried " + named + " again.", Decider: "assisted level · retried by the agent"}, true},
		{"the agent's filing at full auto", agentDid(factoryd.EventCardFiled, "autonomous", map[string]any{"merge_rule": "auto"}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. The agent filed " + named + ".", Decider: "full auto level · filed by the agent"}, true},
		{"the agent's grant", agentDid(factoryd.EventSessionGranted, "assisted", map[string]any{}), card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "Nothing for you. The agent gave " + named + " one more session.", Decider: "assisted level · granted by the agent"}, true},
		{"the agent's filing at manual", agentDid(factoryd.EventCardFiled, "manual", map[string]any{}), card, factoryd.ChatMessage{}, false},
		{"the member's retry", factoryd.Event{Kind: factoryd.EventCardRetried, TaskID: "t-1", Detail: map[string]any{"autonomy": "assisted", "decider": "member"}}, card, factoryd.ChatMessage{}, false},
		{"a stranded hold", stranded, heldOn("t-9"),
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " stays on hold: its release card #31 (plan #30) was closed. Release the hold or hold it again."}, true},
		{"a hold whose release card failed", failedRelease, heldOn("t-9"),
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: named + " stays on hold: its release card #31 (plan #30) failed. Retry #31 or release the hold."}, true},
		{"a hold released before the pass", stranded, withStatus("queued"), factoryd.ChatMessage{}, false},
		{"a hold a retry's card took over", stranded, heldOn("t-9-r1"), factoryd.ChatMessage{}, false},
		{"an event no poke reads", factoryd.Event{Kind: factoryd.EventCardCommented, TaskID: "t-1"}, card, factoryd.ChatMessage{}, false},
		{"a routine run with no poke", factoryd.Event{Kind: factoryd.EventRoutineRan, TaskID: "t-1", Detail: map[string]any{"routine": "digest"}}, card, factoryd.ChatMessage{}, false},
		{"a routine run's poke", factoryd.Event{Kind: factoryd.EventRoutineRan, TaskID: "t-1", Detail: map[string]any{"routine": "digest", "run": float64(3), "schedule": "every Monday", "poke": "The digest is ready."}}, card,
			factoryd.ChatMessage{Kind: factoryd.MessagePoke, Content: "The digest is ready.", Decider: "routine digest · run 3 · every Monday"}, true},
		{"a question the factory answered as it asked", asked("t-1", map[string]any{"question": "Which store?", "settled": "answered"}), card, factoryd.ChatMessage{}, false},
		{"a plan question's row of the planner", asked("t-1", map[string]any{"question": "Which store?", "revision": float64(2)}), card, factoryd.ChatMessage{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := factoryd.PokeOf(tt.e, tt.t, factoryd.Task{})
			if ok != tt.ok {
				t.Fatalf("PokeOf ok = %v, want %v", ok, tt.ok)
			}
			if !ok {
				return
			}
			tt.want.Role = "assistant"
			tt.want.BirthKind = tt.e.Kind
			if tt.e.Kind != factoryd.EventAutonomyChanged && tt.e.Kind != factoryd.EventChatBudgetSpent {
				tt.want.TaskID = tt.e.TaskID
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("PokeOf = %+v,\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestAHelpersPokesNameItsStep(t *testing.T) {
	parent := factoryd.Task{ID: "t-c", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 2003, Objective: "Board export: import a snapshot back"}
	screening := factoryd.Task{ID: "t-screen", Kind: "agent", Status: "failed", Repository: "sf/code", Source: factoryd.SourceScreening, Parent: "t-c"}
	const of = "#2003 (Board export: import a snapshot back)"
	event := func(kind string, detail map[string]any) factoryd.Event {
		return factoryd.Event{Kind: kind, TaskID: "t-screen", IssueNumber: 2003, Detail: detail}
	}
	for _, tt := range []struct {
		name string
		e    factoryd.Event
		want string
	}{
		{"its ask", event(factoryd.EventQuestionAsked, map[string]any{"ask": "No machine could start the screening's session. Try again, or end the screening?",
			"why": "Several starts in a row waited for a machine with room, and no agent ran."}),
			of + " needs you. The screening asks. Several starts in a row waited for a machine with room, and no agent ran."},
		{"its withdrawn ask", event(factoryd.EventQuestionWithdrawn, map[string]any{"reason": "the screening ended"}),
			"The screening of " + of + " needs you no more: the screening ended."},
		{"its withdrawn flag", event(factoryd.EventQuestionWithdrawn, map[string]any{"reason": "the issue is closed", "case_kind": string(factoryd.CaseMonitorFlag)}),
			"The flag on the screening of " + of + " needs you no more: the issue is closed."},
		{"its failure", event(factoryd.EventTaskEnded, map[string]any{"state": "failed", "reason": "checks: the session found no plan."}),
			"The screening of " + of + " failed: the session found no plan."},
		{"the agent's grant", event(factoryd.EventSessionGranted, map[string]any{"autonomy": "assisted", "merge_rule": "human", "decider": "agent"}),
			"Nothing for you. The agent gave the screening of " + of + " one more session."},
	} {
		m, ok := factoryd.PokeOf(tt.e, screening, parent)
		if !ok || m.Content != tt.want || len(m.Choices) != 0 {
			t.Errorf("%s: the poke = %q, choices %v (ok %v); want %q with no choices", tt.name, m.Content, m.Choices, ok, tt.want)
		}
	}
	done := screening
	done.Status = "done"
	if m, ok := factoryd.PokeOf(event(factoryd.EventTaskEnded, map[string]any{"state": "done"}), done, parent); ok {
		t.Errorf("the screening's done end pokes %q, want no poke", m.Content)
	}
}

func TestMergedPokeInformsOnce(t *testing.T) {
	finished := time.Now()
	merged := factoryd.Task{ID: "t-1", Kind: "agent", IssueNumber: 603, Status: "merged", FinishedAt: &finished, Track: "direct"}
	merge := func(chain string, repair float64, covered bool) factoryd.Event {
		return factoryd.Event{Kind: factoryd.EventPullRequestMerged, TaskID: "t-1",
			Detail: map[string]any{"pr": float64(9), "by": factoryd.MergeUser, "chain": chain, "repair": repair, "covered": covered}}
	}
	for _, tt := range []struct {
		name string
		e    factoryd.Event
		want string
		ok   bool
	}{
		{"the chain running", merge("running", 0, false), "Nothing for you. #603 is merged. The checks on main run now.", true},
		{"the chain red with its repair", merge("failure", 1139, false), "Nothing for you. #603 is merged, and the checks on main failed. #1139 repairs them.", true},
		{"the chain red before its repair card files", merge("failure", 0, false), "Nothing for you. #603 is merged, and the checks on main failed.", true},
		{"another head's red, its repair on it", merge("running", 1139, false), "Nothing for you. #603 is merged, and the checks on main failed. #1139 repairs them.", true},
		{"a chain that already covers the card", merge("failure", 0, true), "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, ok := factoryd.PokeOf(tt.e, merged, factoryd.Task{})
			if ok != tt.ok {
				t.Fatalf("PokeOf ok = %v, want %v", ok, tt.ok)
			}
			if ok && m.Content != tt.want {
				t.Fatalf("poke = %q, want %q", m.Content, tt.want)
			}
		})
	}
}

func TestDonePokeSaysLive(t *testing.T) {
	m, ok := factoryd.PokeOf(factoryd.Event{Kind: factoryd.EventTaskEnded, TaskID: "t-1", Detail: map[string]any{"state": "done"}},
		factoryd.Task{ID: "t-1", Kind: "agent", IssueNumber: 603, Status: "done", SpentEUR: 0.214,
			Objective: "Session store: pick the table's store\n\nAcceptance:\n- one store", Track: "direct"}, factoryd.Task{})
	if !ok {
		t.Fatal("PokeOf ok = false, want the done poke")
	}
	want := "Nothing for you. #603 (Session store: pick the table's store) is done and live. It cost 0.21 EUR."
	if m.Content != want {
		t.Fatalf("poke = %q, want %q", m.Content, want)
	}
}

func TestADeliveryLevelFollowsTheRowsKind(t *testing.T) {
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{"code": {Repository: "sf/code", Notify: []string{"sebastian"}}}}
	for _, tt := range []struct {
		name string
		m    factoryd.ChatMessage
		want string
	}{
		{"a chat budget spent", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventChatBudgetSpent}, factoryd.LevelNeedsYou},
		{"a stranded hold", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventCardHoldStranded}, factoryd.LevelNeedsYou},
		{"an escalation", factoryd.ChatMessage{Kind: factoryd.MessageEscalation, BirthKind: factoryd.EventQuestionAsked}, factoryd.LevelNeedsYou},
		{"the chat's ask", factoryd.ChatMessage{Kind: factoryd.MessageAsk}, factoryd.LevelNeedsYou},
		{"a card ended", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventTaskEnded}, factoryd.LevelAll},
		{"a plan done", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventAllChildrenDone}, factoryd.LevelAll},
		{"a merge", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventPullRequestMerged}, ""},
		{"a level change", factoryd.ChatMessage{Kind: factoryd.MessagePoke, BirthKind: factoryd.EventAutonomyChanged}, ""},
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

func TestAnAsksMessageDropsAWhyPastItsBound(t *testing.T) {
	card := factoryd.Task{ID: "t-1", Kind: "agent", IssueNumber: 7, Objective: "Pages", Track: "direct"}
	why := ""
	for range 18 {
		why += "a long reason "
	}
	short, ok := factoryd.PokeOf(factoryd.Event{Kind: factoryd.EventQuestionAsked, TaskID: "t-1", Detail: map[string]any{"question": "Merge?", "why": "it fits"}}, card, factoryd.Task{})
	if !ok || short.Content != "#7 (Pages) needs you. It fits." {
		t.Errorf("a short why: %q, %v", short.Content, ok)
	}
	long, ok := factoryd.PokeOf(factoryd.Event{Kind: factoryd.EventQuestionAsked, TaskID: "t-1", Detail: map[string]any{"question": "Merge?", "why": why + "and more reasons that run past the bound of an ask's message, the whole of it.",
		"offers": []any{map[string]any{"value": "extend", "label": "Give more room"}}, "preselected": map[string]any{"action": "extend"}, "recommended_by": "the model review"}}, card, factoryd.Task{})
	if !ok || long.Content != "#7 (Pages) needs you. The model review suggests “Give more room”." {
		t.Errorf("a why past the bound: %q, %v", long.Content, ok)
	}
}

func TestAPokeKeepsTheMomentsItsWordsName(t *testing.T) {
	turn, fired := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC), time.Date(2026, 7, 1, 10, 30, 0, 0, time.UTC)
	var said factoryd.Moments
	q := factoryd.HumanQuestion{Ask: "The day cap is reached", Why: "Reset today's count, or it comes back at " + said.Say(turn, factoryd.LayoutClock),
		Happened: "It has fired since " + said.Say(fired, factoryd.LayoutWords) + ".", Moments: said}
	card := factoryd.Task{ID: "t-1", Kind: "human", IssueNumber: 603, Objective: "Session store", Status: "waiting-human"}
	e := factoryd.HumanAsk{Q: q, By: "factoryd", Asker: factoryd.SourceMonthCap, Via: factoryd.ViaFactoryd}.Event(card)
	b, err := json.Marshal(e.Detail)
	if err != nil {
		t.Fatal(err)
	}
	e.Detail = nil
	if err := json.Unmarshal(b, &e.Detail); err != nil {
		t.Fatal(err)
	}
	m, ok := factoryd.PokeOf(e, card, factoryd.Task{})
	if !ok {
		t.Fatal("no row")
	}
	if want := "#603 (Session store) needs you. Reset today's count, or it comes back at 00:00 UTC."; m.Content != want {
		t.Errorf("content = %q, want %q", m.Content, want)
	}
	if want := (factoryd.Moments{{At: turn, Layout: factoryd.LayoutClock}}); !reflect.DeepEqual(m.Moments, want) {
		t.Errorf("moments = %+v, want %+v", m.Moments, want)
	}
}

func TestForHumanNamesTheAnswersByTheirLabels(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"the human may take `extend`, `close` and `note`", "the human may take “Give more room”, “End the card” and “Not now”"},
		{"send it back (`deny_merge` with `request_changes`) or close it (`deny_merge` with `reject`)", "send it back (“Send it back”) or close it (“Reject and close it”)"},
		{"`withdraw` ends a monitor flag's ask", "`withdraw` ends a monitor flag's ask"},
		{"`set_dependency` names the card to wait for (`depends_on`)", "“Make it wait for a card” names the card to wait for"},
		{"Choose “It is met” or “It is not met” (`met` or `not_met`).", "Choose “It is met” or “It is not met”."},
		{"no key here", "no key here"},
	} {
		if got := factoryd.ForHuman(tc.in); got != tc.want {
			t.Errorf("ForHuman(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCardNameQuotesATitleWithNoIssue(t *testing.T) {
	for _, tt := range []struct {
		name  string
		t     factoryd.Task
		issue int64
		want  string
	}{
		{"an issue and a title", factoryd.Task{IssueNumber: 5, Objective: "Pages"}, 0, "#5 (Pages)"},
		{"the event's issue stands in", factoryd.Task{Objective: "Pages"}, 9, "#9 (Pages)"},
		{"the card's own issue wins", factoryd.Task{IssueNumber: 5, Objective: "Pages"}, 9, "#5 (Pages)"},
		{"an issue alone", factoryd.Task{IssueNumber: 5}, 0, "#5"},
		{"a title alone", factoryd.Task{Objective: "Pages"}, 0, "“Pages”"},
		{"neither", factoryd.Task{}, 0, ""},
	} {
		if got := factoryd.CardName(tt.t, tt.issue); got != tt.want {
			t.Errorf("%s: CardName = %q, want %q", tt.name, got, tt.want)
		}
	}
}
