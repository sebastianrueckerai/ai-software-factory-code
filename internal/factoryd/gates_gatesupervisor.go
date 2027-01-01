package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"bytes"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// attemptEnded is the answer on a trip whose attempt ended before the
// gate supervisor looked: SuperviseGate's, and DropTrip's on a trip the
// workflow dropped, its run ended first.
var attemptEnded = gateresults.GateDecision{Diagnosis: "the attempt ended before the supervisor looked"}

// GateBundle is what the gate supervisor reads, assembled by factoryd with
// read-only calls; the model gets no tools.
type GateBundle struct {
	Activity  string                          `json:"activity"`
	Attempt   int32                           `json:"attempt"`
	Bound     string                          `json:"bound"`
	Elapsed   string                          `json:"elapsed"`
	Objective string                          `json:"objective"`
	Input     string                          `json:"input"`    // the activity's input as JSON, its head
	Timeline  json.RawMessage                 `json:"timeline"` // the task's timeline so far, its last steps as a JSON array, or why it is unreadable
	LastError string                          `json:"last_error,omitempty"`
	State     map[string]any                  `json:"state,omitempty"`
	Cost      *sessionfacts.CostState         `json:"cost,omitempty"` // the deterministic cost and state block, read from the store
	Allowed   []sessionfacts.SupervisorAction `json:"allowed_actions"`
	// Answers are the answers a human gets when the activity's stop reaches
	// them, each with what it does: the values of the decision's answer.
	Answers []gateAnswerChoice `json:"human_answers"`
}

// gateAnswerChoice is one answer of a gate stop's face as the supervisor
// reads it.
type gateAnswerChoice struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Effect string `json:"effect"`
}

// GateAnswerChoices are the answers a stop of activity can hold, in the
// vocabulary's words.
func GateAnswerChoices(activity string) []gateAnswerChoice {
	var out []gateAnswerChoice
	for _, key := range GateStopAnswers(activity) {
		if a, ok := cases.AnswerOf(key); ok {
			out = append(out, gateAnswerChoice{Key: key, Label: a.Label, Effect: a.Effect})
		}
	}
	return out
}

// maxGateText caps a gate decision's diagnosis and recommendation.
const maxGateText = 1000

const (
	bundleTimeline = 8 << 10  // bytes of the timeline's tail
	bundleInput    = 8 << 10  // bytes of the activity's input
	bundleLogLines = 100      // sandbox log lines
	bundleLogBytes = 12 << 10 // and at most this many bytes of them
)

// gateDecisionTool is the gate supervisor's answer tool, its action enum
// the bundle's allowed_actions: the prompt's text carries no copy of it.
func gateDecisionTool(p prompts.Prompt, allowed []sessionfacts.SupervisorAction) prompts.Tool {
	tool, ok := p.Answer()
	if !ok {
		return tool
	}
	values := make([]string, len(allowed))
	for i, a := range allowed {
		values[i] = string(a)
	}
	return tool.WithEnum("action", values)
}

