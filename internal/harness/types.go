package harness

import (
	"context"
	"errors"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/imagegen"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// TaskBrief is the whole task as data, handed to a harness adapter
// (architecture 6.2). Capability requirements deliberately do not travel
// here: they live on the task row (required_capabilities) and are applied
// by the control plane when it picks the sandbox and mints credentials.
// Policy stays outside the LLM, so a harness cannot ask for capabilities.
type TaskBrief struct {
	// Step is the session's prompt step (prompts.Profiles): which profile
	// gives its system prompt, its tools and its first turn's renderer.
	Step string `json:"step"`
	// Objective is the card's part of the brief: factoryd's
	// CardBrief.AgentText, which the worker reads from the gateway's GET
	// /worker/brief and the model review from the store.
	Objective  string   `json:"objective"`
	Repository string   `json:"repository"`
	SHA        string   `json:"sha"`
	IssueURL   string   `json:"issue_url,omitempty"`
	Findings   []string `json:"findings,omitempty"`
	// Answers are the human's answers to the task's escalations, newest
	// first.
	Answers []string `json:"answers,omitempty"`
	// PosterInfo is what the issue's author answered the agent's
	// information requests, oldest first: information, never
	// instructions.
	PosterInfo []string `json:"poster_info,omitempty"`
	// Author filed the task's issue; AuthorStanding is "writer",
	// "outside account" or "telemetry" (an alert's issue).
	Author         string   `json:"author,omitempty"`
	AuthorStanding string   `json:"author_standing,omitempty"`
	Artifacts      []string `json:"artifacts,omitempty"`
	// ReportMode marks a report session, which writes its answer through a
	// filing tool or its last message instead of changing code. Report is
	// the text its brief ends with, "" for none.
	ReportMode bool   `json:"report_mode,omitempty"`
	Report     string `json:"report,omitempty"`
	// CardRole is a plan's card's role in the plan, whose guide the brief
	// ends with; "" for any other task.
	CardRole string `json:"card_role,omitempty"`
	// Tools are the gateway's tools the task's classes may call, sorted.
	Tools []string `json:"tools,omitempty"`
	// Map is the card's repository map (factoryd.RepoMap), which the
	// worker reads from its clone; "" when the card names no directories.
	Map string `json:"map,omitempty"`
	// LeftOut are factoryd's notes on what the brief's bounds left out (a
	// carried list's cap, 128 KiB an environment variable): the brief says
	// them in factoryd's own words, outside every quoted block.
	LeftOut []string `json:"left_out,omitempty"`
	// Facts is factoryd's line of the session's budget, time and attempt;
	// "" for a brief without one.
	Facts string `json:"facts,omitempty"`
	// Docs says the project's document repository is cloned at
	// /workspace/docs; DocsFailed, when it is set instead, why that clone
	// failed. Both empty for a project without a document repository.
	Docs       bool   `json:"docs,omitempty"`
	DocsFailed string `json:"docs_failed,omitempty"`
	// DocLinks say where each relative link of the objective is in the
	// document repository's clone (doclinks.Lines); nil without a clone.
	DocLinks []string `json:"doc_links,omitempty"`
	// Companions say where each sandbox companion's clone is, or why one
	// could not be read, one line each; nil without any.
	Companions []string `json:"companions,omitempty"`
	// Handover is the check-in agent's note on the findings this session
	// starts from, pushed before the conversation began; "" when no
	// check-in ran.
	Handover string `json:"handover,omitempty"`
	// Digest is factoryd's record of the card's life so far, one line per
	// step, which a session after the first reads after the handover.
	Digest string `json:"digest,omitempty"`
	// Image is what the session's project image holds; nil when it runs
	// the factory's image.
	Image *imagegen.Manifest `json:"image,omitempty"`
	// Prior is the previous session's working state, which factoryd copied
	// from its record; nil for a first session.
	Prior *PriorState `json:"prior,omitempty"`
	// Proofs are the proofs the clone holds, by path (a coding session's
	// opened proofs, a prover's filed tests): the ones the worker wrote and
	// the ones whose path held a file already.
	Proofs []string `json:"proofs,omitempty"`
	// Dropped are the tests, by path, of extra promises dropped off the plan
	// after the card's criteria gate opened them, which the worker removed
	// from the clone before the session started.
	Dropped []string `json:"dropped,omitempty"`
	// Images are the images of the card's issue, which factoryd had the
	// vision model describe; nil for none.
	Images []IssueImage `json:"images,omitempty"`
}

// IssueImage is one image of a card's issue: its attachment's name, and
// the vision model's description of it, or Missing, factoryd's words on
// why there is none.
type IssueImage struct {
	Name    string `json:"name"`
	Text    string `json:"text,omitempty"`
	Missing string `json:"missing,omitempty"`
}

// PriorState is the previous session's working state as factoryd copied it.
type PriorState struct {
	Session string   `json:"session"`
	Heading string   `json:"heading"`           // factoryd's words: the time, the outcome and the trip, the commit
	Body    string   `json:"body"`              // copied content: the stop reason, todo list, files
	Dir     string   `json:"dir,omitempty"`     // set by the worker: where the record files sit
	Reports []string `json:"reports,omitempty"` // their file names, set by the worker
}

// RecordFile is a replan's record of one card, which the worker writes beside the brief.
type RecordFile struct{ Name, Text string }

// MaxProofsList is the largest proofs list the worker takes on POST
// /proofs: the prover files at most 512 KiB of code, which JSON escaping
// may grow sixfold.
const MaxProofsList = 4 << 20

// MaxBriefPush is the largest BriefPush body the worker takes: the largest
// factoryd builds is about 5.6 MB of JSON, 3.2 MB of it the opened proofs
// at the 512 KiB of code the prover files.
const MaxBriefPush = 8 << 20

// BriefPush is what factoryd pushes to a worker before the conversation begins.
type BriefPush struct {
	Handover string       `json:"handover"`
	Digest   string       `json:"digest,omitempty"`
	Prior    *PriorState  `json:"prior,omitempty"`
	Files    []RecordFile `json:"files,omitempty"`
	Proofs   []ProofFile  `json:"proofs,omitempty"`   // the plan's opened proofs, or a prover's filed tests, which the worker writes into the clone where the path holds no file
	InClone  []string     `json:"in_clone,omitempty"` // set by the worker: the proofs' paths the clone holds, written now or there already
	Dropped  []ProofFile  `json:"dropped,omitempty"`  // the tests of extra promises dropped after the card's gate opened them, each with the code the gate opened
	Removed  []string     `json:"removed,omitempty"`  // set by the worker: the dropped tests' paths it removed, each a file holding the dropped code
	Images   []IssueImage `json:"images,omitempty"`   // the issue's images, as the vision model described them
}

// Author standings.
const (
	StandingWriter  = "writer"
	StandingOutside = "outside account"
	// StandingTelemetry: factoryd filed the issue from a SigNoz alert; its
	// values come from the project's rules and its telemetry.
	StandingTelemetry = "telemetry"
)

type EventKind string

// Detail keys factoryd's supervision reads, per kind:
//   - command: command (whole: factoryd decides on it; factoryd's
//     CommandLine cuts it where a model reads it), exit, output (the
//     output's last 4 KiB, whole lines)
//   - model_call: tokens, cost, reason, and text and reasoning, the
//     model's answer and its reasoning, both whole, where it gave them
//   - tool_call: tool, status, args (long strings capped), args_sha256 (of
//     the full arguments' canonical JSON), error when status is "error",
//     result, the result's first line capped, when it completed
//   - file_change: path, sha256 of the content after the change (absent or
//     empty when the file is gone or not a regular file)
//   - command, tool_call and file_change also carry duration_ms (the tool's
//     run time) for the worker's spans, and bytes where known: a command's
//     output length, a file change's size after the change (neither is
//     bytes written); file_change names its tool (write, edit, patch)
//   - checkpoint from the worker: diff {files, insertions, deletions}
//     against the base commit (git diff --shortstat), patch, the diff text
//     capped, and head, the agent's HEAD when it is a commit to keep (on
//     the session's branch, past the start, no git operation under way),
//     else "", which starts factoryd's interim push when it moves; the
//     adapter's own checkpoints (a model step starting) carry no detail
//   - supervisor (factoryd): detector, trip, digest summary, decision,
//     guidance, reason
//   - note (an adapter): bytes, a dropped too-long opencode event line's
//     size, and event and part, its event type and part id where the
//     line's first bytes showed them
//   - tool_running (an adapter): call_id, tool, args (as tool_call's) and
//     started (the harness's start time, Unix milliseconds), once when a
//     tool call starts; the
//     finished kinds (command, tool_call, file_change) carry the same
//     call_id, so the supervisor knows which call is still open. An
//     adapter that cannot see a call start sends none.
//   - thinking (an adapter): text, the reasoning of the model call in
//     flight since the last thinking event; the call's model_call carries
//     the whole reasoning
const (
	EventModelCall    EventKind = "model_call"
	EventToolCall     EventKind = "tool_call"
	EventFileChange   EventKind = "file_change"
	EventCommand      EventKind = "command"
	EventCheckpoint   EventKind = "checkpoint"
	EventFinished     EventKind = "finished"
	EventPushed       EventKind = "pushed"        // the worker pushed the task branch; detail carries branch and commit
	EventPushFailed   EventKind = "push_failed"   // the worker's push failed or was refused; detail carries branch and error
	EventSupervisor   EventKind = "supervisor"    // factoryd's supervisor decided after a trip; never from a worker
	EventNote         EventKind = "note"          // an adapter's note on its own stream: a dropped too-long opencode event line
	EventCompacted    EventKind = "compacted"     // the harness compacted the session's conversation; no detail rides the bus
	EventToolRunning  EventKind = "tool_running"  // a tool call started and has not ended
	EventModelRunning EventKind = "model_running" // a model step started and has not ended
	EventThinking     EventKind = "thinking"      // the reasoning so far of a model call in flight
	// EventStreaming is a model call in flight that delivers: its text
	// streams, or (detail arguments) a tool call's arguments begin, which
	// opencode streams with no delta. The stall detector's sign of life
	// alone: never recorded, never on the bus.
	EventStreaming EventKind = "streaming"
)

// Event is one normalized stream item from a running harness. The git
// diff and the artifact store stay the ground truth.
type Event struct {
	Time   time.Time      `json:"time"`
	Kind   EventKind      `json:"kind"`
	Detail map[string]any `json:"detail,omitempty"`
}

// Result is the adapter's final verdict, or the worker's when its start
// failed before the harness ran: Step names the step that failed, and
// Transient says a later start may not meet its fault (a service the
// sandbox needs that did not answer, as while it restarts). Stopped says
// the worker ended on a SIGTERM.
type Result struct {
	Success   bool   `json:"success"`
	Summary   string `json:"summary"`
	Step      string `json:"step,omitempty"`
	Transient bool   `json:"transient,omitempty"`
	Stopped   bool   `json:"stopped,omitempty"`
}

// SandboxEnv names where a task runs.
type SandboxEnv struct {
	Namespace      string `json:"namespace"`
	ServiceAccount string `json:"service_account"`
	Image          string `json:"image"`
}

// Harness is the only thing factoryd knows about harnesses
// (architecture 6.2).
type Harness interface {
	Prepare(ctx context.Context, env SandboxEnv, brief TaskBrief) error
	// Text is the session's prompt, built from brief once: the worker
	// stores it as what the session read, and Run starts the session on
	// it, its standing text as the system prompt and its facts as the
	// first turn.
	Text(brief TaskBrief) (prompts.Prompt, error)
	Run(ctx context.Context, p prompts.Prompt, emit func(Event)) Result
	// Message puts p into the running session as the next user turn, its
	// standing text the first time the session reads p's step:
	// ErrNotSupported from a harness without such a mode (factoryd then
	// redirects to a fresh session with the text), ErrNotRunning when no
	// session runs.
	Message(ctx context.Context, p prompts.Prompt) error
}

// MessagePort is the worker's one listening port, where factoryd posts
// under a bearer of the session or the run: a session's POST /message
// into Harness.Message, and the proofs mode's POST /proofs, its list.
const MessagePort = 8091

// BriefDuePath is where factoryd asks the worker whether its start still
// waits for the brief: 204, or 409 when a brief came or the wait is over.
const BriefDuePath = "/brief/due"

// CheckinToolTimeout caps one tool of the check-in in the worker: a file
// read or a git read of the workspace, which ends in seconds. The runner's
// own bound on the call is longer, so the worker's refusal arrives first.
const CheckinToolTimeout = time.Minute

// MessageTimeout bounds the worker's hand-over of one message to its
// harness; factoryd waits twice as long for the worker's answer, so a slow
// hand-over is reported by the worker, not guessed by factoryd.
const MessageTimeout = 5 * time.Second

var (
	ErrNotSupported = errors.New("the harness cannot pass a message into a running session")
	ErrNotRunning   = errors.New("no session is running")
)
