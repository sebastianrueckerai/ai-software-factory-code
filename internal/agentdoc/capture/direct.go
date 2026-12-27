// Package capture runs the engine's agent steps for the agent context map
// (cmd/agentdoc) and exports a card's recorded life for tests and pages.
// A direct capture runs a step's real model client on an engine NewRunner
// builds, against the fake gateway, with fixture inputs built by the
// engine's own builders, and the spans it returns name what each builder
// contributed to the request that crossed the wire. A loop capture records
// an opencode session on the pinned binary. The exporter writes a card's
// replay fixture (factoryd export-fixture) and a moment's context
// (factoryd export-context) out of the database. Fixtures are data
// standing in for live cards, never live data.
package capture

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/digest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// agentDocTask is the task id every capture bills under; the fake gateway
// records it with the purpose header.
const agentDocTask = "agentdoc-fixture"

// agentDocClasses are the capability classes captures resolve aliases for:
// the coder class is the one that names the factoryd purposes' aliases in
// the policy.
var agentDocClasses = []string{"coder"}

// DirectIDs lists the direct factoryd agents the map captures.
func DirectIDs() []string {
	return []string{"checkin", "model-review", "security-audit", "gate-supervisor",
		"judgement", "delta-planner", "holdout-proposer", "proof-judgment",
		"answer-screener", "track", "thin-issue", "intent-check", "asked-question", "several-asks", "card-editor",
		"case-checkin", "architect", "plan-namer", "field-repair", "digest", "image-look", "follow-liveness"}
}

// DirectAnswer is the answer the fake gateway scripts for direct
// agent id: the one answer that ends its capture on its first call, a
// typed step's fitting its answer type. The gateway gives it as the
// arguments of the answer tool a call forces.
func DirectAnswer(id string) string {
	switch id {
	case "case-checkin":
		return agentDocRungAnswer
	case "architect":
		return `{"answer":"keep","advice":"Put the count in internal/board and call it from internal/console."}`
	case "architect-audit":
		return `{"rules":"structure/engine-importers: only cmd/factoryd and the parts on top import the engine. The console reads the board through internal/board and leaves the engine's import list.",` +
			`"record":{"title":"The board reads through its own part","situation":"The plan moved the board reader out of the engine.","decision":"The console imports internal/board and not the engine for the board."}}`
	case "plan-namer":
		return `{"name":"Count skipped rows"}`
	case "field-repair":
		return `{"text":"The card ends, and its issue closes."}`
	case "holdout-proposer":
		return `{"holdouts":[]}`
	case "proof-judgment":
		return `{"proofs":[{"proof":"c1","judgment":"can_pass","reason":"The card f1 changes internal/foo, where the counter lives."},{"proof":"holdout-2","judgment":"can_pass","reason":"The outline plans the log in round 2, and keys.Log comes with it."}]}`
	case "follow-liveness":
		return `{"ok":true}`
	case "model-review":
		return `{"summary":"The change counts the skipped rows as briefed.","findings":[],"strict_improvement":false}`
	case "security-audit":
		return `{"findings":[]}`
	case "gate-supervisor":
		return `{"action":"wait","diagnosis":"The checks are still running."}`
	case "judgement":
		return `{"verdict":"met","reason":"The artifact shows the skipped rows counted."}`
	case "delta-planner":
		return `{"card":{"title":"Count the skipped rows","why":"The criterion is unmet.","summary":"Counts the rows the import skips.",` +
			`"brief":"Count the skipped rows.","directories":[],"depends_on":[],"acceptance":[{"text":"A test counts 3 skipped rows."}],"rung":"cheap"}}`
	case "answer-screener":
		return `{"clear":true}`
	case "track":
		return `{"track":"direct"}`
	case "thin-issue":
		return `{"thin":false}`
	case "intent-check":
		return `{"label":"inside"}`
	case "asked-question":
		return `{"asks":false}`
	case "several-asks":
		return `{"several":false}`
	case "card-editor":
		return `{"headline":"The fix changed the importer, not the counter.","summary":"The card was to count the skipped rows.","effects":[{"choice":"Send back to the planner","effect":"The planner writes the card's plan again."},{"choice":"End the card","effect":"The card ends, and the fix of the importer stays unmerged."},{"choice":"Not now","effect":"The card stays as it is, and your note goes to its record."}]}`
	}
	return `{"decision":"continue"}`
}

// Direct drives agent id's first model call through the real
// client against the gateway at gwURL and returns the spans the map
// locates in it. hc nil means http.DefaultClient.
func Direct(ctx context.Context, id, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	switch id {
	case "checkin":
		return agentDocCheckin(ctx, gwURL, v, hc)
	case "model-review":
		return agentDocReview(ctx, gwURL, v, hc)
	case "security-audit":
		return agentDocAudit(ctx, gwURL, v, hc)
	case "gate-supervisor":
		return agentDocGateSupervisor(ctx, gwURL, v, hc)
	case "judgement":
		return agentDocJudgement(ctx, gwURL, v, hc)
	case "delta-planner":
		return agentDocDelta(ctx, gwURL, v, hc)
	case "holdout-proposer":
		return agentDocHoldout(ctx, gwURL, v, hc)
	case "proof-judgment":
		return agentDocProofJudgment(ctx, gwURL, v, hc)
	case "answer-screener":
		return agentDocAnswer(ctx, gwURL, v, hc)
	case "track":
		return agentDocTrack(ctx, gwURL, v, hc)
	case "thin-issue":
		return agentDocThinIssue(ctx, gwURL, v, hc)
	case "intent-check":
		return agentDocIntentCheck(ctx, gwURL, v, hc)
	case "asked-question", "several-asks":
		return agentDocTextFact(ctx, gwURL, v, hc, id)
	case "card-editor":
		return agentDocCardEditor(ctx, gwURL, v, hc)
	case "case-checkin":
		return agentDocCaseCheckin(ctx, gwURL, v, hc)
	case "architect":
		return agentDocArchitect(ctx, gwURL, v, hc)
	case "architect-audit":
		return agentDocArchitectAudit(ctx, gwURL, v, hc)
	case "plan-namer":
		return agentDocNamer(ctx, gwURL, v, hc)
	case "field-repair":
		return agentDocFieldRepair(ctx, gwURL, v, hc)
	case "digest":
		return agentDocDigest(ctx, gwURL, v, hc)
	case "image-look":
		return agentDocImageLook(ctx, gwURL, v, hc)
	case "follow-liveness":
		return agentDocFollow(ctx, gwURL, v, hc)
	}
	return nil, fmt.Errorf("agentdoc: unknown factoryd agent %q", id)
}

// agentDocEngine is the engine a capture runs one step on, built through
// NewRunner: store, kube and m are the clients the step reads, the others
// answer nothing and its timeline keeps nothing.
func agentDocEngine(v policy.Version, store factoryd.Store, k kube.Kube, m *factoryd.SupervisorModel, workerPort int) (*factoryd.Runner, error) {
	if m == nil {
		m = &factoryd.SupervisorModel{}
	}
	return factoryd.NewRunner(factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "agentdoc",
		RegistryHost:         "agentdoc.invalid",
		GatewayURL:           "http://agentdoc.invalid",
		GitBaseURL:           "http://agentdoc.invalid",
		WorkerPort:           workerPort,
		Models:               activityio.ModelLadder{Start: "factory/" + policy.Small, Stronger: "factory/" + policy.Big},
		AnswerTokens:         2048,
		HeadroomTokens:       16384,
		EgressCanary:         "canary.invalid:443",
		EgressDirectIP:       "192.0.2.1:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases:               agentDocLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               func() policy.Version { return v },
		PolicyVersion:        func(_ context.Context, id int64) (policy.Version, bool, error) { return v, id == v.ID, nil },
		Workflows:            agentDocWorkflows{},
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
		Timeline:             &factoryd.Timeline{Objects: agentDocObjects{}},
	}, store, k, nil, nil, nil, m)
}

// agentDocLeases holds no server.
type agentDocLeases struct{}

