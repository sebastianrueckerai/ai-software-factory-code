package factoryd

import (
	"testing/fstest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// checkinPromptStep is the check-in's step at moment: checkin-gate,
// checkin-session or checkin-dead.
func checkinPromptStep(moment string) string { return "checkin-" + moment }

// auditFacts are the audit's call: on a later part of a diff in parts, or
// on the first.
type auditFacts struct{ Part bool }

func auditText(f auditFacts) (string, error) {
	if f.Part {
		return auditPartFacts, nil
	}
	return "", nil
}

// sessionFixture is a session step's example brief: the card's brief, and
// the guide of a report session.
func sessionFixture(step string, b harness.TaskBrief) worker.SessionBrief {
	b.Step = step
	if b.Objective == "" {
		b.Objective = "Count the skipped rows."
	}
	return worker.SessionBrief{Brief: b, Tag: "T"}
}

func init() {
	prompts.RegisterFacts("audit", auditText)
	prompts.RegisterFacts("review", reviewCallPrompt)
	prompts.RegisterFacts("delta", deltaPrompt)
	prompts.RegisterFacts("judgement", judgementText)
	prompts.RegisterFacts("answer", answerSystem)
	prompts.RegisterFacts("track", trackFacts)
	prompts.RegisterFacts("card-edit", cardEditPrompt)

	checkin := []string{"factoryd.(*session).runCheckin"}
	prompts.RegisterStep("checkin-gate", checkin, "")
	prompts.RegisterStep("checkin-session", checkin, "")
	prompts.RegisterStep("checkin-dead", checkin, "")
	prompts.RegisterStep("case-checkin", []string{"factoryd.(*ladder).rung1Converse"}, "")
	prompts.RegisterStep("card-editor", []string{"factoryd.(*CardEditor).ask"}, cardEditFacts{Refused: true})
	review := []string{"factoryd.(*gates).ModelReview"}
	prompts.RegisterStep("model-review", review, reviewFacts{Gates: GateResults{ChecksPassed: true}})
	prompts.RegisterStep("model-review-part", review, reviewFacts{Part: true})
	audit := []string{"factoryd.(*gates).GateAudit"}
	prompts.RegisterStep("security-audit", audit, auditFacts{})
	prompts.RegisterStep("security-audit-part", audit, auditFacts{Part: true})
	prompts.RegisterStep("gate-supervisor", []string{"factoryd.(*gates).SuperviseGate"}, "")
	prompts.RegisterStep("delta-planner", []string{"factoryd.(*gates).draftDelta"}, deltaFacts{})
	prompts.RegisterStep("holdout-proposer", []string{"factoryd.(*proofs).proposeHoldouts"}, holdoutSystem)
	prompts.RegisterStep("proof-judgment", []string{"factoryd.(*proofs).askJudgment"}, "")
	prompts.RegisterStep("judgement", []string{"factoryd.(*gates).judgeArtifacts"}, judgementFacts{"Does the page read calm?"})
	prompts.RegisterStep("answer-screener", []string{"factoryd.(*session).ScreenAnswer"}, screenMarkers{"===ANSWER-T", "ANSWER-T==="})
	prompts.RegisterStep("track", []string{"factoryd.(*gates).trackDecision"}, 600)
	prompts.RegisterStep("thin-issue", []string{"factoryd.(*gates).thinIssue"}, "")
	prompts.RegisterStep("asked-question", []string{"factoryd.(*gates).textFact"}, "")
	prompts.RegisterStep("several-asks", []string{"factoryd.(*gates).textFact"}, "")
	prompts.RegisterStep("plan-namer", []string{"factoryd.(*Namer).Name"}, "")
	prompts.RegisterStep("follow-liveness", []string{"factoryd.(*upkeep).followModelAnswers"}, followModelSystem)

	coder := []string{policy.ToolEscalate, policy.ToolRequestInfo, policy.ToolDelegate}
	prompts.RegisterStep("coding", []string{"factoryd.(*flow).RunSession"}, sessionFixture("coding", harness.TaskBrief{Tools: coder}))
	prompts.RegisterStep("coding-card", []string{"factoryd.(*flow).RunSession"},
		sessionFixture("coding-card", harness.TaskBrief{Tools: coder, CardRole: kernel.RoleFeature}))
	for _, step := range plannerSteps {
		prompts.RegisterStep(step, []string{"factoryd.(*planning).planStep"},
			sessionFixture(step, harness.TaskBrief{ReportMode: true, Report: planGuide(step, policy.PlanShape{MinCards: 1, MaxCards: 20}, nil, "")}))
	}
	prompts.RegisterStep("prover", []string{"factoryd.(*session).RunReport"},
		sessionFixture("prover", harness.TaskBrief{ReportMode: true, Report: proverGuide(agentDocPlan(), nil, nil)}))
	prompts.RegisterStep("screening", []string{"factoryd.(*session).RunReport"},
		sessionFixture("screening", harness.TaskBrief{ReportMode: true}))
	prompts.RegisterStep("repo-map", []string{"factoryd.(*planning).explore"},
		sessionFixture("repo-map", harness.TaskBrief{ReportMode: true, Map: agentDocLoopMap}))
	prompts.RegisterStep("message-responder", []string{"factoryd.(*messenger).MessageSession"}, sessionMessage(kernel.ChatUser, "Why is the check red?"))
	prompts.RegisterStep("message-responder-human", []string{"factoryd.(*messenger).MessageSession"}, sessionMessage("sebastian", "Why is the check red?"))
	prompts.RegisterStep("supervisor-guidance", []string{"factoryd.(*messenger).message"}, "Run bash check changed before you end the session.")
	prompts.RegisterStep("nudge", []string{"factoryd.(*messenger).nudge"}, Nudge{Tool: "bash", Call: "go test ./...", Count: 3}.Text())
	prompts.RegisterStep("limit-note", []string{"factoryd.(*session).watchLimits"},
		"factoryd: 12 minutes of agent time are left. Wrap up: commit what works and end with your last message.")
	prompts.RegisterStep("workflow-warning", nil, worker.WorkflowDirMessage(".forgejo", ".forgejo/workflows/ci.yml"))
}

// agentDocPlan is the fixture plan the delta, hold-out and prover
// captures share.
func agentDocPlan() Plan {
	return Plan{
		Spec:    &Spec{Outcome: "The counter counts every row the query returns, skipped ones included."},
		Summary: "One card fixes the counter; one criterion proves it.",
		Criteria: []PlanCriterion{{
			ID: "c1", Kind: "test", Claim: "the counter counts a row the query skips",
			Inputs: "the fixture table with one skipped row", Expected: "a count of 1",
		}},
		Cards: []PlanCard{{
			Key: "f1", Role: kernel.RoleFeature, Title: "Fix the counter", Brief: "Count skipped rows.",
			Directories: []string{"internal/foo"},
		}},
	}
}

// agentDocLoopAgents is the fixture repository's AGENTS.md: the rules the
// harness reads off the working tree into the system prompt. Fixture
// words, read the way the real ones are.
const agentDocLoopAgents = `Rules of this repository:

- Go code is formatted with gofmt and vetted with go vet; a change that
  fails either is not done.
- Every behaviour change carries a test that failed first.
- Keep commits small; the factory pushes them as they are.
`

// agentDocLoopMap is the repository map the map step's session starts
// from: the worker's map of the fixture repository's root.
var agentDocLoopMap = worker.RepoMap(fstest.MapFS{
	"AGENTS.md":           {Data: []byte(agentDocLoopAgents)},
	"go.mod":              {Data: []byte("module fixture.example/project\n")},
	"internal/store/a.go": {Data: []byte("// Package store keeps the counter's rows.\npackage store\n")},
}, []string{"."})