// SuperviseGate asks the supervisor model what to do with a long gate's
// attempt past its bound, acts on that attempt when it still runs here
// (wait extends its bound, retry stops it for the retry policy), judges
// the alert with the action and records it on the timeline; the workflow
// acts on cancel and escalate. factoryd runs one replica, so the attempt
// that tripped runs in this process or has ended. The call is metered and
// booked to the task like every model call; a failed or refused call and
// a malformed answer escalate. The bundle is scrubbed whole.
func (r *gates) SuperviseGate(ctx context.Context, taskID string, in gateresults.GateSupervision) (gateresults.GateDecision, error) {
	defer beatUntilDone(ctx, "gate supervisor")()
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return gateresults.GateDecision{}, err
	}
	workflowID := activity.GetInfo(ctx).WorkflowExecution.ID
	var d gateresults.GateDecision
	late := false
	switch {
	case !r.cfg.Gates.Running(workflowID, in.Trip.ActivityID, in.Trip.Attempt):
		d = attemptEnded
	case t.Source == kernel.SourceRoll:
		d = gateresults.GateDecision{Action: sessionfacts.ActionEscalate, Diagnosis: "a roll task makes no model call: its gate trip goes to a human",
			Recommendation: fmt.Sprintf("look at %s of roll task %s yourself", in.Trip.Activity, t.ID)}
		if in.Trip.Activity == stepnames.ActivityWaitChecks {
			d.Diagnosis += "; " + r.rollChecksLine(ctx, t, in)
		}
	default:
		pinned, err := r.pinned(ctx, in.PolicyVersion)
		if err != nil {
			return gateresults.GateDecision{}, err
		}
		readCtx, cancel := context.WithTimeout(ctx, gateresults.BundleReads)
		bundle, secrets := r.gateBundle(readCtx, t, workflowID, in, pinned)
		cancel()
		system, err := prompts.Build("gate-supervisor", nil)
		if err != nil {
			return gateresults.GateDecision{}, err
		}
		answer, _, err := answerWith[GateDecisionAnswer](ctx, r.supervisor, t.ID, r.callModel(t, policy.PurposeGateSupervisor),
			pinned.Limits.SupervisorTimeout, system, gateDecisionTool(system, bundle.Allowed), Scrubbed(bundle, redact.New(secrets...)))
		var bad *BadAnswerError
		switch {
		case errors.As(err, &bad):
			d = invalidDecision(err.Error())
		case err != nil:
			d = gateresults.GateDecision{Action: sessionfacts.ActionEscalate, Diagnosis: "the gate supervisor could not be asked: " + err.Error(),
				Recommendation: fmt.Sprintf("look at %s of task %s yourself", in.Trip.Activity, t.ID)}
		default:
			d = checkGateDecision(answer, bundle.Allowed, GateStopAnswers(in.Trip.Activity))
		}
		// the gate may have ended during the call: the answer
		// is recorded and acts on nothing
		switch {
		case !r.cfg.Gates.Running(workflowID, in.Trip.ActivityID, in.Trip.Attempt):
			late = true
		case d.Action == sessionfacts.ActionWait:
			r.cfg.Gates.Wait(workflowID, in.Trip.ActivityID, in.Trip.Attempt)
		case d.Action == gateresults.ActionRetry:
			r.cfg.Gates.Retry(workflowID, in.Trip.ActivityID, in.Trip.Attempt)
		}
	}
	detail := d.Detail()
	if late {
		detail["note"] = "gate ended before the answer"
	}
	if err := r.store.ResolveAlert(ctx, in.Trip.AlertID, alerts.AlertGateBound, d.Verdict(), "supervisor", detail); err != nil {
		log.Printf("task %s: judge alert %d: %v", t.ID, in.Trip.AlertID, err)
	}
	detail["activity"], detail["attempt"], detail["alert"] = in.Trip.Activity, in.Trip.Attempt, in.Trip.AlertID
	r.record(ctx, t.ID, "gate_supervisor", detail)
	return d, nil
}

// rollChecksLine is the one-line state of a roll task's checks at a trip:
// the combined status and its jobs by state (green, failed, errored,
// warning, skipped, waiting for a runner, waiting for a job before it,
// running), or why they are unreadable, scrubbed.
func (r *gates) rollChecksLine(ctx context.Context, t kernel.Task, in gateresults.GateSupervision) string {
	repo, err := kernel.SplitRepo(t.Repository)
	sha := ""
	if len(in.Input) > 1 {
		sha, _ = in.Input[1].(string)
	}
	var cs forge.CombinedStatus
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, gateresults.BundleReads)
		defer cancel()
		cs, err = r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
	}
	if err != nil {
		return "checks unreadable: " + redact.New().String(err.Error())
	}
	line := "checks: combined status " + cs.State
	for _, g := range []struct {
		label string
		is    func(forge.CommitStatus) bool
	}{
		{"green", func(s forge.CommitStatus) bool { return s.State == "success" }},
		{"failed", func(s forge.CommitStatus) bool { return s.State == "failure" }},
		{"errored", func(s forge.CommitStatus) bool { return s.State == "error" }},
		{"warning", func(s forge.CommitStatus) bool { return s.State == "warning" }},
		{"skipped", func(s forge.CommitStatus) bool { return s.State == "skipped" }},
		{"waiting for a runner", func(s forge.CommitStatus) bool { return s.State == "pending" && s.Description == statusWaitsForRunner }},
		{"waiting for a job before it", func(s forge.CommitStatus) bool { return s.State == "pending" && s.Description == statusWaitsForJob }},
		{"running", func(s forge.CommitStatus) bool {
			return s.State == "pending" && s.Description != statusWaitsForRunner && s.Description != statusWaitsForJob
		}},
	} {
		var names []string
		for _, s := range cs.Statuses {
			if g.is(s) {
				names = append(names, s.Context)
			}
		}
		if len(names) > 0 {
			line += ", " + g.label + ": " + strings.Join(names, ", ")
		}
	}
	return line
}