func (agentDocLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (agentDocLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// agentDocWorkflows starts no workflow: a capture that reaches one fails.
type agentDocWorkflows struct{ factoryd.Workflows }

// agentDocObjects keeps nothing: every read finds no object.
type agentDocObjects struct{}

func (agentDocObjects) Put(context.Context, string, []byte) error   { return nil }
func (agentDocObjects) Get(context.Context, string) ([]byte, error) { return nil, nil }
func (agentDocObjects) Delete(context.Context, string) error        { return nil }

// agentDocModel is the supervisor client as production wires it
// (cmd/factoryd supervisorModel): the same budget, so max_tokens on the
// page is the real one.
func agentDocModel(gwURL string, v policy.Version, purpose string, hc *http.Client) (*factoryd.SupervisorModel, string, error) {
	alias := v.Document.FactoryModel(agentDocClasses, purpose)
	if alias == "" {
		return nil, "", fmt.Errorf("agentdoc: the policy names no %s model for class %v", purpose, agentDocClasses)
	}
	return &factoryd.SupervisorModel{GatewayURL: gwURL, Token: "agentdoc",
		Budget: worker.TokenBudget{AnswerTokens: 2048, HeadroomTokens: 16384}, HTTP: hc}, alias, nil
}

// agentDocJSON is a string as it sits inside a marshalled JSON input:
// string spans locate in the decoded user content, where every embedded
// string appears in this escaped form.
func agentDocJSON(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return fmt.Sprintf("%q", s)
	}
	return string(b)
}

// agentDocWithAnswer is spans and the span of the answer tool p's call
// forces, as it sits in the request's tools.
func agentDocWithAnswer(p prompts.Prompt, spans []agentdoc.Span) ([]agentdoc.Span, error) {
	tool, ok := p.Answer()
	if !ok {
		return nil, factoryd.NoAnswerType(p)
	}
	raw, err := json.Marshal(factoryd.WireTool(tool))
	if err != nil {
		return nil, err
	}
	return append(spans, agentdoc.Span{Name: "tool " + tool.Name, Symbol: "prompts.AnswerTool", Kind: agentdoc.KindBuilder,
		Place: agentdoc.PlaceTools, Text: string(raw)}), nil
}

// agentDocStanding is the span of what p's profile joins before its
// facts: the forms, the chunks and the paragraph, and the blank line Build
// puts before the facts.
func agentDocStanding(p prompts.Prompt) agentdoc.Span {
	text := p.Standing()
	if text != "" && p.Facts() != "" {
		text += "\n\n"
	}
	return agentdoc.Span{Name: "the profile's texts", Symbol: "prompts.Build", Kind: agentdoc.KindBuilder,
		Place: agentdoc.PlaceSystem, Text: text}
}

// agentDocFiles is the fixture diff one file wide, the review and audit
// captures both read.
func agentDocFiles() []forge.FileDiff {
	return []forge.FileDiff{{
		Path: "internal/foo/bar.go",
		Text: "diff --git a/internal/foo/bar.go b/internal/foo/bar.go\n" +
			"--- a/internal/foo/bar.go\n+++ b/internal/foo/bar.go\n" +
			"@@ -1,3 +1,4 @@\n package foo\n \n-func Old() int { return 0 }\n+func New() int { return 1 }\n",
		Added: 1, Removed: 1,
	}}
}

// agentDocCardBrief is the fixture task's card brief: an outside account's
// issue, its title and its why line.
var agentDocCardBrief = factoryd.CardBrief{Text: brief.Text{Title: "Fix the counter so it counts the skipped rows too.",
	Why: "The nightly report undercounts the rows it skipped."}}

// agentDocObjective is the fixture task's brief as the brief builder
// writes it.
func agentDocObjective() harness.TaskBrief {
	return worker.InboundBrief(harness.TaskBrief{
		Objective:      agentDocCardBrief.AgentText(),
		Repository:     "owner/name",
		SHA:            "fixture-sha",
		Author:         "fixture-author",
		AuthorStanding: harness.StandingOutside,
	})
}

// agentDocCheckin drives the real runCheckin loop at the session moment:
// the first call's statement, persona and tools are the loop's own
// assembly, and the fixture answer closes it after one call.
func agentDocCheckin(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	alias := v.Document.FactoryModel(agentDocClasses, policy.PurposeCheckin)
	if alias == "" {
		return nil, fmt.Errorf("agentdoc: the policy names no %s model for class %v", policy.PurposeCheckin, agentDocClasses)
	}
	ask := &gateresults.CheckInAsk{
		Moment:        sessionfacts.CheckInSession,
		ParentSession: "s-fixture-01",
		Trip:          &sessionfacts.TripReport{Detector: sessionfacts.TripNoWrite, Detail: "agent events for 5m0s without a file write or edit"},
		Messages:      []string{"Wrap the change up; the session's budget is thin."},
	}
	parent := []byte("2026-10-31T12:00:00Z agent message: the fix is half done\n")
	const callsLeft, eurLeft, handoverCap = 3, 1.0, 800
	timeCap := callsLeft * policy.CheckinCallTime
	system, err := prompts.Build(factoryd.CheckinPromptStep(ask.Moment), nil)
	if err != nil {
		return nil, err
	}
	spans := []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the statement", Symbol: "factoryd.CheckinStatement", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.CheckinStatement(ask, parent, callsLeft, eurLeft, handoverCap)},
		{Name: "the answer deadline", Symbol: "factoryd.CheckinDueLine", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.CheckinDueLine(factoryd.CheckinAnswerDue(timeCap, 0))},
		{Name: "the parent session's tail", Symbol: "capture.agentDocCheckin", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true,
			Text: string(parent)},
	}
	for _, tool := range factoryd.CheckinTools {
		raw, err := json.Marshal(tool)
		if err != nil {
			return nil, err
		}
		spans = append(spans, agentdoc.Span{Name: "tool " + tool.Name, Symbol: "factoryd.CheckinTools", Kind: agentdoc.KindBuilder,
			Place: agentdoc.PlaceTools, Text: string(raw)})
	}
	answerTool, err := json.Marshal(factoryd.MomentAnswerTool(ask))
	if err != nil {
		return nil, err
	}
	spans = append(spans, agentdoc.Span{Name: "tool " + factoryd.CheckinAnswerTool, Symbol: "factoryd.MomentAnswerTool", Kind: agentdoc.KindBuilder,
		Place: agentdoc.PlaceTools, Text: string(answerTool)})
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, nil, 1)
	if err != nil {
		return nil, err
	}
	r.RunCheckin(ctx, agentDocTask, alias, ask, parent,
		&factoryd.CheckinGateway{URL: gwURL, Token: "agentdoc", HTTP: hc}, agentDocPodTools{}, callsLeft, eurLeft, handoverCap, timeCap)
	return spans, nil
}

// agentDocPodTools answers nothing: the capture's answer parses, so the
// loop never runs a tool. A call here means the fixture answer rotted.
type agentDocPodTools struct{}

func (agentDocPodTools) Tool(context.Context, string, map[string]any) (string, bool, error) {
	return "the capture runs no tools", false, nil
}

