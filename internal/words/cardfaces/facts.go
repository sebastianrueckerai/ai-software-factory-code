package cardfaces

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// BoardTask is a task on the console's board with the reason of its live
// ask case ("" when it asks none) and the Choices its agent offered with that
// question, a card in waiting-deps the issues it waits on
// (WaitingOn: "#3, #5"), in any status the cards it depends on that are
// not done (Dependencies, as OpenDependencies reads them), and the entries ahead of it in its merge
// queue (-1 when it holds no entry). Question is the ask's five-part
// question when a template shaped it (nil on an unshaped ask); AnswersPending counts
// the trusted answers the card's workflow has not taken: a card that
// holds some cannot process another, so its answer box yields to the
// liveness warning. ChainState is the verdict of the newest run that
// carries the card's pull request ("" for none) — its commit's AND of
// runs and required contexts: a merged card reads it as its chain word
// (roadmap 297), the chain's own fact, no roll in it.
// ChainLive is deployLive read as a column: whether the card's change runs
// on the cluster — a green run covers it, it never opened a pull request,
// or it finished before the chain began recording — the fact a finished
// card's own page waits on.
// ChainRun is the forge's number of the run that carries the card's pull
// request, 0 while none does; ChainGreen is the repository's newest green
// run's number, 0 for none, and ChainGreenAt when it went green — the run
// and the moment a done card's cover clause names (C38). The numbers are
// what the forge's own pages and the board's links speak, not the API ids
// the store keeps.
type BoardTask struct {
	kernel.Task
	// Escalation, EscalatedAt, Choices, Question and QuestionComment are the
	// card's live ask case as the board shows it: the stop's words, when its
	// face was asked, the agent's choices, the ask's five parts and the
	// comment of its face. AskCase is that case's id, 0 for none, and
	// AskKind that case's kind.
	Escalation   string
	EscalatedAt  time.Time
	Choices      []string
	AskCase      int64
	AskKind      casekinds.CaseKind
	WaitingOn    string
	Dependencies []cases.DepFact
	QueueAhead   int
	// MergeBehind is the issue of the card that holds the turn of the
	// merge queue this card waits in, 0 at the front or outside a queue.
	MergeBehind int64
	// HeldFor is the issue of the open plan whose card this one waits
	// behind in gate merge-queue without a queue row, 0 for none.
	HeldFor int64
	// SlotWait is the face's "<SlotWaitWords>, N ahead (L running)" of a
	// card queued for a work slot, "" for any other: the resumed cards
	// come first, then the never-started ones by filing.
	SlotWait string
	Question *cases.HumanQuestion
	// AskRow is the detail of the live ask case's newest question_asked row.
	AskRow map[string]any `json:"-"`
	// QuestionComment is the issue comment of the question, 0 for none
	QuestionComment int64
	AnswersPending  int
	ChainState      string
	ChainLive       bool
	ChainRun        int64
	ChainGreen      int64
	ChainGreenAt    time.Time
	// RollID and RollIssue name the roll task that carries a merged card's
	// pull request in an opened or merged request; "" and 0 for none.
	RollID    string
	RollIssue int64
	// Helpers are the card's helper tasks that have not ended, oldest
	// first: steps of its life, which the board shows on the card.
	Helpers []BoardTask
	// HoldView is where a human's hold on the card stands; zero when none
	// holds it.
	HoldView cases.HoldView
}

const (
	// ResumedWaitReason starts the reason of a resumed card the work bound
	// holds back, "resumed: work bound N of M live, K ahead", so the
	// monitor's queued_over_bound names a resumed wait as such.
	ResumedWaitReason = "resumed: work bound "
)

// StepProviderRefused is the timeline step of a task waiting on the model
// provider after a refused session.
const StepProviderRefused = "provider_refused"

// CardRows are the rows a card's digest is read from: the task, its
// events oldest first, its dependencies, its cases, the steps of its
// live cases, its criteria verdicts, its helper tasks and its timeline
// object, nil when it has none; a plan task's proofs (planProofCounts) and since when
// its prover is due: its foundation card's end done, or for a plan
// without a foundation card its first card's filing, at its
// confirmation; zero while the foundation is not done, no card is filed
// or the plan owes no proof.
type CardRows struct {
	Task         kernel.Task                      `json:"-"`
	Events       []kernel.Event                   `json:"-"`
	Deps         []plans.Dependency               `json:"-"`
	Cases        []cases.Case                     `json:"-"`
	CaseSteps    []cases.CaseStep                 `json:"-"`
	Verdicts     []gateresults.CriterionVerdict   `json:"-"`
	Helpers      []kernel.Task                    `json:"-"`
	Timeline     []byte                           `json:"-"`
	ProofsStored int                              `json:"-"`
	ProofsWanted int                              `json:"-"`
	ProverDue    time.Time                        `json:"-"`
	Judged       map[string]gateresults.PlanProof `json:"-"` // CardDigest.judged
	Criteria     []plans.PlanCriterion            `json:"-"`
	// Runnable are the promises of the plan of an integration card at its
	// merge approval no verdict judged that a run of the factory checks
	Runnable []string `json:"-"`
}

// SlotWaiter reports whether queued card t waits for a work slot, a
// resumed card among them, not for a dependency, a hold, an issue or the
// project's month cap.
func SlotWaiter(t kernel.Task) bool {
	return t.Status == "queued" && t.QueueSince != nil && t.Hold == nil &&
		(strings.HasPrefix(t.QueueReason, kernel.WorkBoundReason) || strings.HasPrefix(t.QueueReason, ResumedWaitReason))
}