// DropTrip resolves the gate_bound alert of a trip the workflow dropped
// as SuperviseGate resolves one whose attempt ended
// before it looked: the trip's run had ended. An alert resolved already
// (a retry of this call) stays as it is.
func (r *gates) DropTrip(ctx context.Context, taskID string, trip gateresults.GateTrip) error {
	err := r.store.ResolveAlert(ctx, trip.AlertID, alerts.AlertGateBound, attemptEnded.Verdict(), kernel.FactoryDecider, attemptEnded.Detail())
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("alert %d: %w", trip.AlertID, err)
	}
	return nil
}

// WithdrawQuestion withdraws the gate supervisor's ask of reason, put with
// comment by case caseID while the checks wait ran, for why: the task is in
// review again, as before the question; a comment on the issue says the
// question needs no answer and why; and a question_withdrawn row, which names
// the case, says it on the card, withdraws the case, ends its answers at
// the comment (AskAnchors) and pokes the inbox. It returns the comment's
// id, 0 on a task without an issue: comments after it answer the question
// no more.
func (r *gates) WithdrawQuestion(ctx context.Context, taskID, reason string, comment int64, why string, caseID int64) (int64, error) {
	if caseID == 0 {
		return 0, activityio.TerminalError("the question %q of card %s names no case, so its withdrawal cannot end an ask: the run's ask opened none", reason, taskID)
	}
	c, err := r.store.CaseByID(ctx, caseID)
	if err != nil {
		return 0, err
	}
	return r.withdrawQuestion(ctx, taskID, comment, why, nil, c)
}

// withdrawQuestion is WithdrawQuestion of the question case c's face asked:
// the question_withdrawn row names the case, which the events writer
// withdraws with it and the inbox settles by. A card that holds another
// live ask an answer on the card ends still waits on it and stays where
// it is; a flag beside it holds no card. The case's row comes last, so a
// run that finds it adds nothing.
func (r *gates) withdrawQuestion(ctx context.Context, taskID string, comment int64, why string, said kernel.Moments, c cases.Case) (int64, error) {
	rows, err := r.store.TaskEventsOfKind(ctx, taskID, kernel.EventQuestionWithdrawn, 50)
	if err != nil {
		return 0, err
	}
	if row, ok := byCase(rows)[c.ID]; ok {
		return withdrawalComment(row), nil
	}
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return 0, err
	}
	live, err := r.store.OpenCasesOf(ctx, taskID)
	if err != nil {
		return 0, err
	}
	if (t.Status == "waiting-human" || t.Status == "in-review") && !slices.ContainsFunc(live, func(o cases.Case) bool { return o.ID != c.ID && cases.AnsweredOnCard(o.Kind) }) {
		if t.Status == "waiting-human" {
			if err := r.store.TransitionTask(ctx, taskID, []string{"waiting-human", "in-review"}, "in-review"); err != nil {
				return 0, err
			}
		}
		forge.MirrorTaskState(ctx, r.forgejo, t, "in-review")
	}
	id, err := r.PostWithdrawal(ctx, t, c, why)
	if err != nil {
		return 0, err
	}
	detail := cases.WithdrawnRow(c, why, said)
	detail["comment"] = comment
	if id != 0 {
		detail["withdrawal"] = id
	}
	r.timeline.AppendNew(ctx, taskID, "question_withdrawn", detail, "case_id")
	return id, r.timeline.WriteRow(ctx, taskID, kernel.EventQuestionWithdrawn, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
}

// PostWithdrawal posts on card t's issue the comment that withdraws case
// c's question for why, exactly where c's face posted it: its face asks
// by a comment (facesByComment) and posted one. A merge, a plan's ask, a
// human card whose issue is its face and a case never faced get none. It
// answers the comment's id, 0 for none.
func (r *gates) PostWithdrawal(ctx context.Context, t kernel.Task, c cases.Case, why string) (int64, error) {
	if !facesByComment(t, c) || c.CommentID == 0 {
		return 0, nil
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return 0, err
	}
	return r.forgejo.CommentMarked(ctx, repo.Owner, repo.Name, t.IssueNumber,
		fmt.Sprintf("This card withdraws its question above because %s. It needs no answer.", why), fmt.Sprintf("withdrawal %s case %d", t.ID, c.ID))
}