// agentDocReview drives the model review's call on a one-part diff.
func agentDocReview(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, alias, err := agentDocModel(gwURL, v, policy.PurposeReview, hc)
	if err != nil {
		return nil, err
	}
	gates := gateresults.GateResults{
		Policy:       gateresults.PolicyGate{Class: "small", Outcome: "auto", Paths: []string{"internal/foo/bar.go"}, Changed: 1, Lines: 2, MergeRule: "auto"},
		Reproduction: gateresults.ReproResult{Ran: true, Command: "go test ./internal/foo/ -run TestCounter", Exit: 0, BaseExit: 1, Output: "ok"},
		ChecksPassed: true,
	}
	files := agentDocFiles()
	diff := factoryd.JoinFiles(factoryd.DiffParts(files, factoryd.ReviewDiffMax)[0])
	in := factoryd.ReviewInput{
		Brief: agentDocObjective(),
		PR:    4711, Commit: "fixture-head-sha",
		Diff:        diff,
		Concurrency: factoryd.ConcurrencyBlock(factoryd.ConcurrencySites(files)),
		Gates:       factoryd.ReviewGates{Policy: factoryd.ReviewPolicyOf(gates.Policy), Reproduction: factoryd.ReviewRepro(gates.Reproduction)},
	}
	system, err := prompts.Build("model-review", factoryd.ReviewFacts{Gates: gates, Input: in})
	if err != nil {
		return nil, err
	}
	if _, _, err := m.Chat(ctx, agentDocTask, alias, v.Document.Limits.SupervisorTimeout, system, in); err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the review prompt", Symbol: "factoryd.reviewCallPrompt", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem,
			Text: system.Facts()},
		{Name: "the review's facts", Symbol: "factoryd.ReviewInput", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(in)},
		{Name: "the task brief", Symbol: "factoryd.InboundBrief", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(in.Brief)},
		{Name: "the diff", Symbol: "factoryd.JoinFiles", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocJSON(diff)},
		{Name: "the concurrency summary", Symbol: "factoryd.ConcurrencyBlock", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: agentDocJSON(factoryd.ConcurrencyBlock(factoryd.ConcurrencySites(files)))},
		{Name: "the gates' results", Symbol: "factoryd.ReviewGates", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(in.Gates)},
	})
}

// agentDocAudit drives the security audit's call on the same one-part
// diff.
func agentDocAudit(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, alias, err := agentDocModel(gwURL, v, policy.PurposeAudit, hc)
	if err != nil {
		return nil, err
	}
	files := agentDocFiles()
	diff := factoryd.JoinFiles(factoryd.DiffParts(files, factoryd.ReviewDiffMax)[0])
	in := factoryd.AuditInput{
		Repository: "owner/name", PR: 4711, Commit: "fixture-head-sha", Diff: diff,
		Concurrency: factoryd.ConcurrencyBlock(factoryd.ConcurrencySites(files)),
	}
	system, err := prompts.Build("security-audit", factoryd.AuditFacts{})
	if err != nil {
		return nil, err
	}
	if _, _, err := m.Chat(ctx, agentDocTask, alias, v.Document.Limits.SupervisorTimeout, system, in); err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the audit's facts", Symbol: "factoryd.AuditInput", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(in)},
		{Name: "the diff", Symbol: "factoryd.JoinFiles", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocJSON(diff)},
		{Name: "the concurrency summary", Symbol: "factoryd.ConcurrencyBlock", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: agentDocJSON(factoryd.ConcurrencyBlock(factoryd.ConcurrencySites(files)))},
	})
}

// agentDocGateSupervisor drives the gate supervisor's call on a scrubbed
// fixture bundle.
func agentDocGateSupervisor(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, alias, err := agentDocModel(gwURL, v, policy.PurposeGateSupervisor, hc)
	if err != nil {
		return nil, err
	}
	bundle := factoryd.GateBundle{
		Activity: stepnames.ActivityWaitChecks, Attempt: 1, Bound: "10m", Elapsed: "12m",
		Objective: "Fix the counter so it counts the skipped rows too.",
		Input:     `{"checks": ["build", "vet", "race"]}`,
		Timeline:  json.RawMessage(`[{"step": "session", "summary": "the fix landed"}, {"step": "check", "summary": "waiting on CI"}]`),
		LastError: "fixture last error",
		State:     map[string]any{"check runs": []string{"build: running"}},
		Cost:      &sessionfacts.CostState{BudgetEUR: 3, SpentEUR: 0.41, RemainingEUR: 2.59, Calls: 12, PromptTokens: 90000, OutputTokens: 4000, State: "in-review"},
		Allowed:   []sessionfacts.SupervisorAction{sessionfacts.ActionWait, gateresults.ActionCancel, sessionfacts.ActionEscalate},
		Answers:   factoryd.GateAnswerChoices(stepnames.ActivityWaitChecks),
	}
	user := factoryd.Scrubbed(bundle, redact.New())
	system, err := prompts.Build("gate-supervisor", nil)
	if err != nil {
		return nil, err
	}
	if _, _, err := m.Chat(ctx, agentDocTask, alias, v.Document.Limits.SupervisorTimeout, system, user); err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the diagnosis bundle", Symbol: "factoryd.Scrubbed", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(user)},
	})
}

// agentDocJudgement drives the judgement call (judgementCall) on a
// judgement criterion and the artifact its proof wrote, through callAll
// as the gate makes it.
func agentDocJudgement(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, alias, err := agentDocModel(gwURL, v, policy.PurposeReview, hc)
	if err != nil {
		return nil, err
	}
	c := plans.PlanCriterion{ID: "reads_calm", Kind: plans.CriterionJudgement, Claim: "The sizes page reads calm", Inputs: "the sizes page with three sizes",
		Prompt: "Does the page read calm? Answer met or unmet."}
	a := factoryd.GateArtifact{Criterion: c.ID, Name: "reads_calm.html", Head: "fixture-head-sha", Test: "TestReadsCalm",
		Content: "<main><h1>Sizes</h1><p>S, M and L</p></main>"}
	call, err := factoryd.JudgementCall(c, a)
	if err != nil {
		return nil, err
	}
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, m, 1)
	if err != nil {
		return nil, err
	}
	results, err := r.CallAll(ctx, agentDocTask, alias, v.Document.Limits.SupervisorTimeout, time.Time{}, []factoryd.ReviewCall{call})
	if err != nil {
		return nil, err
	}
	if err := results[0].Err; err != nil {
		return nil, err
	}
	return agentDocWithAnswer(call.Prompt, []agentdoc.Span{
		agentDocStanding(call.Prompt),
		{Name: "the criterion's prompt", Symbol: "factoryd.PlanCriterion.Prompt", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, PerCard: true, Text: c.Prompt},
		{Name: "the artifact", Symbol: "factoryd.GateArtifact", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: marshalled(call.Input())},
	})
}

// agentDocDelta drives the delta round's planning call.
func agentDocDelta(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, alias, err := agentDocModel(gwURL, v, policy.PurposeReview, hc)
	if err != nil {
		return nil, err
	}
	p := factoryd.SamplePlan()
	in := factoryd.DeltaInput{
		Spec: p.Spec, Summary: p.Summary,
		Criteria: []factoryd.DeltaCriterion{{PlanCriterion: p.Criteria[0], Evidence: "the diff shows no test of the skipped row"}},
		Cards:    p.Cards,
	}
	system, err := prompts.Build("delta-planner", factoryd.DeltaFacts{Pins: factoryd.ProjectPins(v, "owner/name")})
	if err != nil {
		return nil, err
	}
	if _, _, err := m.Chat(ctx, agentDocTask, alias, v.Document.Limits.SupervisorTimeout, system, in); err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the delta call's facts", Symbol: "factoryd.DeltaInput", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(in)},
		{Name: "the spec", Symbol: "factoryd.Spec", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: marshalled(p.Spec)},
	})
}

// agentDocHoldout drives the hold-out round's proposer.
func agentDocHoldout(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, alias, err := agentDocModel(gwURL, v, policy.PurposeReview, hc)
	if err != nil {
		return nil, err
	}
	p, reverts := factoryd.SamplePlan(), []string{"a past fixture failure"}
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, m, 1)
	if err != nil {
		return nil, err
	}
	if _, err := r.ProposeHoldouts(ctx, agentDocCard(), 1, p, nil, alias, reverts); err != nil {
		return nil, err
	}
	focus := []string{}
	for _, c := range p.Criteria {
		focus = append(focus, c.ID)
	}
	input := struct {
		Spec         *plans.Spec           `json:"spec"`
		Criteria     []plans.PlanCriterion `json:"criteria"`
		ProposeFor   []string              `json:"propose_for"`
		Standing     []struct{}            `json:"standing_extra_promises"`
		PastFailures []string              `json:"past_failures"`
	}{Spec: p.Spec, Criteria: p.Criteria, ProposeFor: focus, Standing: []struct{}{}, PastFailures: reverts}
	system, err := prompts.Build("holdout-proposer", factoryd.HoldoutSystem)
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the proposer prompt", Symbol: "factoryd.HoldoutSystem", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: factoryd.HoldoutSystem},
		{Name: "the hold-out call's facts", Symbol: "factoryd.(*proofs).ProposeHoldouts", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(input)},
		{Name: "the spec", Symbol: "factoryd.Spec", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: marshalled(p.Spec)},
	})
}