// SlotWaitWords is what a card with queue reason r waits for: room on
// the nodes when no node can take its session pod, the card of another
// project that keeps it when the reason names one (OtherFirst), the CI
// jobs that keep it when the reason counts them, else its turn.
func SlotWaitWords(r string) string {
	if strings.Contains(r, kernel.NodesFull) {
		return "waits for room on the nodes"
	}
	if ref := OtherFirst(r); ref != "" {
		return "waits for " + ref + " to start first"
	}
	if i := strings.Index(r, kernel.CIJobsFirst); i >= 0 {
		if n := r[strings.LastIndex(r[:i], " ")+1 : i]; n != "1" {
			return "waits for " + n + " CI jobs to start first"
		}
		return "waits for 1 CI job to start first"
	}
	return "waits for its turn to start"
}

// OtherFirst is the card of another project, "owner/repo#N", that queue
// reason r names as the one that starts first, "" when it names none.
func OtherFirst(r string) string {
	i := strings.LastIndex(r, ", ")
	if i < 0 {
		return ""
	}
	ref, ok := strings.CutSuffix(r[i+2:], " first")
	if !ok || !strings.Contains(ref, "/") || !strings.Contains(ref, "#") {
		return ""
	}
	return ref
}

// FiledStep is the card's filing: by its source, against its plan
// revision, on its dependencies with their statuses.
func FiledStep(t kernel.Task, deps []plans.Dependency) carddigest.DigestStep {
	var parts []string
	if t.PlanRevision > 0 {
		parts = append(parts, fmt.Sprintf("revision %d", t.PlanRevision))
	}
	if len(deps) > 0 {
		on := make([]string, len(deps))
		for i, d := range deps {
			on[i] = fmt.Sprintf("#%d (%s)", d.Issue, d.Status)
		}
		parts = append(parts, "depends on "+strings.Join(on, ", "))
	}
	by := cmp.Or(t.Source, kernel.FactoryDecider)
	if t.Source == kernel.SourcePlan {
		by = "planner"
	}
	return carddigest.DigestStep{At: t.CreatedAt, Kind: "filed", Actor: by, Outcome: cmp.Or(strings.Join(parts, ", "), "direct card")}
}

// OpenedStep is a proof_opened event's step: the criterion that opened,
// why, at the head the gate judged, its failure on one line.
func OpenedStep(s carddigest.DigestStep, e kernel.Event) carddigest.DigestStep {
	word := func(k string) string { v, _ := e.Detail[k].(string); return v }
	outcome := word("outcome")
	if outcome == gateresults.ProofFailed {
		outcome = "red"
	}
	s.Kind, s.Actor = "opened", "gate"
	s.Outcome = fmt.Sprintf("%s: %s at %s", word("criterion"), outcome, textutil.ShortSHA(word("head")))
	if line := failureLine(word("message")); line != "" {
		s.Outcome += ": " + line
	}
	return s
}

// failureLine is a proof's message as one line: its first line that is
// not a go test's banner or a passing sibling, a leading "<file>.go:<n>: "
// cut.
func failureLine(message string) string {
	for _, line := range strings.Split(message, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "Failed" || strings.HasPrefix(line, "=== RUN") ||
			strings.HasPrefix(line, "--- PASS") || strings.HasPrefix(line, "--- FAIL") || strings.HasPrefix(line, "--- SKIP") {
			continue
		}
		if file, rest, ok := strings.Cut(line, ": "); ok && goTestFile(file) {
			line = rest
		}
		return line
	}
	return ""
}

// goTestFile says whether s is a go test's "<file>.go:<n>".
func goTestFile(s string) bool {
	i := strings.LastIndex(s, ".go:")
	return i > 0 && s[i+len(".go:"):] != "" && strings.Trim(s[i+len(".go:"):], "0123456789") == ""
}

// proofsEvent is a proofs_filed or proofs_stored event's detail.
type proofsEvent struct {
	Prover string `json:"prover"`
	Commit string `json:"commit"`
	Filing int    `json:"filing"`
	Run    int    `json:"run"`
	Proofs []struct {
		Criterion string `json:"criterion"`
		Path      string `json:"path"`
		Suite     string `json:"suite"`
		Name      string `json:"name"`
		Outcome   string `json:"outcome"`
	} `json:"proofs"`
	Refusals []string `json:"refusals"`
	Stored   []string `json:"stored"`
	Flagged  []struct {
		Criterion string `json:"criterion"`
		Flag      string `json:"flag"`
	} `json:"flagged"`
}

// ReadProofsEvent is e's detail as a proofsEvent, as written or as its row
// reads back; ok false for a detail that does not decode.
func ReadProofsEvent(e kernel.Event) (d proofsEvent, ok bool) {
	b, err := json.Marshal(e.Detail)
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	return d, err == nil
}

// FactoryClosedReason is why the factory ended case c itself, on rung 0:
// withdrawn or resolved, "" for any other end.
func FactoryClosedReason(c cases.Case) string {
	if r := c.Resolution; r != nil && r.By == kernel.FactoryDecider && r.Rung == 0 && (c.Status == cases.CaseWithdrawn || c.Status == cases.CaseResolved) {
		return r.Reason
	}
	return ""
}

// CriteriaActor is who wrote a verdict row as the digest names it: the
// source for the factory's rows, else the human.
func CriteriaActor(v gateresults.CriterionVerdict) string {
	if v.DecidedBy == kernel.FactoryDecider || v.DecidedBy == "" {
		return v.Source
	}
	return v.DecidedBy
}