// gateBundle reads what the supervisor needs for the activity, and the
// task's git tokens the bundle is scrubbed of; a read that fails puts its
// error in the bundle instead.
func (r *gates) gateBundle(ctx context.Context, t kernel.Task, workflowID string, in gateresults.GateSupervision, pinned policy.Document) (GateBundle, []string) {
	input, _ := json.Marshal(in.Input) // #nosec G104 -- the workflow's decoded arguments re-encode
	objective := "unreadable: "
	if brief, err := r.store.CardBrief(ctx, t.ID); err != nil {
		objective += err.Error()
	} else {
		objective = worker.InboundBrief(harness.TaskBrief{Objective: brief.AgentText(), AuthorStanding: AuthorStanding(t)}).Objective
	}
	b := GateBundle{Activity: in.Trip.Activity, Attempt: in.Trip.Attempt, Bound: in.Trip.Bound.String(),
		Elapsed: time.Since(in.Trip.Started).Round(time.Second).String(), Objective: objective,
		Input: textutil.Truncate(string(input), bundleInput), Allowed: in.Allowed(), Answers: GateAnswerChoices(in.Trip.Activity)}
	b.Cost = r.costState(ctx, t, 0)
	tl, err := r.objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		b.Timeline, _ = json.Marshal("unreadable: " + err.Error())
	} else {
		b.Timeline = jsonlTail(tl, bundleTimeline, func(line []byte) []byte { return line })
	}
	if last, err := r.cfg.LastFailure(ctx, workflowID, in.Trip.ActivityID); err != nil {
		b.LastError = "unreadable: " + err.Error()
	} else {
		b.LastError = last
	}
	// the task's git tokens exist only while its sandbox runs: after the
	// session its namespace, and factoryd's binding in it, are gone
	var secrets []string
	if ns, _, ok := r.sandboxPod(t.ID); ok {
		tokens, err := r.kube.GetSecretData(ctx, ns, "task-git")
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			b.State = map[string]any{"withheld": "the task's tokens are unreadable to scrub the bundle: " + err.Error()}
			b.Timeline, b.LastError, b.Input = nil, "", ""
			return b, nil
		}
		secrets = slices.Collect(maps.Values(tokens))
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return b, secrets
	}
	switch in.Trip.Activity {
	case stepnames.ActivityWaitChecks:
		sha := ""
		if len(in.Input) > 1 {
			sha, _ = in.Input[1].(string)
		}
		checks := map[string]any{"commit": sha, "runner_queue": r.cfg.CIQueue.Waiting()}
		if cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha); err != nil {
			checks["error"] = err.Error()
		} else {
			checks["state"], checks["statuses"] = cs.State, cs.Statuses
		}
		b.State = map[string]any{"checks": checks}
	case stepnames.ActivityRunSession, stepnames.ActivityGateReproduction:
		b.State = map[string]any{"pod": r.podState(ctx, t.ID)}
	case stepnames.ActivityMerge:
		pr := map[string]any{"number": t.PRNumber}
		if st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber); err != nil {
			pr["error"] = err.Error()
		} else {
			pr["state"], pr["merged"], pr["mergeable"], pr["head"] = st.State, st.Merged, st.Mergeable, st.HeadSHA
		}
		b.State = map[string]any{"pull_request": pr}
	case stepnames.ActivityModelReview:
		b.State = map[string]any{"review": lastResult(r.callModel(t, policy.PurposeReview), tl, b.Timeline, "model_review")}
	case stepnames.ActivityGateAudit:
		b.State = map[string]any{"audit": lastResult(r.callModel(t, policy.PurposeAudit), tl, b.Timeline, "audit")}
	}
	return b, secrets
}

// lastResult is a model gate's state: its model, and the timeline's last
// step named step unless tail, the bundle's timeline lines, holds that
// step.
func lastResult(model string, timeline []byte, tail json.RawMessage, step string) map[string]any {
	state := map[string]any{"model": model}
	var lines []map[string]any
	_ = json.Unmarshal(tail, &lines) // an unreadable timeline is a string: no line
	switch last := alerts.LastStep(timeline, step); {
	case last == nil:
		state["last_result"] = "none on this task's timeline"
	case !slices.ContainsFunc(lines, func(m map[string]any) bool { return m["step"] == step }):
		state["last_result"] = last
	}
	return state
}