// agentDocProofJudgment drives the judgment of the fixture plan's stored
// proof, which failed at main as a proof must.
func agentDocProofJudgment(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, alias, err := agentDocModel(gwURL, v, policy.PurposeReview, hc)
	if err != nil {
		return nil, err
	}
	p := factoryd.SamplePlan()
	c := p.Criteria[0]
	rows := []gateresults.PlanProof{{Idx: 1, Round: 1, ID: c.ID, Origin: gateresults.ProofOriginCriterion, Criterion: c.ID, Claim: c.Claim, Inputs: c.Inputs, Expected: c.Expected,
		State: gateresults.ProofStored, Path: "proofs/c1/c1_test.go", Suite: "./proofs/c1", Name: "TestC1", Code: "package c1",
		Result: gateresults.ProofFailed, Output: "want 1, got 0"}, {Idx: 2, Round: 1, ID: "h1", Origin: gateresults.ProofOriginHoldout, Claim: "the log names each skipped row",
		State: gateresults.ProofStored, Path: "proofs/h1/h1_test.go", Suite: "./proofs/h1", Name: "TestH1", Code: "package h1",
		Result: gateresults.ProofMissing, Output: "undefined: keys.Log"}}
	p.Stage = "counter"
	p.Stages = []plans.Stage{{ID: "counter", Title: "Count the skipped rows", Summary: "The counter counts every row the query returns, skipped ones included."},
		{ID: "skip-log", Title: "Log the skipped rows", Summary: "The import writes one log line per skipped row.", After: []string{"counter"}}}
	p.Cards[0].Stage, p.Criteria[0].Stage = "counter", "counter"
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, m, 1)
	if err != nil {
		return nil, err
	}
	if _, err := r.AskJudgment(ctx, agentDocCard(), p, rows, alias); err != nil {
		return nil, err
	}
	system, err := prompts.Build("proof-judgment", "")
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the judgment's facts", Symbol: "factoryd.JudgmentInput", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(factoryd.JudgmentInput(p, rows))},
	})
}

// agentDocAnswerTag is the marker tag this capture scripts, so the page
// regenerates byte for byte.
const agentDocAnswerTag = "answerdoc1"

// agentDocAnswer drives the answer screening on a late answer of the
// issue's author, with the markers the capture scripts.
func agentDocAnswer(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, _, err := agentDocModel(gwURL, v, policy.PurposeAnswerScreener, hc)
	if err != nil {
		return nil, err
	}
	const answer = "The counter skips rows when the batch is empty, and the log shows count=0 for batch 7."
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, m, 1)
	if err != nil {
		return nil, err
	}
	restoreTag := worker.RandomTag
	worker.RandomTag = func() string { return agentDocAnswerTag }
	_, err = r.ScreenAnswer(ctx, agentDocTask, answer, "", 0, 0)
	worker.RandomTag = restoreTag
	if err != nil {
		return nil, err
	}
	text := sanitize.Inbound(answer)
	open, closing := "===ANSWER-"+agentDocAnswerTag, "ANSWER-"+agentDocAnswerTag+"==="
	system, err := prompts.Build("answer-screener", factoryd.ScreenMarkers{Open: open, Closing: closing})
	if err != nil {
		return nil, err
	}
	in := factoryd.AnswerInput{Repository: agentDocCard().Repository, Answer: open + "\n" + text + "\n" + closing}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the screening prompt", Symbol: "factoryd.answerSystem", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: system.Facts()},
		{Name: "the screening call's facts", Symbol: "factoryd.AnswerInput", Kind: agentdoc.KindBuilder, PerCard: true,
			Place: agentdoc.PlaceUser, Text: marshalled(map[string]any{"state": in})},
		{Name: "the answer between markers", Symbol: "sanitize.Inbound", Kind: agentdoc.KindBuilder, PerCard: true,
			Place: agentdoc.PlaceUser, Text: agentDocJSON(in.Answer)},
	})
}

// agentDocTrack drives the track step of the fixture card on its chat
// model: the capture's policy names no label model.
func agentDocTrack(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, _, err := agentDocModel(gwURL, v, policy.PurposeTrack, hc)
	if err != nil {
		return nil, err
	}
	card := agentDocCard()
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, m, 1)
	if err != nil {
		return nil, err
	}
	if _, err := r.TrackDecision(ctx, card, nil); err != nil {
		return nil, err
	}
	lines := v.Document.Tracks.Direct.LineBound
	p, err := prompts.Build("track", lines)
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(p, []agentdoc.Span{
		agentDocStanding(p),
		{Name: "the direct track's line bound", Symbol: "factoryd.trackFacts", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: p.Facts()},
		{Name: "the card's issue", Symbol: "factoryd.IssueInput", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(map[string]any{"state": factoryd.IssueInput{Repository: card.Repository, Issue: card.Objective}})},
	})
}

// agentDocThinIssue drives the thin-issue check of the fixture card on its
// chat model: the capture's policy names no label model.
func agentDocThinIssue(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, _, err := agentDocModel(gwURL, v, policy.PurposeThinIssue, hc)
	if err != nil {
		return nil, err
	}
	card := agentDocCard()
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, m, 1)
	if err != nil {
		return nil, err
	}
	if _, err := r.ThinIssueStep(ctx, card); err != nil {
		return nil, err
	}
	p, err := prompts.Build("thin-issue", "")
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(p, []agentdoc.Span{
		agentDocStanding(p),
		{Name: "the card's issue", Symbol: "factoryd.IssueInput", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(map[string]any{"state": factoryd.IssueInput{Repository: card.Repository, Issue: card.Objective}})},
	})
}

// agentDocIntentCheck drives the intent check of a fixture plan revision
// on its chat model: the capture's policy names no label model.
func agentDocIntentCheck(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, _, err := agentDocModel(gwURL, v, policy.PurposeIntentCheck, hc)
	if err != nil {
		return nil, err
	}
	card := agentDocCard()
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, m, 1)
	if err != nil {
		return nil, err
	}
	in := factoryd.IntentInput{Intent: []string{card.Objective},
		SpecNow: factoryd.IntentSpec{Outcome: "The counter counts every row the import reads, the skipped ones too.",
			Stages: []factoryd.IntentStage{{ID: "import", Title: "The import"}}},
		Change: []factoryd.IntentChange{
			{What: "the outcome changed", Before: "The counter counts the rows the import keeps.", After: "The counter counts every row the import reads, the skipped ones too."},
			{What: "skipped_counted added", After: "An import of 5 rows with 3 skipped counts 5."}}}
	if _, err := r.IntentLabel(ctx, card, in); err != nil {
		return nil, err
	}
	p, err := prompts.Build("intent-check", "")
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(p, []agentdoc.Span{
		agentDocStanding(p),
		{Name: "the human's words, the spec now and the change", Symbol: "factoryd.IntentInput", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(map[string]any{"state": in})},
	})
}

// agentDocTextFact drives the text fact id on a human's message in the fixture
// project's chat, on its chat model: the capture's policy names no label model.
func agentDocTextFact(ctx context.Context, gwURL string, v policy.Version, hc *http.Client, id string) ([]agentdoc.Span, error) {
	m, _, err := agentDocModel(gwURL, v, id, hc)
	if err != nil {
		return nil, err
	}
	card := agentDocCard()
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, m, 1)
	if err != nil {
		return nil, err
	}
	const text = "Can you file a card for the export?"
	if _, err := r.TextFact(ctx, card.ID, id, text); err != nil {
		return nil, err
	}
	p, err := prompts.Build(id, "")
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(p, []agentdoc.Span{
		agentDocStanding(p),
		{Name: "the human's text", Symbol: "factoryd.(*gates).TextFact", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: marshalled(map[string]any{"state": struct {
				Text string `json:"text"`
			}{text}})},
	})
}