// JudgedStep is a proofs_judged event's step: the judgments by count, and
// whether the criteria the cards cannot meet went back to the planner. Its
// state is the ids that climb, each a proof_cannot_pass flag.
func JudgedStep(s carddigest.DigestStep, e kernel.Event) carddigest.DigestStep {
	var d struct {
		Judged []struct {
			Judgment string `json:"judgment"`
		} `json:"judged"`
		Climbs    []string `json:"climbs"`
		Replanned bool     `json:"replanned"`
		Refused   string   `json:"replan_refused"`
		Spent     bool     `json:"replan_spent"`
	}
	b, err := json.Marshal(e.Detail)
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	s.Kind, s.Actor = "judged", kernel.FactoryDecider
	if err != nil {
		s.Outcome = "unreadable detail"
		return s
	}
	n := map[string]int{}
	for _, j := range d.Judged {
		n[j.Judgment]++
	}
	var parts []string
	for _, k := range []string{gateresults.JudgmentCanPass, gateresults.JudgmentCannotPass, gateresults.JudgmentUnclear} {
		if n[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[k], k))
		}
	}
	switch {
	case d.Replanned:
		parts = append(parts, "the plan went back to its planner")
	case d.Refused != "":
		parts = append(parts, "the plan took no replan")
	case d.Spent:
		parts = append(parts, "a judgment of this plan had its planner run already")
	}
	s.Outcome, s.State = strings.Join(parts, ", "), strings.Join(d.Climbs, " ")
	return s
}

// MergedBefore reports whether a card's events hold its move to merged: a
// card that ends done after it finishes after its merge.
func MergedBefore(events []kernel.Event) bool {
	return slices.ContainsFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventTaskStatus && e.Detail["status"] == "merged" })
}

// CopiesBudget reports whether card t took its budget from another card:
// a successor, or a retry's replacement, whose funding rows stay with the
// card it replaces.
func CopiesBudget(t kernel.Task, events []kernel.Event) bool {
	return t.Source == kernel.SourceSuccessor || slices.ContainsFunc(events, func(e kernel.Event) bool {
		replaces, _ := e.Detail["replaces"].(string)
		return e.Kind == kernel.EventCardCreated && replaces != ""
	})
}

// ErrNoStep refuses a step number the card's digest lacks.
type ErrNoStep string

func (e ErrNoStep) Error() string { return string(e) }

// TranscriptPointer names the read of session's transcript that a session
// step's detail ends with, n the session's place among the card's session
// starts, oldest first, 0 when the timeline holds no start for it; ""
// leaves the line out. Each caller names a tool its own agent holds.
type TranscriptPointer func(session string, n int) string

// FiledDetail is the card's filing: by whom, its track, rung and
// budget, its plan, its dependencies and its objective.
func FiledDetail(b *strings.Builder, by string, t kernel.Task, h carddigest.DigestHead, deps []plans.Dependency) {
	parts := []string{"filed by " + by}
	for _, f := range [][2]string{{"track", t.Track}, {"rung", t.Rung}} {
		if f[1] != "" {
			parts = append(parts, f[0]+" "+f[1])
		}
	}
	fmt.Fprintf(b, "%s, budget %s EUR\n", strings.Join(parts, ", "), textutil.EUR(t.BudgetEUR))
	var plan []string
	if h.Plan > 0 {
		plan = append(plan, strings.TrimSpace(fmt.Sprintf("plan #%d %s", h.Plan, h.PlanName)))
	}
	if t.PlanRevision > 0 {
		plan = append(plan, fmt.Sprintf("revision %d", t.PlanRevision))
	}
	if len(plan) > 0 {
		b.WriteString(strings.Join(plan, ", ") + "\n")
	}
	if len(deps) > 0 {
		on := make([]string, len(deps))
		for i, d := range deps {
			on[i] = fmt.Sprintf("#%d (%s)", d.Issue, d.Status)
		}
		b.WriteString("depends on " + strings.Join(on, ", ") + "\n")
	}
	if t.Objective != "" {
		b.WriteString("objective:\n" + t.Objective + "\n")
	}
}

// SessionDetail is session id's timeline lines, one each, at their UTC
// clock times, and the read of its transcript that
// transcript names: n is its place among the card's session starts,
// oldest first, as the chat's session_steps counts them.
func SessionDetail(b *strings.Builder, id string, lines [][]byte, transcript TranscriptPointer) {
	var out []string
	starts, n := 0, 0
	for i, raw := range lines {
		m := LineFields(raw)
		if m != nil && m["step"] == "session_start" {
			starts++
			if n == 0 && m["session"] == id {
				n = starts
			}
		}
		if m == nil || m["session"] != id {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(m["time"]))
		text := fmt.Sprintf(" %s  line %d  %v", carddigest.ClockText(at), i+1, m["step"])
		var fields []string
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if k != "step" && k != "time" && k != "session" {
				fields = append(fields, k+" "+strings.Join(strings.Fields(valueText(m[k])), " "))
			}
		}
		if len(fields) > 0 {
			text += ": " + strings.Join(fields, ", ")
		}
		out = append(out, text)
	}
	fmt.Fprintf(b, "session %s, %s:\n", id, textutil.Plural(len(out), "timeline line", "timeline lines"))
	for _, l := range out {
		b.WriteString(l + "\n")
	}
	if read := transcript(id, n); read != "" {
		b.WriteString("transcript: " + read + "\n")
	}
}

// AskAnswer is the answer of ask rows[i] among the rows after it, until
// its next ask moves it on (MovesOn). A plan question's is the plan
// answer of its revision and index; any other ask's is the answer, grant
// or withdrawal among the rows that end its case (CaseEnds over all of
// the card's rows, a monitor's ask before it among them).
func AskAnswer(rows []kernel.Event, i int) string {
	ask, events := rows[i], rows[i+1:]
	revision, _ := sessionfacts.ToInt(ask.Detail["revision"])
	index, _ := sessionfacts.ToInt(ask.Detail["index"])
	ends := CaseEnds(ask, rows)
	for _, e := range events {
		if e.Kind == kernel.EventQuestionAsked {
			if MovesOn(ask, e) {
				return "Answer: none"
			}
			continue
		}
		if revision == 0 && !ends(e) {
			continue
		}
		word := func(k string) string { v, _ := e.Detail[k].(string); return v }
		answer := func() string {
			return fmt.Sprintf("Answer by %s: %s", e.Actor, cmp.Or(word("answer"), word("decision"), "answered"))
		}
		rev, _ := sessionfacts.ToInt(e.Detail["revision"])
		idx, _ := sessionfacts.ToInt(e.Detail["index"])
		switch {
		case revision > 0 && e.Kind == kernel.EventPlanQuestionAnswered && rev == revision && idx == index:
			return answer()
		case revision > 0:
		case e.Kind == kernel.EventQuestionAnswered:
			return answer()
		case e.Kind == kernel.EventSessionGranted:
			return fmt.Sprintf("Answer by %s: %s", e.Actor, cmp.Or(word("answer"), "one more session granted"))
		case e.Kind == kernel.EventQuestionWithdrawn:
			return "Withdrawn: " + cmp.Or(word("reason"), "no reason given")
		}
	}
	return "Answer: none yet"
}

