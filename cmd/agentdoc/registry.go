package main

// The registry is the map's hand-maintained list: which agents exist,
// where they run, and which capture drives them. Everything else on a
// page is regenerated from the wire.

import (
	"context"
	"net/http"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc/capture"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Agent is one documented agent of the map.
type Agent struct {
	ID     string // the page name
	Pkg    string // the package its builders live in, for the permalinks
	Family string // the assembly family the code map gives it
	Job    string // the inventory table's one line
	Runs   string // where it runs
	// Calls are the functions that make the model call the page shows, as
	// the model-call walk names them (agentdoc.ModelCalls).
	Calls []string
	// Answer is the fake gateway's scripted answer for the page, the
	// capture's package's own: the one answer that ends its call.
	Answer  func(id string) string
	Capture func(ctx context.Context, id, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error)
	// Loop marks a page the pinned binary captures through
	// capture.Loop, not an in-process client: an opencode loop
	// mode.
	Loop bool
	// Steps are the profile names the agent's request is built from.
	Steps []string
	// Stage is the process stage the agent runs, the card flow's link
	// down to its page; "" for an agent no stage runs.
	Stage string
	// Label marks a step that asks the label model first: its capture
	// records the label call and, below the bound, the chat request.
	Label bool
	// NoPrompt marks an agent whose request carries no prompt a profile
	// builds: a digest's or a look's ask over what it reads.
	NoPrompt bool
	// LastCall marks a case wake's last call: its capture's turn makes its
	// first call, and the page shows the last call that follows it.
	LastCall bool
	// Moments are the agent's whole-request files: one file per named
	// moment of a real card's life, driven by that testdata card.
	Moments []Moment
}

// Moment is one whole-request file: the file it lands in, under
// docs/agents/<agent>/, the testdata card whose data drives the capture,
// the step pushed after the first answer ("guidance": the check-in's,
// "writer": a writer's message, "": none), and whether the capture shows
// the card's console thread, whose fallback the file's header names.
type Moment struct {
	File, Card, Push string
	Thread           bool
}

// registry lists every agent the map documents, in page order. The
// families are the code map's: A, the opencode loop modes and the
// harness's own calls the pinned binary captures, then B, the direct
// factoryd and console clients.
var registry = []Agent{
	{ID: "coding", Steps: []string{"coding"}, Pkg: "internal/factoryd", Family: "A", Job: "Implements the card: reads repo, edits, commits in sandbox", Runs: "agent-worker, the opencode loop in a gVisor pod", Loop: true, Calls: []string{"factoryd.(*flow).RunSession"},
		Moments: []Moment{{File: "start", Card: "code-card"}, {File: "after-checkin", Card: "code-card", Push: "guidance"}}},
	{ID: "screening", Steps: []string{"screening"}, Stage: policy.StageScreening, Pkg: "internal/factoryd", Family: "A", Job: "Reads an issue pre-code, answers clear/suspect JSON", Runs: "agent-worker, report mode", Loop: true, Calls: []string{"factoryd.(*session).RunReport"},
		Moments: []Moment{{File: "issue", Card: "outsider-issue"}}},
	{ID: "planner", Steps: []string{"planner-replan"}, Pkg: "internal/factoryd", Family: "A", Job: "Files a plan in steps: a spec with its stages, criteria and cards, or a replan with the cards that come off main; each step stores the spec's fields, one stage, one criterion, one card's row or one card's brief a call in a draft factoryd keeps, a replan's a copy of the newest revision, and hands the draft in by its own MCP tool; the page captures the replan step, the largest", Runs: "agent-worker, report mode", Loop: true, Calls: []string{"factoryd.(*planning).planStep"},
		Moments: []Moment{{File: "spec", Card: "plan-issue"}}},
	{ID: "prover", Steps: []string{"prover"}, Pkg: "internal/factoryd", Family: "A", Job: "Writes one blind test per kept extra promise and per judgement or human criterion on main, names each test file's path via file_proofs, and the sandbox sends the files", Runs: "agent-worker, report mode", Loop: true, Calls: []string{"factoryd.(*session).RunReport"}},
	{ID: "message-responder", Steps: []string{"coding", "message-responder-human"}, Pkg: "internal/factoryd", Family: "A", Job: "Answers POST /message pushes mid-session", Runs: "agent-worker, the session's next turn in the sandbox", Loop: true, Calls: []string{"factoryd.(*session).MessageSession"},
		Moments: []Moment{{File: "turn", Card: "code-card", Push: "writer"}}},
	{ID: "checkin", Steps: []string{"checkin-session"}, Pkg: "internal/factoryd", Family: "B", Job: "Decides continue, message, handover, human or replan on a session trip", Runs: "factoryd, in-process loop, tools executed in the sandbox", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*session).RunCheckin"},
		Moments: []Moment{{File: "session-trip", Card: "code-card"}}},
	{ID: "case-checkin", Steps: []string{"case-checkin"}, Pkg: "internal/factoryd", Family: "B", Job: "Judges a case at rung 1: acts on it, or hands it up with a recommendation", Runs: "factoryd, in-process loop on the project's chat task, tools read by factoryd", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*ladder).Rung1Converse"}},
	{ID: "architect", Steps: []string{"architect"}, Pkg: "internal/factoryd", Family: "B", Job: "Decides a case of a broken structure rule: keeps the rule with advice, switches it off for the card's plan or starts a change of the architecture, or asks a human", Runs: "factoryd, in-process loop on the card's account, tools read by factoryd through the forge and by one inspection pod beside the project's gate", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*ladder).ArchitectConverse"}},
	{ID: "architect-audit", Steps: []string{"architect-audit"}, Pkg: "internal/factoryd", Family: "B", Job: "Audits a plan that switched structure rules off at its end: says what each rule protects now, writes the decision record, and asks for rework", Runs: "factoryd, in-process loop on the audit card's account, tools read by factoryd through the forge and by one inspection pod beside the project's gate", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*ladder).ArchitectAuditConverse"}},
	{ID: "model-review", Steps: []string{"model-review"}, Stage: policy.StageReview, Pkg: "internal/factoryd", Family: "B", Job: "Reviews a diff part against the card's objective", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).ModelReview"}},
	{ID: "security-audit", Steps: []string{"security-audit"}, Stage: policy.StageAudit, Pkg: "internal/factoryd", Family: "B", Job: "Audits changes against the security checklist", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).GateAudit"}},
	{ID: "gate-supervisor", Steps: []string{"gate-supervisor"}, Pkg: "internal/factoryd", Family: "B", Job: "Decides approve or escalate at the gates", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).SuperviseGate"}},
	{ID: "judgement", Steps: []string{"judgement"}, Pkg: "internal/factoryd", Family: "B", Job: "Judges a judgement criterion's artifact with its pinned prompt", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).judgeArtifacts"}},
	{ID: "delta-planner", Steps: []string{"delta-planner"}, Pkg: "internal/factoryd", Family: "B", Job: "Plans delta work between reviews", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).draftDelta"}},
	{ID: "holdout-proposer", Steps: []string{"holdout-proposer"}, Pkg: "internal/factoryd", Family: "B", Job: "Proposes extra promises", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*proofs).ProposeHoldouts"}},
	{ID: "proof-judgment", Steps: []string{"proof-judgment"}, Pkg: "internal/factoryd", Family: "B", Job: "Judges whether a plan's cards can make each stored proof pass", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*proofs).AskJudgment"}},
	{ID: "answer-screener", Steps: []string{"answer-screener"}, Pkg: "internal/factoryd", Family: "B", Job: "Screens a late answer of the issue author", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*session).ScreenAnswer"}, Label: true},
	{ID: "track", Steps: []string{"track"}, Pkg: "internal/factoryd", Family: "B", Job: "Decides direct or plan for a card filed with no track, before its first session", Runs: "factoryd direct, the label model, the review model below its bound", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).TrackDecision"}, Label: true},
	{ID: "thin-issue", Steps: []string{"thin-issue"}, Pkg: "internal/factoryd", Family: "B", Job: "Says whether an issue gives anything to reproduce before its first session", Runs: "factoryd direct, the label model, the review model below its bound", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).ThinIssueStep"}, Label: true},
	{ID: "asked-question", Steps: []string{"asked-question"}, Pkg: "internal/factoryd", Family: "B", Job: "Says whether a human's message asks a question", Runs: "the project's chat and the filing doors, the label model, the small model below its bound", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).textFact"}, Label: true},
	{ID: "several-asks", Steps: []string{"several-asks"}, Pkg: "internal/factoryd", Family: "B", Job: "Says whether an ask names more than one thing", Runs: "the project's chat and the filing doors, the label model, the small model below its bound", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*gates).textFact"}, Label: true},
	{ID: "card-editor", Steps: []string{"card-editor"}, Pkg: "internal/digest", Family: "B", Job: "Writes the headline, the summary, the effect of each choice and the detail of a card that needs a human", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"digest.(*CardEditor).Ask"}},
	{ID: "field-repair", Steps: []string{"field-repair"}, Pkg: "internal/factoryd", Family: "B", Job: "Writes one text of a typed answer again that broke a rule of form, from that text and its faults", Runs: "factoryd direct, inside the answer ladder of every typed answer", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*SupervisorModel).repairField"}},
	{ID: "intent-check", Steps: []string{"intent-check"}, Pkg: "internal/factoryd", Family: "B", Job: "Says whether a plan revision that changes the spec stays inside what the human asked", Runs: "factoryd direct, the label model, the review model below its bound", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*planning).IntentLabel"}, Label: true},
	{ID: "plan-namer", Steps: []string{"plan-namer"}, Pkg: "internal/factoryd", Family: "B", Job: "Names a plan from its first revision", Runs: "factoryd direct", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*Namer).Name"}},
	{ID: "digest", NoPrompt: true, Pkg: "internal/factoryd", Family: "B", Job: "Summarises one big read under an ask", Runs: "factoryd direct, behind a session's digest tool", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*digest).DigestHandler"}},
	{ID: "image-look", NoPrompt: true, Pkg: "internal/factoryd", Family: "B", Job: "Looks at one image a session names", Runs: "factoryd direct, behind a session's analyze_image tool", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"factoryd.(*session).ImageLookHandler"}},
	{ID: "follow-liveness", Steps: []string{"follow-liveness"}, Pkg: "internal/upkeep", Family: "B", Job: "Asks the small model for one word after a move rolls out", Runs: "factoryd direct, in the follow judgment", Answer: capture.DirectAnswer, Capture: capture.Direct, Calls: []string{"upkeep.(*Jobs).FollowModelAnswers"}},
	{ID: "project-agent", Steps: []string{"project-agent"}, Pkg: "internal/console", Family: "B", Job: "The always-on repo chat agent; also answers escalations", Runs: "console, own tool loop", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).run"},
		Moments: []Moment{{File: "card-thread", Card: "code-card", Thread: true}}},
	{ID: "tell-read", Steps: []string{"tell-read"}, Pkg: "internal/console", Family: "B", Job: "Reads a text a wake wants to send a human once more on premium, and passes it, rewrites it or drops it", Runs: "console, a wake turn on the wake reply case", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).run"}},
	{ID: "plan-question", Steps: []string{"plan-question"}, Pkg: "internal/console", Family: "B", Job: "Decides a plan's question or confirmation at rung 2 on the plan, its card and the planner's sessions, or hands it up", Runs: "console, a wake turn on the plan's case", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).run"}},
	{ID: console.AgentDocLastCall, Steps: []string{"project-agent"}, Pkg: "internal/console", Family: "B", Job: "Ends a case wake's case on the wake's text and the turn's trace, by answer or hand_up, when the turn ran its time, ended in text or was cut", Runs: "console, the last call of a case's wake turn", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).run"}, LastCall: true},
	{ID: "research", Steps: []string{"research"}, Pkg: "internal/console", Family: "B", Job: "Researches one question for the project agent", Runs: "console, own tool loop behind the chat's research tool", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).research"}},
	{ID: "compact", Steps: []string{"compact"}, Pkg: "internal/console", Family: "B", Job: "Summarises a chat thread's older turns", Runs: "console", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).compact"}},
	{ID: "title", Steps: []string{"title"}, Pkg: "internal/console", Family: "B", Job: "Names a chat thread from its first message", Runs: "console, the naming call", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*Console).nameThread"}},
	{ID: "attachment-digest", NoPrompt: true, Pkg: "internal/console", Family: "B", Job: "Summarises a document the human attached", Runs: "console, behind the chat's summarize_attachment tool", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).summarizeAttachment"}},
	{ID: "read-digest", NoPrompt: true, Pkg: "internal/console", Family: "B", Job: "Summarises one big read of the chat under an ask", Runs: "console, behind the chat's reads that take an ask", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).withDigest"}},
	{ID: "vision", NoPrompt: true, Pkg: "internal/console", Family: "B", Job: "Describes an image the human attached", Runs: "console", Answer: console.AgentDocConsoleAnswer, Capture: console.AgentDocConsole, Calls: []string{"console.(*turn).lookImage"}},
}

func agentByID(id string) *Agent {
	for i := range registry {
		if registry[i].ID == id {
			return &registry[i]
		}
	}
	return nil
}