func agentDocCard() kernel.Task {
	return kernel.Task{ID: agentDocTask, Objective: "Fix the counter so it counts the skipped rows too.",
		Repository: "owner/name", IssueNumber: 42, Author: "fixture-author", RequiredCapabilities: agentDocClasses}
}

func agentDocLife() carddigest.CardDigest {
	at := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	return carddigest.CardDigest{Head: carddigest.DigestHead{Issue: 42, BudgetEUR: 3, SpentEUR: 0.41, Status: "in-review", Gate: gateresults.GateApproval},
		Steps: []carddigest.DigestStep{
			{N: 1, At: at, Kind: "filed", Actor: "fixture-author", Outcome: "direct card", Count: 1},
			{N: 2, At: at.Add(5 * time.Minute), Kind: "session", Actor: "1 small", Outcome: "pushed a1b2c3d", Count: 1},
			{N: 3, At: at.Add(30 * time.Minute), Kind: "review", Outcome: "changes_requested", Count: 1},
		}}
}

// agentDocEditStore serves the card editor's reads from one fixture case.
type agentDocEditStore struct {
	digest.EditStore
	steps []cases.CaseStep
	ask   cases.CaseAsk
}

func (s agentDocEditStore) CaseSteps(context.Context, int64) ([]cases.CaseStep, error) {
	return s.steps, nil
}

func (s agentDocEditStore) CaseAskOf(context.Context, cases.Case) (cases.CaseAsk, error) {
	return s.ask, nil
}

// agentDocCardEditor drives the card editor on a check-in's stop that a
// rung handed up.
func agentDocCardEditor(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, _, err := agentDocModel(gwURL, v, policy.PurposeBrief, hc)
	if err != nil {
		return nil, err
	}
	c := cases.Case{ID: 3, TaskID: agentDocTask, Repository: "owner/name", Kind: casekinds.CaseCheckinHuman, Status: cases.CaseAtHuman,
		Problem: factoryd.CaseFaces[casekinds.CaseCheckinHuman].Ask(cases.Facts{}),
		Facts:   map[string]any{"reason": "check-in: goal conflict: the change edits the importer, not the counter the card names"}}
	store := agentDocEditStore{steps: []cases.CaseStep{
		{Rung: 2, Actor: "factory agent", Found: "the session edited the importer, and the counter still skips rows", Decision: cases.ActContinue,
			Grounds: "the counter is the card's work", Outcome: cases.StepHandedUp}}}
	w := &digest.CardEditor{Store: store, Model: m, Current: func() policy.Version { return v },
		CardDigest: func(context.Context, string) (carddigest.CardDigest, error) { return agentDocLife(), nil }}
	t := agentDocCard()
	ask := cases.CaseAsk{Detail: map[string]any{"preselected": map[string]any{"action": cases.ActReplan}, "recommended_by": "factory agent",
		"recommendation": "The counter is the card's work, and the importer change belongs to no card."}}
	store.ask = ask
	w.Store = store
	facts, err := w.EditFacts(ctx, c, t, factoryd.CaseFace(c, t, ask))
	if err != nil {
		return nil, err
	}
	// the capture's answer may be no edit; the call is what the map records
	if _, err := w.Ask(ctx, c, t, kernel.Task{ID: t.ID}); err != nil {
		var noEdit *digest.NoEditError
		if !errors.As(err, &noEdit) {
			return nil, err
		}
	}
	system, err := prompts.Build("card-editor", digest.CardEditFacts{})
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the case's facts", Symbol: "digest.(*CardEditor).EditFacts", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: string(facts)},
	})
}

// agentDocFinding is the fixture case's one finding on the head.
const agentDocFinding = "3f2a1c9b0e44"

// agentDocRungAnswer is the case check-in capture's scripted answer: rung
// 1 hands the fixture case up with its recommendation, an answer the
// case's facts parse, so the conversation ends on its first call.
const agentDocRungAnswer = `{"decision":"hand_up","reason_kind":"gate_stop","note":"",` +
	`"recommendation":{"action":"successor","grounds":"the counter still skips the row the finding names"}}`

// agentDocCaseCheckin drives rung 1's conversation on a fixture case, a
// review that stopped the card on one finding, through rung1Converse, the
// assembly rungConversation runs once it has read the card.
func agentDocCaseCheckin(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	alias := v.Document.FactoryModel(agentDocClasses, policy.PurposeCheckin)
	if alias == "" {
		return nil, fmt.Errorf("agentdoc: the policy names no %s model for class %v", policy.PurposeCheckin, agentDocClasses)
	}
	c := cases.Case{ID: 4, TaskID: agentDocTask, Repository: "owner/name", Kind: casekinds.CaseGateStop, Status: cases.CaseOpen,
		Facts: map[string]any{"gate": "review", cases.FactReviewRefused: true}}
	c.Problem = factoryd.CaseFaces[casekinds.CaseGateStop].Ask(cases.Facts{Case: c})
	f := cases.CaseFacts{Kind: casekinds.CaseGateStop, Gate: "review", Attempts: 1, SessionCap: 3, AgentTimeCapS: 3600,
		BudgetEUR: 5, SpentEUR: 1, LeftEUR: 4, FloorEUR: 0.3, CeilingEUR: 7, MonthLeftEUR: 40, PROpen: true, Head: "c1", Checks: "green",
		Findings: []string{agentDocFinding}, ReviewFindings: []string{agentDocFinding},
		FindingTexts: map[string]string{agentDocFinding: "New returns 1 where the counter needs the skipped rows counted"},
		CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4},
		PoolLeft:     policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}}
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, nil, 1)
	if err != nil {
		return nil, err
	}
	digest := cardfaces.DigestText(r.Scrub, agentDocLife(), nil)
	out := r.Rung1Converse(ctx, &factoryd.CheckinGateway{URL: gwURL, Token: "agentdoc", HTTP: hc}, agentDocTask, agentDocCard(), c, f, digest, nil, agentDocPodTools{})
	if out.Answer == nil {
		return nil, fmt.Errorf("agentdoc: the fixture answer did not end rung 1's conversation: %s", out.Found)
	}
	system, err := prompts.Build("case-checkin", nil)
	if err != nil {
		return nil, err
	}
	spans := []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the statement", Symbol: "factoryd.(*ladder).RungStatement", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: r.RungStatement(c, f, digest, nil, 1)},
		{Name: "the card's life", Symbol: "factoryd.CardDigest.Render", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocLife().Render()},
		{Name: "the calls left and the answer's due time", Symbol: "factoryd.DueOwnLine", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.DueOwnLine(v.Document.Limits.CheckinCallCap(), factoryd.CheckinAnswerDue(v.Document.Limits.CheckinTimeCap(), 0))},
	}
	for _, tool := range factoryd.CaseEvidence() {
		raw, err := json.Marshal(tool)
		if err != nil {
			return nil, err
		}
		spans = append(spans, agentdoc.Span{Name: "tool " + tool.Name, Symbol: "factoryd.CaseEvidence", Kind: agentdoc.KindBuilder,
			Place: agentdoc.PlaceTools, Text: string(raw)})
	}
	answerTool, err := json.Marshal(factoryd.RungAnswerTool(f, 1))
	if err != nil {
		return nil, err
	}
	return append(spans, agentdoc.Span{Name: "tool " + factoryd.CheckinAnswerTool, Symbol: "factoryd.RungAnswerTool", Kind: agentdoc.KindBuilder,
		Place: agentdoc.PlaceTools, Text: string(answerTool)}), nil
}

// agentDocArchitectPlan is the plan of the architect's fixture card and
// of its audit: a plan that moves the board's reader out of the engine and
// switches the engine's importers off.
var agentDocArchitectPlan = factoryd.ArchitectPlan{Title: "Board reader out of the engine",
	Outcome: "The board reads the import runs through a part of its own, internal/board, and the console calls that part. " +
		"The engine keeps the store and no reader of its own. The nightly import and the board show the same rows as before, and the skipped rows get a count. " +
		"The plan ends when the console imports the engine nowhere for the board.",
	RulesOff: []string{"structure/engine-importers"}, Reason: "The console imports the engine for the board until the reader leaves it."}