// CheckinDetail is a check-in's line: its moment and decision, its calls
// and cost when the line has a record, its reason, its verdict on each
// finding with the evidence, and the calls its record holds.
func CheckinDetail(b *strings.Builder, raw []byte) {
	var l TimelineLine
	_ = json.Unmarshal(raw, &l)
	moment, decision := l.Moment, l.Decision
	var rec sessionfacts.CheckInRecord
	if l.Record != nil {
		rec = *l.Record
		moment, decision = cmp.Or(rec.Moment, moment), cmp.Or(rec.Decision, decision)
	}
	fmt.Fprintf(b, "moment %s, decision %s", moment, cmp.Or(decision, "none"))
	if l.Record != nil {
		fmt.Fprintf(b, ", %s, %s EUR", textutil.Plural(rec.ToolCalls, "tool call", "tool calls"), textutil.EUR(rec.CostEUR))
	}
	b.WriteString("\n")
	if rec.Reason != "" {
		reason := rec.Reason
		if rec.ReasonKind != "" {
			reason = rec.ReasonKind + ": " + reason
		}
		b.WriteString("reason: " + reason + "\n")
	}
	texts := slices.SortedFunc(maps.Keys(l.Verdicts), func(a, c string) int { return strings.Compare(carddigest.FindingID(a), carddigest.FindingID(c)) })
	for _, text := range texts {
		v := l.Verdicts[text]
		fmt.Fprintf(b, "- %s %s: %s\n", carddigest.FindingID(text), v.State, text)
		if v.Why != "" {
			b.WriteString("  why: " + v.Why + "\n")
		}
		if v.Evidence != "" {
			b.WriteString("  evidence: " + v.Evidence + "\n")
		}
	}
	if len(rec.Calls) > 0 {
		b.WriteString("calls:\n")
	}
	for _, c := range rec.Calls {
		fmt.Fprintf(b, "- %s, %d bytes, %s\n", strings.TrimSpace(c.Name+" "+c.Args), c.ResultBytes, c.Duration)
	}
}

// ProofsDetail is a gate_criteria line in full: the pull request and the
// head, every criterion's line with its message and its state, the
// findings no line holds, the start failure. Never the hold-outs.
func ProofsDetail(b *strings.Builder, raw []byte) {
	var l struct {
		PR          int64                   `json:"pr"`
		Commit      string                  `json:"commit"`
		Proofs      []gateresults.GateProof `json:"proofs"`
		Findings    []string                `json:"findings"`
		StartFailed string                  `json:"start_failed"`
	}
	_ = json.Unmarshal(raw, &l)
	fmt.Fprintf(b, "pull request #%d at %s\n", l.PR, l.Commit)
	for _, p := range l.Proofs {
		verdict := "unmet"
		if p.Met {
			verdict = "met"
		}
		if p.State != "" {
			verdict += " (" + p.State + ")"
		}
		if p.Changed {
			verdict += " changed"
		}
		fmt.Fprintf(b, "%s %s: %s\n", p.ID, verdict, p.Line)
		for line := range strings.Lines(p.Message) {
			b.WriteString("  " + strings.TrimSuffix(line, "\n") + "\n")
		}
	}
	for _, f := range l.Findings {
		if !slices.ContainsFunc(l.Proofs, func(p gateresults.GateProof) bool { return p.Line == f }) {
			fmt.Fprintf(b, "- %s %s\n", carddigest.FindingID(f), f)
		}
	}
	if l.StartFailed != "" {
		b.WriteString("start failed: " + l.StartFailed + "\n")
	}
}

// OpenedDetail is a proof_opened event in full: what opened at the head,
// its proof, its hold-out's claim, its code, its output, and its run at
// main when the prover filed it.
func OpenedDetail(b *strings.Builder, e kernel.Event) {
	word := func(k string) string { v, _ := e.Detail[k].(string); return v }
	fmt.Fprintf(b, "%s opened at %s: %s\n", word("criterion"), word("head"), word("outcome"))
	if word("name") != "" {
		fmt.Fprintf(b, "%s in %s at %s\n", word("name"), word("suite"), word("path"))
	}
	if hold := word("holdout"); hold != "" {
		b.WriteString("extra promise: " + hold + "\n")
	}
	b.WriteString("code:\n")
	for line := range strings.Lines(word("code")) {
		b.WriteString("  " + strings.TrimSuffix(line, "\n") + "\n")
	}
	for _, out := range []struct{ head, key string }{{"output:", "message"}, {"at main when filed: " + word("at_main"), "at_main_output"}} {
		if word(out.key) == "" {
			continue
		}
		b.WriteString(out.head + "\n")
		for line := range strings.Lines(word(out.key)) {
			b.WriteString("  " + strings.TrimSuffix(line, "\n") + "\n")
		}
	}
}

// JudgementDetail is a judgement line in full: its criterion and
// artifact, its model, prompt and cost, its reason.
func JudgementDetail(b *strings.Builder, raw []byte) {
	var l TimelineLine
	if json.Unmarshal(raw, &l) != nil {
		return
	}
	fmt.Fprintf(b, "criterion %s, artifact %s\n", l.Criterion, l.Artifact)
	fmt.Fprintf(b, "model %s, prompt %s, cost %s EUR\n", policy.AliasOf(l.Model), l.PromptHash, textutil.EUR(l.Cost))
	b.WriteString("reason: " + l.Reason + "\n")
}