// podState is the task's running sandbox pod: phase, conditions and the
// log's last lines.
func (r *gates) podState(ctx context.Context, taskID string) map[string]any {
	ns, name, ok := r.sandboxPod(taskID)
	if !ok {
		return map[string]any{"name": "", "note": "no sandbox pod is running"}
	}
	out := map[string]any{"name": name}
	if d, err := r.kube.PodDiagnosis(ctx, ns, name); err != nil {
		out["error"] = err.Error()
	} else {
		out["phase"], out["conditions"], out["containers"] = d.Phase, d.Conditions, d.Containers
	}
	if tail, err := r.kube.PodLogTail(ctx, ns, name, bundleLogLines); err != nil {
		out["log"] = "unreadable: " + err.Error()
	} else {
		out["log"] = textutil.Tail(tail, bundleLogBytes)
	}
	return out
}

// Scrubbed is the bundle as JSON values with every string Scrubbed.
func Scrubbed(b GateBundle, s *redact.Scrubber) any {
	raw, _ := json.Marshal(b) // #nosec G104 -- plain values
	var v any
	_ = json.Unmarshal(raw, &v)
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			return s.String(x)
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		case map[string]any:
			for k := range x {
				x[k] = walk(x[k])
			}
		}
		return v
	}
	return walk(v)
}

// invalidDecision is the escalation of an answer that is no decision.
func invalidDecision(why string) gateresults.GateDecision {
	return gateresults.GateDecision{Action: sessionfacts.ActionEscalate, Diagnosis: "supervisor answer invalid (" + why + ")",
		Recommendation: "read the bundle on the alert's timeline and decide"}
}

// checkGateDecision is the answer the ladder checked as the decision: an
// action not allowed on this run any more escalates. A recommended answer
// the stop's face cannot hold is dropped, and the recommendation stands as
// words.
func checkGateDecision(a GateDecisionAnswer, allowed []sessionfacts.SupervisorAction, answers []string) gateresults.GateDecision {
	d := gateresults.GateDecision{Action: sessionfacts.SupervisorAction(a.Action), Diagnosis: a.Diagnosis, Recommendation: a.Recommendation, Answer: a.Answer}
	d.Diagnosis, d.Recommendation = strings.TrimSpace(d.Diagnosis), strings.TrimSpace(d.Recommendation)
	if d.Action != sessionfacts.ActionEscalate || !slices.Contains(answers, d.Answer) {
		d.Answer = ""
	}
	switch {
	case !slices.Contains(allowed, d.Action):
		return gateresults.GateDecision{Action: sessionfacts.ActionEscalate, Diagnosis: fmt.Sprintf("%q is not allowed on this run any more; the supervisor's diagnosis: %s", d.Action, d.Diagnosis),
			Recommendation: cmp.Or(d.Recommendation, "decide whether the activity may run on")}
	}
	return d
}

// GateStopAnswers are the answers the face of a gate supervisor's stop of
// activity can hold, with a refused review and without: the values of the
// answer its decision recommends.
func GateStopAnswers(activity string) []string {
	var out []string
	for _, key := range slices.Concat(cardfaces.GateFaceAnswers(activity, false), cardfaces.GateFaceAnswers(activity, true)) {
		out = activityio.AppendNew(out, key)
	}
	return out
}

// jsonlTail is JSONL b's last lines as one JSON array of at most n bytes,
// so a model reads them as JSON, not escaped into a string: each line
// whole and as keep makes it, nil leaving it out; a line that is no JSON
// value is left out.
func jsonlTail(b []byte, n int, keep func(line []byte) []byte) json.RawMessage {
	var lines [][]byte
	size := len("[")
	for end := len(b); end > 0; {
		start := bytes.LastIndexByte(b[:end-1], '\n') + 1
		line := bytes.TrimSpace(b[start:end])
		end = start
		if !json.Valid(line) {
			continue
		}
		if line = keep(line); line == nil {
			continue
		}
		if size += len(line) + len(","); size > n {
			break
		}
		lines = append(lines, line)
	}
	slices.Reverse(lines)
	return json.RawMessage("[" + string(bytes.Join(lines, []byte(","))) + "]")
}