// agentDocArchitectCase is the architect's fixture case: a refusal of the
// rule that guards the engine's importers, a card of a plan whose brief
// runs 120 words, a pull request of six files in two directories, a log
// of three records and the statistics of both directories.
var agentDocArchitectCase = factoryd.ArchitectMaterial{
	Rule: "structure/engine-importers",
	Refusals: []string{"structure/engine-importers: only the groups engine_imports and parts_on_top of architecture/layers.json import the engine (decision 0001). " +
		"Import the part that holds the name, or move the name down to it.\n  internal/console imports internal/factoryd"},
	Title: "Count the skipped rows on the board",
	Brief: "The nightly import skips every row that has no date, and nobody sees how many it skipped. " +
		"The board shows the rows the import read, so a human believes the import is complete when it is not. " +
		"Count the skipped rows in the importer and store the count with the import's run. " +
		"Show the count on the board beside the rows read, as a number. " +
		"The board's reader lives in the console and reads the runs through the engine's store today, so the count travels the same way. " +
		"A test imports a file with three rows without a date and finds the count 3 on the board, and a second test finds no count when every row has its date.",
	Plan: &agentDocArchitectPlan,
	Files: []factoryd.ArchitectFile{{Path: "internal/console/board.go", Added: 42, Deleted: 6}, {Path: "internal/console/board_test.go", Added: 58},
		{Path: "internal/console/templates/board.html", Added: 9, Deleted: 2}, {Path: "internal/factoryd/store_import.go", Added: 31, Deleted: 4},
		{Path: "internal/factoryd/import.go", Added: 18, Deleted: 3}, {Path: "internal/factoryd/import_test.go", Added: 47}},
	RuleCards: 4,
	Decisions: []string{"0001 The layers of the code and the direction of imports", "0002 The store does not grow", "0003 A new test file tests exported names"},
	Stats: []string{"internal/console: 214 changes in 61 commits in 28 days\nalerts and reverts 2 (rank 3)\ncost median 1.90 EUR per card (rank 4), project 1.40\nfailed checks 9 (rank 2)",
		"internal/factoryd: 655 changes in 140 commits in 28 days\nalerts and reverts 4 (rank 1)\ncost median 2.40 EUR per card (rank 1), project 1.40\nfailed checks 14 (rank 1)"},
}

// agentDocArchitect drives the architect's conversation on the fixture
// case through ArchitectConverse, which the case's step runs once it has
// read the material.
func agentDocArchitect(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, nil, 1)
	if err != nil {
		return nil, err
	}
	chat := &factoryd.CheckinGateway{URL: gwURL, Token: "agentdoc", HTTP: hc, Purpose: policy.PurposeArchitect}
	out := r.ArchitectConverse(ctx, chat, agentDocCard(), agentDocArchitectCase, agentDocPodTools{})
	if out.Answer == nil {
		return nil, fmt.Errorf("agentdoc: the fixture answer did not end the architect's conversation: %s", out.Found)
	}
	system, err := prompts.Build("architect", nil)
	if err != nil {
		return nil, err
	}
	spans := []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the case's material", Symbol: "factoryd.ArchitectStatement", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.ArchitectStatement(agentDocArchitectCase)},
		{Name: "the calls left and the answer's due time", Symbol: "factoryd.DueOwnLine", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.DueOwnLine(v.Document.Limits.CheckinCallCap(), factoryd.CheckinAnswerDue(v.Document.Limits.CheckinTimeCap(), 0))},
	}
	for _, tool := range factoryd.ArchitectTools() {
		raw, err := json.Marshal(tool)
		if err != nil {
			return nil, err
		}
		spans = append(spans, agentdoc.Span{Name: "tool " + tool.Name, Symbol: "factoryd.ArchitectTools", Kind: agentdoc.KindBuilder,
			Place: agentdoc.PlaceTools, Text: string(raw)})
	}
	return spans, nil
}

// agentDocAuditCase is the audit's fixture material: the plan of three
// merged cards with their files, the rule file on main and a log of three
// records.
var agentDocAuditCase = factoryd.ArchitectAuditMaterial{
	Plan: agentDocArchitectPlan,
	Cards: []factoryd.ArchitectAuditCard{
		{Title: "Move the board reader into internal/board", State: "done", Files: []factoryd.ArchitectFile{{Path: "internal/board/reader.go", Added: 118},
			{Path: "internal/board/reader_test.go", Added: 96}, {Path: "internal/factoryd/store_import.go", Added: 3, Deleted: 41}}},
		{Title: "Let the console read the board through internal/board", State: "done", Files: []factoryd.ArchitectFile{{Path: "internal/console/board.go", Added: 12, Deleted: 19},
			{Path: "internal/console/board_test.go", Added: 22, Deleted: 8}}},
		{Title: "Count the skipped rows on the board", State: "done", Files: []factoryd.ArchitectFile{{Path: "internal/board/reader.go", Added: 24, Deleted: 2},
			{Path: "internal/console/templates/board.html", Added: 9, Deleted: 2}, {Path: "internal/board/reader_test.go", Added: 47}}},
	},
	RuleFile: `{
  "groups": {
    "kernel": ["internal/kernel", "internal/ask"],
    "ask": ["internal/ask"],
    "clients": ["internal/objects", "internal/kube", "internal/forge", "internal/registry"],
    "parts": [
      "internal/upkeep", "internal/roll", "internal/messenger", "internal/intake", "internal/projects",
      "internal/chain", "internal/agentdoc", "internal/metrics", "internal/freeze"
    ],
    "engine": ["internal/factoryd"],
    "engine_imports": [
      "cmd/factoryd",
      "internal/console",
      {"package": "internal/facefixtures", "why": "builds the card faces' fixtures from the engine and the parts on top of it"}
    ],
    "words": ["internal/words"],
    "taskflow": ["internal/taskflow"],
    "parts_on_top": [
      "internal/freeze", "internal/agentdoc/capture", "internal/upkeep", "internal/projects", "internal/messenger", "internal/digest",
      "internal/monitor", "internal/intake", "internal/chain", "internal/roll"
    ]
  },
  "rules": {
    "structure/kernel-imports": {
      "record": 1, "from": ["kernel"], "not": ["clients", "parts", "engine"],
      "says": "the kernel imports no client, no part and not the engine",
      "action": "Move the code that needs the import to the part that uses it."
    },
    "structure/kernel-below-ask": {
      "record": 1, "from": ["kernel"], "except": ["ask"], "not": ["ask"],
      "says": "the kernel sits below ask",
      "action": "Move the code that needs ask into internal/ask."
    },
    "structure/client-imports": {
      "record": 1, "from": ["clients"], "not": ["parts", "engine"],
      "says": "a client imports no part and not the engine",
      "action": "Move the code that needs the import to the part that uses the client."
    },
    "structure/engine-imports-part": {
      "record": 1, "from": ["engine"], "not": ["parts_on_top"],
      "says": "the engine imports no part that left it",
      "action": "Hand the engine a function that the program's start fills, or move the name down into the engine."
    },
    "structure/engine-importers": {
      "record": 1, "except": ["engine", "engine_imports", "parts_on_top"], "not": ["engine"],
      "says": "only the groups engine_imports and parts_on_top of architecture/layers.json import the engine",
      "action": "Import the part that holds the name, or move the name down to it."
    },
    "structure/words-imports": {
      "record": 1, "from": ["words"], "not": ["engine", "parts", "parts_on_top"],
      "says": "a package under internal/words imports no part and not the engine",
      "action": "Move the code that needs the import up to the part that uses it."
    },
    "structure/taskflow-imports": {
      "record": 1, "from": ["taskflow"], "not": ["engine", "parts", "parts_on_top"],
      "says": "the state machine imports no part and not the engine",
      "action": "Move the code that needs the import up to the part that uses it, or the name it needs down into a package both import."
    },
    "structure/taskflow-importers": {
      "record": 1, "from": ["engine"], "not": ["taskflow"],
      "says": "nothing under the engine imports the state machine",
      "action": "Move the name it needs down into a package both import, or the code that needs it up to the part that uses it."
    },
    "structure/method-count": {"record": 2},
    "structure/pg-name": {"record": 2},
    "structure/internal-test-files": {"record": 3},
    "structure/decision-numbers": {"record": 4}
  },
  "counted": ["Runner", "PGStore"],
  "off": {
    "structure/engine-importers": [
      "t-5c1e09a2b7d4"
    ]
  }
}
`,
	Decisions: []string{"0001 The layers of the code and the direction of imports", "0002 The store does not grow", "0003 A new test file tests exported names",
		"0004 The structure rules are the architecture, and a plan that changes the architecture changes the rules"},
}