// ProofsEventDetail writes a proofs event's lines in full: a filing's
// entries, each as the event logs it, a hold-out's by its id and outcome
// alone, and its refusals; the store's ids, each with its flag; one line
// for a detail that does not decode.
func ProofsEventDetail(b *strings.Builder, e kernel.Event) {
	d, ok := ReadProofsEvent(e)
	if !ok {
		b.WriteString("unreadable detail\n")
		return
	}
	if e.Kind == kernel.EventProofsStored {
		fmt.Fprintf(b, "prover %s at %s\n", d.Prover, d.Commit)
		flags := map[string]string{}
		for _, f := range d.Flagged {
			flags[f.Criterion] = f.Flag
		}
		for _, id := range d.Stored {
			line := id + " stored"
			if f := flags[id]; f != "" {
				line += ", flagged " + f
			}
			b.WriteString(line + "\n")
		}
		return
	}
	fmt.Fprintf(b, "prover %s, filing %d\n", d.Prover, d.Filing)
	for _, p := range d.Proofs {
		line := cmp.Or(p.Criterion, "(no criterion)")
		if p.Outcome != "" {
			line += " " + p.Outcome + " at main"
		}
		if p.Path != "" {
			line += fmt.Sprintf(": %s in %s at %s", p.Name, p.Suite, p.Path)
		}
		b.WriteString(line + "\n")
	}
	for _, r := range d.Refusals {
		b.WriteString("refused: " + r + "\n")
	}
}

// CriteriaDetail is the criteria verdicts of step s's write: each
// criterion's verdict, evidence and fix.
func CriteriaDetail(b *strings.Builder, s carddigest.DigestStep, verdicts []gateresults.CriterionVerdict) {
	for _, v := range verdicts {
		if !v.CreatedAt.Equal(s.At) || CriteriaActor(v) != s.Actor {
			continue
		}
		fmt.Fprintf(b, "%s %s, source %s\n", v.Criterion, cmp.Or(v.Verdict, "undecided"), v.Source)
		for _, f := range [][2]string{{"evidence", v.Evidence}, {"fix", v.Fix}} {
			if f[1] != "" {
				b.WriteString("  " + f[0] + ": " + f[1] + "\n")
			}
		}
	}
}

// WriteFields writes m's fields but step and time, by key, one per line:
// a string as it stands, a list of findings one per line with its id, any
// other value as JSON.
func WriteFields(b *strings.Builder, m map[string]any) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if k == "step" || k == "time" {
			continue
		}
		items, isList := m[k].([]any)
		if k != "findings" || !isList {
			b.WriteString(k + ": " + valueText(m[k]) + "\n")
			continue
		}
		b.WriteString("findings:\n")
		for _, f := range items {
			text, ok := f.(string)
			id, shown := carddigest.FindingID(text), text
			if !ok {
				item, _ := f.(map[string]any)
				var audit gateresults.AuditFinding
				audit.Item, _ = item["item"].(string)
				audit.File, _ = item["file"].(string)
				id, shown = carddigest.FindingID(audit.Text()), valueText(f)
			}
			fmt.Fprintf(b, "- %s %s\n", id, shown)
		}
	}
}