// agentDocArchitectAudit drives the architect's audit on the fixture
// material through ArchitectAuditConverse, which the audit card's case
// runs before its first session.
func agentDocArchitectAudit(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, nil, 1)
	if err != nil {
		return nil, err
	}
	chat := &factoryd.CheckinGateway{URL: gwURL, Token: "agentdoc", HTTP: hc, Purpose: policy.PurposeArchitect}
	out := r.ArchitectAuditConverse(ctx, chat, agentDocCard(), agentDocAuditCase, agentDocPodTools{})
	if out.Answer == nil {
		return nil, fmt.Errorf("agentdoc: the fixture answer did not end the architect's audit: %s", out.Found)
	}
	system, err := prompts.Build("architect-audit", nil)
	if err != nil {
		return nil, err
	}
	spans := []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the plan's material", Symbol: "factoryd.ArchitectAuditStatement", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.ArchitectAuditStatement(agentDocAuditCase)},
		{Name: "the calls left and the answer's due time", Symbol: "factoryd.DueOwnLine", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.DueOwnLine(v.Document.Limits.CheckinCallCap(), factoryd.CheckinAnswerDue(v.Document.Limits.CheckinTimeCap(), 0))},
	}
	for _, tool := range factoryd.ArchitectAuditTools() {
		raw, err := json.Marshal(tool)
		if err != nil {
			return nil, err
		}
		spans = append(spans, agentdoc.Span{Name: "tool " + tool.Name, Symbol: "factoryd.ArchitectAuditTools", Kind: agentdoc.KindBuilder,
			Place: agentdoc.PlaceTools, Text: string(raw)})
	}
	return spans, nil
}

// agentDocNameStore serves the namer the names of the project's other open
// plans and takes the name it records.
type agentDocNameStore struct {
	factoryd.NameStore
	taken []string
}

func (s agentDocNameStore) OpenPlanNames(context.Context, string, string) ([]string, error) {
	return s.taken, nil
}

func (agentDocNameStore) SetPlanName(context.Context, string, string) error { return nil }

// agentDocNamer drives the plan namer on the fixture plan as its first
// revision files, beside one other open plan of the project.
func agentDocNamer(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, _, err := agentDocModel(gwURL, v, policy.PurposeTitle, hc)
	if err != nil {
		return nil, err
	}
	p, title, taken := factoryd.SamplePlan(), "Count the skipped rows", []string{"Nightly report"}
	n := &factoryd.Namer{Store: agentDocNameStore{taken: taken}, Model: m, Current: func() policy.Version { return v }}
	if n.Name(ctx, agentDocCard(), title, p.Spec.Outcome, p.Summary) == "" {
		return nil, errors.New("agentdoc: the fixture answer named no plan")
	}
	system, err := prompts.Build("plan-namer", "")
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the plan's facts", Symbol: "factoryd.NameFacts", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: agentDocJSON(factoryd.NameFacts(title, p.Spec.Outcome, p.Summary, taken))},
	})
}

// agentDocFieldRepair drives the field repair's call on an effect of the
// card editor's answer that holds two sentences.
func agentDocFieldRepair(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, alias, err := agentDocModel(gwURL, v, policy.PurposeFieldRepair, hc)
	if err != nil {
		return nil, err
	}
	system, err := prompts.Build("field-repair", "")
	if err != nil {
		return nil, err
	}
	ask := factoryd.FieldRepairAsk{Field: "effects[1].effect", Text: "The card ends. Its issue closes.",
		Faults: []string{"`effects[1].effect` holds 2 sentences for the choice \"End the card\": write one"}, Facts: map[string]any{"choice": "End the card"}}
	if _, _, err := m.Chat(ctx, agentDocTask, alias, v.Document.Limits.SupervisorTimeout, system, ask); err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the field, its text and its faults", Symbol: "factoryd.FieldRepairAsk", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: marshalled(ask)},
	})
}

// agentDocCardStore serves the drives the fixture card, its running
// session, its project's chat task, and no earlier proofs.
type agentDocCardStore struct{ factoryd.Store }

func (agentDocCardStore) Task(_ context.Context, id string) (kernel.Task, bool, error) {
	return agentDocCard(), id == agentDocTask, nil
}

func (agentDocCardStore) InsertAlert(context.Context, alerts.Alert) (int64, error) { return 0, nil }

// SetGateWait: no captured step runs a gate's pod, so no card shows a wait.
func (agentDocCardStore) SetGateWait(context.Context, string, string) error { return nil }

// SetRevisionWait: no captured step waits on a replan's revision, so no card shows that wait.
func (agentDocCardStore) SetRevisionWait(context.Context, string, string) error { return nil }

// SendBackPlanProofs: no captured step settles a proof judgment, so no test goes back.
func (agentDocCardStore) SendBackPlanProofs(context.Context, string, []int, string) error { return nil }

// RerunPlanProofs: no captured step runs a stored test again.
func (agentDocCardStore) RerunPlanProofs(context.Context, string, []gateresults.PlanProof) error {
	return nil
}

// CheckinSpent: the captured check-in's calls book nothing.
func (agentDocCardStore) CheckinSpent(context.Context, string, time.Time) (float64, error) {
	return 0, nil
}

func (agentDocCardStore) SetLiveSessionBriefed(context.Context, string, string) error { return nil }

func (agentDocCardStore) ProjectByRepository(context.Context, string) (kernel.Project, bool, error) {
	return kernel.Project{}, false, nil
}

func (agentDocCardStore) PlanProofs(context.Context, string) ([]gateresults.PlanProof, error) {
	return nil, nil
}

func (agentDocCardStore) EnsureChatTask(_ context.Context, _, repository string, _ float64, _ time.Time) (kernel.Task, error) {
	return kernel.Task{ID: agentDocTask, Repository: repository, RequiredCapabilities: []string{policy.ClassChat}}, nil
}

func (agentDocCardStore) LiveSession(context.Context, string) (sessionfacts.LiveSession, bool, error) {
	return sessionfacts.LiveSession{TaskID: agentDocTask, SessionID: "s-fixture-01", Namespace: "factory-agents-fixture", Pod: "agent-fixture",
		MessageToken: "agentdoc"}, true, nil
}

// agentDocPod answers the session pod's address: the capture's loopback
// worker.
type agentDocPod struct{ kube.Kube }

func (agentDocPod) PodIP(context.Context, string, string) (string, error) { return "127.0.0.1", nil }