// LineFields is a timeline line's fields, nil when it does not parse.
func LineFields(raw []byte) map[string]any {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// EventIndex is the index of the event of id among events, -1 for none.
func EventIndex(events []kernel.Event, id string) int {
	return slices.IndexFunc(events, func(e kernel.Event) bool { return strconv.FormatInt(e.ID, 10) == id })
}

// valueText is v as text: a string as it stands, anything else as JSON.
func valueText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// MovesOn reports whether question_asked e, newer than ask, is ask's next
// ask, which moves it on: for a plan question a later revision's
// question, for a monitor's ask one on its case, for any other ask of the
// card's own a newer one that is neither a plan question nor a monitor's.
// AskAnswer and SettleOf both stop there.
func MovesOn(ask, e kernel.Event) bool {
	if e.Kind != kernel.EventQuestionAsked {
		return false
	}
	revision, _ := sessionfacts.ToInt(ask.Detail["revision"])
	rev, _ := sessionfacts.ToInt(e.Detail["revision"])
	own, _ := sessionfacts.ToInt(ask.Detail["case_id"])
	named, _ := sessionfacts.ToInt(e.Detail["case_id"])
	beside := func(x kernel.Event) bool { return x.Detail["case_kind"] == string(casekinds.CaseMonitorFlag) }
	switch {
	case revision > 0:
		return rev > revision
	case beside(ask):
		return named == own
	}
	return rev == 0 && !beside(e)
}

// CaseEnds reports which of events end ask's case, as the events writer
// routes them: a row naming that case; a row naming none, unless ask is a
// monitor's, which is answered by its number alone; and for an ask that
// names no case, a row naming any case but a monitor's.
func CaseEnds(ask kernel.Event, events []kernel.Event) func(kernel.Event) bool {
	monitor := map[int]bool{}
	for _, e := range append([]kernel.Event{ask}, events...) {
		if id, _ := sessionfacts.ToInt(e.Detail["case_id"]); e.Kind == kernel.EventQuestionAsked && e.Detail["case_kind"] == string(casekinds.CaseMonitorFlag) {
			monitor[id] = true
		}
	}
	own, _ := sessionfacts.ToInt(ask.Detail["case_id"])
	return func(e kernel.Event) bool {
		named, _ := sessionfacts.ToInt(e.Detail["case_id"])
		return named == own || named == 0 && !monitor[own] || own == 0 && !monitor[named]
	}
}

// TimelineLine is the part of a timeline line the digest reads.
type TimelineLine struct {
	Step        string                               `json:"step"`
	Time        time.Time                            `json:"time"`
	Session     string                               `json:"session"`
	Model       string                               `json:"model"`
	Role        string                               `json:"role"`
	Attempt     int                                  `json:"attempt"`
	Outcome     string                               `json:"outcome"`
	Cause       string                               `json:"cause"`
	Started     string                               `json:"started"`
	Commit      string                               `json:"commit"`
	State       string                               `json:"state"`
	Verdict     string                               `json:"verdict"`
	Findings    json.RawMessage                      `json:"findings"`
	FollowUps   []string                             `json:"follow_ups"`
	Decision    string                               `json:"decision"`
	Moment      string                               `json:"moment"`
	Verdicts    map[string]sessionfacts.CheckVerdict `json:"verdicts"`
	Record      *sessionfacts.CheckInRecord          `json:"record"`
	Handover    string                               `json:"handover"`
	Proofs      json.RawMessage                      `json:"proofs"`
	StartFailed string                               `json:"start_failed"`
	Criterion   string                               `json:"criterion"`
	Artifact    string                               `json:"artifact"`
	PromptHash  string                               `json:"prompt_hash"`
	Reason      string                               `json:"reason"`
	Guidance    string                               `json:"guidance"`
	Work        string                               `json:"work"`
	Card        string                               `json:"card"`
	Head        string                               `json:"head"`
	Cost        float64                              `json:"cost"`
	Criteria    json.RawMessage                      `json:"criteria"`
	Opened      json.RawMessage                      `json:"opened"`
	Revision    int                                  `json:"revision"`
	Cards       int                                  `json:"cards"`
}

// DigestSession is one session the timeline records: its start, its end,
// its push, and its role, "" for a card's session.
type DigestSession struct {
	ID         string
	Model      string
	Outcome    string
	Cause      string `json:"-"`
	Commit     string
	Role       string `json:"-"`
	Attempt    int
	Line       int `json:"-"`
	Start, End time.Time
}

// LineMark is a timeline line as the waits read it: its step, its time
// and a provider_refused line's backoff in seconds.
type LineMark struct {
	Step     string    `json:"step"`
	Time     time.Time `json:"time"`
	BackoffS float64   `json:"backoff_s"`
}

// Backoff is a provider_refused line's backoff.
func (l LineMark) Backoff() time.Duration { return time.Duration(l.BackoffS * float64(time.Second)) }

// FreezeSpans are the freezes timeline tl records, oldest first: every
// provider_refused line whose backoff outlasts the ladder's longest
// opens one, held to the reset its backoff names.
func FreezeSpans(tl []byte) []carddigest.FreezeSpan {
	var out []carddigest.FreezeSpan
	for _, raw := range bytes.Split(tl, []byte("\n")) {
		var l LineMark
		if json.Unmarshal(raw, &l) != nil || l.Step != StepProviderRefused || l.Time.IsZero() {
			continue
		}
		if backoff := l.Backoff(); backoff > carddigest.LadderBackoffMax {
			out = append(out, carddigest.FreezeSpan{Since: l.Time, Until: l.Time.Add(backoff)})
		}
	}
	return out
}

// NewestLine is timeline tl's newest line that has a time and, when step
// is not "", that step. It is the zero mark when no line is.
func NewestLine(tl []byte, step string) LineMark {
	lines := bytes.Split(tl, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var l LineMark
		if json.Unmarshal(lines[i], &l) == nil && !l.Time.IsZero() && (step == "" || l.Step == step) {
			return l
		}
	}
	return LineMark{}
}

// notRunCut is NotRunOf's word for a session that ended before the
// model answered any call of its agent, with no call refused.
const notRunCut = "cut"

// NotRunOf is why session s, ended, whose calls w holds, never ran: the
// gateway's decision on the first call it refused, OutcomeNotStarted when
// its pod never started, else notRunCut. It is "" when the model answered
// one of the agent's calls or the session pushed, and for a session with
// no end line.
func NotRunOf(s *DigestSession, w money.CallWindow) string {
	switch {
	case s.End.IsZero() || w.Answered > 0 || s.Outcome == string(activityio.OutcomePushed):
		return ""
	case w.Refused != "":
		return w.Refused
	case s.Outcome == string(activityio.OutcomeNotStarted):
		return s.Outcome
	}
	return notRunCut
}

// messageCut is the most runes of a supervisor's message a digest line
// carries.
const messageCut = 400

// MessageText is a message's text for a digest line: masked, its white space
// one space, cut to messageCut runes.
func MessageText(scrub *redact.Scrubber, text string) string {
	text = strings.Join(strings.Fields(scrub.String(text)), " ")
	if r := []rune(text); len(r) > messageCut {
		return string(r[:messageCut]) + "…"
	}
	return text
}

// CheckinStep is a check-in's step: its moment, its verdicts by state
// and its decision, the record's when it has one. A record with no
// decision is a cut conversation: its state stays empty for the flags,
// and its outcome names the cut with the decision the line carries.
func CheckinStep(scrub *redact.Scrubber, step carddigest.DigestStep, l TimelineLine) carddigest.DigestStep {
	decision, moment := l.Decision, l.Moment
	if l.Record != nil {
		decision, moment, step.CostEUR = l.Record.Decision, cmp.Or(l.Record.Moment, moment), l.Record.CostEUR
		step.Ref.Session = cmp.Or(step.Ref.Session, l.Record.Session)
	}
	byState := map[string][]string{}
	for text, v := range l.Verdicts {
		byState[v.State] = append(byState[v.State], carddigest.FindingID(text))
	}
	var parts []string
	for _, state := range []string{sessionfacts.CheckConfirmed, sessionfacts.CheckDropped, sessionfacts.CheckRemark} {
		if found := byState[state]; len(found) > 0 {
			slices.Sort(found)
			parts = append(parts, state+" "+strings.Join(found, " "))
		}
	}
	shown := cmp.Or(decision, "no decision")
	if decision == "" && l.Decision != "" {
		shown = "cut, " + l.Decision
	}
	step.Kind, step.Actor, step.Findings, step.State = "checkin", moment, byState[sessionfacts.CheckConfirmed], decision
	reason, kind := l.Reason, ""
	if l.Record != nil {
		reason, kind = cmp.Or(l.Record.Reason, reason), l.Record.ReasonKind
	}
	step.Refused = strings.HasPrefix(reason, sessionfacts.CheckinRefusedReason) || decision == sessionfacts.CheckHandover && sessionfacts.CheckinFailedKind(kind)
	step.Message = MessageText(scrub, l.Guidance)
	step.Outcome = strings.Join(append(parts, shown), ", ")
	return step
}

// UnstatedParts are a gate run's parts when no entry carries a state.
func UnstatedParts(proofs []gateresults.GateProof) []string {
	var parts []string
	met, unmet := 0, 0
	for _, p := range proofs {
		switch {
		case p.Kind == plans.CriterionInvariant:
		case p.Met:
			met++
		default:
			unmet++
		}
	}
	if met+unmet > 0 {
		parts = append(parts, fmt.Sprintf("%d met, %d unmet", met, unmet))
	}
	parts = append(parts, InvariantParts(proofs)...)
	if len(proofs) == 0 {
		parts = append(parts, "no criterion ran")
	}
	return parts
}

// InvariantParts are the run's invariants, each with its state.
func InvariantParts(proofs []gateresults.GateProof) []string {
	var invariants []string
	for _, p := range proofs {
		if p.Kind != plans.CriterionInvariant {
			continue
		}
		state := cmp.Or(p.Outcome, "not run")
		if p.Met {
			state = "green"
		}
		invariants = append(invariants, "invariant "+cmp.Or(p.Suite, p.ID)+" "+state)
	}
	return invariants
}

// WithFindings is outcome followed by the finding ids, if any.
func WithFindings(outcome string, ids []string) string {
	if len(ids) == 0 {
		return outcome
	}
	return outcome + ", findings " + strings.Join(ids, " ")
}

// FindingIDs are the sorted ids of the findings raw, a JSON list of
// finding texts.
func FindingIDs(raw json.RawMessage) []string {
	var texts []string
	_ = json.Unmarshal(raw, &texts)
	return TextIDs(texts)
}

// FindingList is the texts of raw, a JSON list of findings.
func FindingList(raw json.RawMessage) []string {
	var texts []string
	_ = json.Unmarshal(raw, &texts)
	return texts
}

// TextIDs are the sorted ids of texts, each once.
func TextIDs(texts []string) []string {
	var out []string
	for _, t := range texts {
		out = append(out, carddigest.FindingID(t))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// FactInt is case c's fact key as a number, 0 for none.
func FactInt(c cases.Case, key string) int {
	n, _ := sessionfacts.ToInt(c.Facts[key])
	return n
}

// FactStrings is the case's fact key as a list of strings, stored or read back
// from JSON.
func FactStrings(c cases.Case, key string) []string {
	var out []string
	switch raw := c.Facts[key].(type) {
	case []string:
		out = raw
	case []any:
		for _, x := range raw {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// caseInt is case c's fact key as a whole number, 0 for none.
func caseInt(c cases.Case, key string) int {
	switch n := c.Facts[key].(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

// PlanCase says case c is a plan's question or its confirmation.
func PlanCase(c cases.Case) bool {
	return c.Kind == casekinds.CasePlanQuestion || c.Kind == casekinds.CasePlanConfirmation
}

// PlanWait says the case is a plan's wait on its failed card.
func PlanWait(f cases.Facts) bool { return cases.PlanWaitCase(f.Case, f.Card) }

// PromiseFact is the promise one page of a plan's request asks about: its
// id, its words (PromiseOf), its kind, and its standing verdict with its
// evidence, or for a human promise what to look at.
type PromiseFact struct {
	ID, Promise, Kind, Verdict, Evidence string
}

// PromisesOpen are the promises request f asks about still open (OnOpen).
func PromisesOpen(f cases.Facts) []string { return FactStrings(f.Case, "open") }

// RunFact is the newest run of a plan's tests a human asked for: its
// outcome (asked, started, ran, cut, no_room), who asked, when it was
// written, and why a cut run stopped.
type RunFact struct {
	Outcome, By, Why string
	At               time.Time
}

// RunOf is the run a criteria gate run row e records, false for the
// factory's own gate.
func RunOf(e kernel.Event) (RunFact, bool) {
	by, _ := e.Detail["by"].(string)
	outcome, _ := e.Detail["outcome"].(string)
	why, _ := e.Detail["why"].(string)
	return RunFact{Outcome: outcome, By: by, Why: why, At: e.At}, by != ""
}

func RunOn(f cases.Facts) (RunFact, bool) {
	run, ok := f.Case.Facts["page_run"].(RunFact)
	return run, ok
}

// HoldoutFact is the extra promise one ask to keep or drop it names: its
// index among the round's, its claim, and its test's inputs and expected
// values. HoldoutFactOf builds it for every asker.
type HoldoutFact struct {
	Idx                     int
	Claim, Inputs, Expected string
}

// HoldoutFactOf is hold-out p's fact.
func HoldoutFactOf(p gateresults.PlanProof) HoldoutFact {
	return HoldoutFact{Idx: p.Idx, Claim: p.Claim, Inputs: p.Inputs, Expected: p.Expected}
}

// Line is h as an agent's statement lists it, whole.
func (h HoldoutFact) Line() string {
	return fmt.Sprintf("- holdout %d: %s\n  inputs: %s\n  expected: %s", h.Idx, h.Claim, h.Inputs, h.Expected)
}

// PlanFacts are what a plan's question and confirmation name of the plan:
// its outcome, its cards' titles, its promises, the cards it takes off
// main with the planner's reasons, how many extra promises wait, and how
// many questions beside the confirmation hold no answer that keeps the
// plan as filed (PlanQuestion.AsFiled): theirs go to the next planner
// round.
type PlanFacts struct {
	Outcome         string
	Cards, Promises []string
	// Stage and Stages are the place of the stage the plan cuts and the
	// count of its stages, 0 for a plan of one stage
	Stage, Stages        int
	OffMain, OffMainWhys []string
	HoldoutsOpen, Asks   int
	Round                PlanRound
	// Intent is the intent check's label on the revision's confirmation,
	// and Change the change lines it asks to keep when the label is not
	// inside or none came.
	Intent string
	Change []string
	// NotDone is what of the ask the replan left undone, the planner's words.
	NotDone string
}

// PlanRound is the planner round that wrote a plan's revision, from the
// plan's ledger: its sessions, their time and the plan's money in it.
type PlanRound struct {
	Revision, Sessions int
	Time               time.Duration
	EUR                float64
}

// AsFiledEffect is what an answer that keeps a plan's revision as filed
// does.
const AsFiledEffect = "The plan stays as filed."

// BackEffect is what an answer that changes a plan's revision does: the
// plan goes back to the planner, with the answer's words where it has
// them.
func BackEffect(with string) string {
	return "The plan goes back to the planner" + with + "."
}

// RoundCost is what the planner run that wrote r's revision cost, ""
// when the ledger holds no session of it.
func RoundCost(r PlanRound) string {
	if r.Sessions == 0 {
		return ""
	}
	return fmt.Sprintf("the planner run that wrote revision %d took %s, %s and %s EUR", r.Revision,
		textutil.Plural(r.Sessions, "session", "sessions"), cases.MinutesWord(r.Time), textutil.EUR(r.EUR))
}

// AnotherRound is BackEffect with what the planner run that wrote the
// revision cost (RoundCost), for an answer that stands alone.
func AnotherRound(r PlanRound, with string) string {
	if cost := RoundCost(r); cost != "" {
		return "The plan goes back to the planner" + with + "; " + cost + "."
	}
	return BackEffect(with)
}

// ChoiceEffect is the effect of choice on a plan's question: the
// planner's line of what it changes, then AsFiledEffect for the choice the
// revision was planned on, BackEffect for any other. The cost of the run
// stands once beside the choices.
func ChoiceEffect(change string, recommended bool) string {
	end := BackEffect("")
	if recommended {
		end = AsFiledEffect
	}
	if change = strings.TrimSpace(change); change == "" {
		return end
	}
	return cases.EndSentence(change) + " " + end
}

func PromiseOnFacts(f cases.Facts) (PromiseFact, bool) { return PromiseOn(f.Case) }

func HoldoutOnFacts(f cases.Facts) (HoldoutFact, bool) { return HoldoutOn(f.Case) }

// PromiseOn is the promise page c asks about, false for a case no page made.
func PromiseOn(c cases.Case) (PromiseFact, bool) {
	p, ok := c.Facts["page_promise"].(PromiseFact)
	return p, ok
}

// HoldoutOn is the extra promise page c asks about, false for a case no
// page made.
func HoldoutOn(c cases.Case) (HoldoutFact, bool) {
	h, ok := c.Facts["page_holdout"].(HoldoutFact)
	return h, ok
}

func PlanOn(f cases.Facts) (PlanFacts, bool) {
	p, ok := f.Case.Facts["page_plan"].(PlanFacts)
	return p, ok
}

// GateKind: a test checks a promise of kind.
func GateKind(kind string) bool {
	return kind == plans.CriterionTest || kind == plans.CriterionInvariant
}

// DropsNone says the close of the held plan on f drops no promise: the
// last run of its tests on main met every open one.
func DropsNone(f cases.Facts) bool {
	met := len(FactStrings(f.Case, "met_on_main"))
	return met > 0 && met == len(FactStrings(f.Case, "open"))
}

// The states of a promise on its page (promiseState).
const (
	StateJudged   = iota // a verdict stands: not met, by a test, a model or a human
	StateHuman           // a human's promise with no verdict yet
	StateNoTest          // no result, and no test exists for it, whatever a run did
	StateRunning         // a run of the tests a human asked for is on its way
	StateNoRoom          // that run found no room under the card's spend limit
	StateCut             // that run stopped before it finished
	StateRanPast         // that run ran and left it no result
	StateRunnable        // no result, and a run of the factory can check it
	StateGapOpen         // no result on a gap's page: the gate left none
)

// ResourceOf is the resource a request on the case asks for.
func ResourceOf(f cases.Facts) resourceFacts {
	var r resourceFacts
	if raw, err := json.Marshal(f.Case.Facts); err == nil {
		_ = json.Unmarshal(raw, &r)
	}
	return r
}

// resourceFacts are what a resource request's case holds of it.
type resourceFacts struct {
	ServerType     string  `json:"server_type"`
	Purpose        string  `json:"purpose"`
	LeaseMinutes   int     `json:"lease_minutes"`
	ReservationEUR float64 `json:"reservation_eur"`
}

// The statuses and gates and their meanings live in internal/manual, the
// one source the gateway's manual tool and the console's manual read too.
var (
	Statuses = manual.Statuses
)

func StatusMeaning(status string) string { return manual.StatusMeaning(status) }

func GateMeaning(gate string) string { return manual.GateMeaning(gate) }

// planStatusOrder is the order a plan's cards are counted in: done, then
// the live statuses in the reverse of their order in Statuses, then
// failed and closed.
var planStatusOrder = func() []string {
	live := slices.DeleteFunc(slices.Clone(Statuses), kernel.Final)
	slices.Reverse(live)
	return slices.Concat([]string{"done"}, live, []string{"failed", "closed"})
}()