// agentDocSessionTool drives door, a session tool's handler at factoryd,
// on the call body the gateway hands it, with the session's worker
// serving file out of its workspace.
func agentDocSessionTool(ctx context.Context, v policy.Version, door func(*factoryd.Runner) http.HandlerFunc, file []byte, body string) error {
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/size" {
			fmt.Fprint(w, len(file))
			return
		}
		w.Write(file) // #nosec G104 -- the capture's own reader, and a short write fails the call it serves
	}))
	defer worker.Close()
	r, err := agentDocEngine(v, agentDocCardStore{}, agentDocPod{}, nil, worker.Listener.Addr().(*net.TCPAddr).Port)
	if err != nil {
		return err
	}
	rec := httptest.NewRecorder()
	door(r)(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		return fmt.Errorf("agentdoc: the session tool answered %d: %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	return nil
}

// agentDocDigestFile is the workspace file the fixture session digests,
// past the size a digest answers whole, so it makes its model call.
var agentDocDigestFile = "# The nightly job\n\n" + strings.Repeat("The job counts the day's rows and writes the report at 02:00 UTC.\n"+
	"A batch that fails is requeued once, and a second failure pages the human on call.\n", 240)

// agentDocDigest drives the session's digest tool at factoryd's door on a
// workspace file, the ask left to the door's default.
func agentDocDigest(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	op := &factoryd.OperatorModel{GatewayURL: gwURL, Token: "agentdoc", HTTP: hc}
	if err := agentDocSessionTool(ctx, v, func(r *factoryd.Runner) http.HandlerFunc { return r.DigestHandler(op) }, []byte(agentDocDigestFile),
		`{"task_id":"`+agentDocTask+`","path":"docs/runbook.md"}`); err != nil {
		return nil, err
	}
	return []agentdoc.Span{
		{Name: "the digest's message", Symbol: "factoryd.DigestMessage", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: factoryd.DigestMessage(cardfaces.FileDigestAsk, agentDocDigestFile)},
		{Name: "the default ask", Symbol: "cardfaces.FileDigestAsk", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: cardfaces.FileDigestAsk},
		{Name: "the file's text", Symbol: "capture.agentDocDigest", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocDigestFile},
	}, nil
}

// agentDocImageLook drives the session's analyze_image tool at factoryd's
// door on a workspace image, the ask left to the look's default.
func agentDocImageLook(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	img, err := agentdoc.PNG()
	if err != nil {
		return nil, err
	}
	op := &factoryd.OperatorModel{GatewayURL: gwURL, Token: "agentdoc", HTTP: hc}
	if err := agentDocSessionTool(ctx, v, func(r *factoryd.Runner) http.HandlerFunc { return r.ImageLookHandler(op) }, img,
		`{"task_id":"`+agentDocTask+`","path":"screens/sizes.png"}`); err != nil {
		return nil, err
	}
	return []agentdoc.Span{
		{Name: "the default ask", Symbol: "factoryd.VisionAsk", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: factoryd.VisionAsk},
		{Name: "the image", Symbol: "capture.agentDocImageLook", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true,
			Text: "data:image/png;base64," + base64.StdEncoding.EncodeToString(img)},
	}, nil
}

// agentDocRoutines serves the follow the fixture project.
type agentDocRoutines struct{ upkeep.RoutineRunStore }

func (agentDocRoutines) Project(_ context.Context, name string) (kernel.Project, bool, error) {
	return kernel.Project{Name: name, Repository: "owner/name"}, true, nil
}

// agentDocFollow drives the follow judgment's liveness call after a move
// of the fixture project.
func agentDocFollow(ctx context.Context, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	m, _, err := agentDocModel(gwURL, v, policy.PurposeDigest, hc)
	if err != nil {
		return nil, err
	}
	j := &upkeep.Jobs{Store: agentDocCardStore{}, Routines: agentDocRoutines{}, Policy: func() policy.Version { return v }, Supervisor: m}
	if err := j.FollowModelAnswers(ctx, factoryd.FollowMoveInput{Project: "fixture"}); err != nil {
		return nil, err
	}
	system, err := prompts.Build("follow-liveness", upkeep.FollowModelSystem)
	if err != nil {
		return nil, err
	}
	return agentDocWithAnswer(system, []agentdoc.Span{
		{Name: "the liveness ask", Symbol: "upkeep.FollowModelSystem", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: upkeep.FollowModelSystem},
		{Name: "the liveness input", Symbol: "upkeep.FollowModelInput", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: marshalled(upkeep.FollowModelInput)},
	})
}

// marshalled is a value as it sits inside a marshalled JSON input: struct
// spans locate in the decoded user content byte for byte.
func marshalled(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// agentDocDirectMoments names the moments a direct agent's
// whole-request files cover.
var agentDocDirectMoments = map[string][]string{"checkin": {"session-trip"}}

// DirectMoment captures one moment of a direct agent from a real
// card: the check-in's session trip, its statement over the card's session
// tail and the trip the card's timeline kept. No LLM runs: the fake
// gateway scripts the answer that ends the loop after one call.
func DirectMoment(ctx context.Context, id, moment string, v policy.Version, hc *http.Client, card ContextFixture) ([]agentdoc.Span, agentdoc.Recorded, error) {
	if !slices.Contains(agentDocDirectMoments[id], moment) {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: no moment %s of %s", moment, id)
	}
	if card.CheckIn == nil {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: %s/%s: the card holds no check-in", id, moment)
	}
	ck := card.CheckIn
	alias := v.Document.FactoryModel(agentDocClasses, policy.PurposeCheckin)
	if alias == "" {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: the policy names no %s model for class %v", policy.PurposeCheckin, agentDocClasses)
	}
	ask := &gateresults.CheckInAsk{Moment: cmp.Or(ck.Moment, sessionfacts.CheckInSession), ParentSession: ck.ParentSession,
		Trip: &sessionfacts.TripReport{Detector: sessionfacts.TripKind(ck.Detector), Detail: ck.Trip}}
	parent := []byte(ck.Tail)
	callsLeft, eurLeft, handoverCap := v.Document.Limits.CheckinCallCap(), card.Card.BudgetEUR-card.Card.SpentEUR, v.Document.Limits.CheckinHandoverCap()
	timeCap := v.Document.Limits.CheckinTimeCap()
	system, err := prompts.Build(factoryd.CheckinPromptStep(ask.Moment), nil)
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	spans := []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the statement", Symbol: "factoryd.CheckinStatement", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.CheckinStatement(ask, parent, callsLeft, eurLeft, handoverCap)},
		{Name: "the answer deadline", Symbol: "factoryd.CheckinDueLine", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: factoryd.CheckinDueLine(factoryd.CheckinAnswerDue(timeCap, 0))},
		{Name: "the parent session's tail", Symbol: "capture.agentDocCheckin", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true,
			Text: ck.Tail},
	}
	for _, tool := range factoryd.CheckinTools {
		raw, err := json.Marshal(tool)
		if err != nil {
			return nil, agentdoc.Recorded{}, err
		}
		spans = append(spans, agentdoc.Span{Name: "tool " + tool.Name, Symbol: "factoryd.CheckinTools", Kind: agentdoc.KindBuilder,
			Place: agentdoc.PlaceTools, Text: string(raw)})
	}
	answerTool, err := json.Marshal(factoryd.MomentAnswerTool(ask))
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	spans = append(spans, agentdoc.Span{Name: "tool " + factoryd.CheckinAnswerTool, Symbol: "factoryd.MomentAnswerTool", Kind: agentdoc.KindBuilder,
		Place: agentdoc.PlaceTools, Text: string(answerTool)})
	g := agentdoc.NewGateway(DirectAnswer(id))
	defer g.Close()
	r, err := agentDocEngine(v, agentDocCardStore{}, nil, nil, 1)
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	r.RunCheckin(ctx, agentDocTask, alias, ask, parent,
		&factoryd.CheckinGateway{URL: g.URL, Token: "agentdoc", HTTP: hc}, agentDocPodTools{}, callsLeft, eurLeft, handoverCap, timeCap)
	recs := g.Bodies()
	if len(recs) != 1 {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: %s: %d calls crossed the wire, want one", id, len(recs))
	}
	return spans, recs[0], nil
}

// LoadPolicy reads the factory tree at dir as the engine's loader reads
// and checks it, and answers the version the captures run on and pin; its
// commit is a hash of the tree's files, so the map names the policy it was
// regenerated from without a git probe.
func LoadPolicy(dir string) (policy.Version, error) {
	files, err := policy.ReadDir(dir)
	if err != nil {
		return policy.Version{}, err
	}
	tree, err := factoryd.CheckTree(files, activityio.ModelLadder{Start: "factory/" + policy.Small, Stronger: "factory/" + policy.Big}.Aliases())
	if err != nil {
		return policy.Version{}, fmt.Errorf("%s: rejected: %w", dir, err)
	}
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(files[name])
	}
	return policy.Version{Commit: hex.EncodeToString(h.Sum(nil))[:12], Tree: tree}, nil
}
