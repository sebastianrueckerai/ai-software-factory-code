package factoryd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// StepFindingAnswer is the timeline step of one answer to a review
// finding: the session's fixed or refuted, a check-in's or a rung's
// refutation, a human's overrule. The next review reads the answers its
// last round's findings got (FindingAnswers); an overrule ends a finding.
const StepFindingAnswer = "finding_answer"

// The answers a finding gets.
const (
	FindingFixed     = "fixed"
	FindingRefuted   = "refuted"
	FindingOverruled = "overruled"
)

// FindingAnswerStep is one finding_answer line: the finding by its id
// (carddigest.FindingID) and text, the answer, the evidence as it was
// cited and as code read it, the why, and who answered.
type FindingAnswerStep struct {
	Finding  string                  `json:"finding"`
	Text     string                  `json:"text"`
	Answer   string                  `json:"answer"`
	Evidence []answers.CheckEvidence `json:"evidence,omitempty"`
	Read     []string                `json:"read,omitempty"`
	Why      string                  `json:"why"`
	By       string                  `json:"by"`
	Session  string                  `json:"session,omitempty"`
}

// detail is the step's line as the timeline keeps it.
func (s FindingAnswerStep) detail() map[string]any {
	b, _ := json.Marshal(s)
	var d map[string]any
	_ = json.Unmarshal(b, &d)
	return d
}

// ReviewFindingsOf are the open review findings of a card's timeline, by
// id in the order the review raised them, with their texts: those of the
// newest model review that gave a verdict, less the ones a human
// overruled (OverruledFindings).
func ReviewFindingsOf(timeline []byte) (order []string, texts map[string]string) {
	var findings []string
	for _, line := range bytes.Split(timeline, []byte("\n")) {
		var l struct {
			Step     string   `json:"step"`
			Verdict  string   `json:"verdict"`
			Findings []string `json:"findings"`
		}
		if json.Unmarshal(line, &l) == nil && l.Step == "model_review" && l.Verdict != "" {
			findings = l.Findings
		}
	}
	overruled := OverruledFindings(timeline)
	texts = map[string]string{}
	for _, f := range findings {
		if id := carddigest.FindingID(f); !overruled[id] && texts[id] == "" {
			order, texts[id] = append(order, id), f
		}
	}
	return order, texts
}

// OverruledFindings are the ids of the findings a human overruled on a
// card's timeline, at any time: a human's word ends a finding outright,
// whatever review raises its words again.
func OverruledFindings(timeline []byte) map[string]bool {
	out := map[string]bool{}
	for _, line := range bytes.Split(timeline, []byte("\n")) {
		var l struct {
			Step    string `json:"step"`
			Finding string `json:"finding"`
			Answer  string `json:"answer"`
		}
		if json.Unmarshal(line, &l) == nil && l.Step == StepFindingAnswer && l.Answer == FindingOverruled {
			out[l.Finding] = true
		}
	}
	return out
}

// OpenOfCard is what the timeline tl of a card leaves open, a line each.
// reviews are the findings of the newest review with a verdict, which
// lists again what its head left open, less the ones a human overruled,
// each with an answer no review ruled on yet; or that none is open.
// stages are the other stages' newest findings, less those a later gate
// run settled (gateRow.settles); a session's stand until one pushes. notes are the newest check-in's reason and the newest handover,
// each with the sessions started since. The planner's own lines, after
// the card's switch to the plan track, are none of the card's.
func OpenOfCard(tl []byte) (reviews, stages, notes []string) {
	var st activityio.RunState
	stageMemoryOf(tl, &st)
	order, texts := ReviewFindingsOf(tl)
	answered := FindingAnswers(tl)
	for i, rv := range slices.Backward(st.Reviews) {
		if rv.Verdict == "" {
			continue
		}
		head := fmt.Sprintf("- round %d, %s: ", i+1, rv.Verdict)
		for _, id := range order {
			f := texts[id]
			if slices.ContainsFunc(st.Reviews, func(r gateresults.Review) bool { _, ok := r.Adjudicated[f]; return ok }) {
				continue
			}
			if a := answered[id]; len(a) > 0 {
				f += fmt.Sprintf(" (answered as %s since, and no review ruled on that: %s)", a[len(a)-1].Answer, a[len(a)-1].Why)
			}
			reviews = append(reviews, head+f)
		}
		if len(reviews) == 0 {
			rest := "no finding is open"
			if rv.Verdict == "concerns" && len(rv.Findings)+len(rv.Dropped) == 0 {
				rest = rv.Summary
			}
			reviews = []string{head + rest}
		}
		break
	}
	type standing struct {
		gate  string
		lines []string
	}
	var open []standing
	settle := func(gate string) {
		open = slices.DeleteFunc(open, func(s standing) bool { return s.gate == gate })
	}
	type note struct {
		text  string
		since int
	}
	var checkin, handover note
	for line := range bytes.SplitSeq(tl, []byte("\n")) {
		var s struct {
			Step, Stage, Reason, Handover string
			Round, Attempt                int
			gateRow
		}
		if json.Unmarshal(line, &s) != nil {
			continue
		}
		if s.Step == stepToPlan {
			break
		}
		switch s.Step {
		case "stage_findings":
			gate := s.Stage
			if s.Attempt > 0 {
				gate = gateresults.GateSession
			}
			if gate == policy.StageReview {
				continue
			}
			settle(gate)
			var lines []string
			for _, f := range s.Findings {
				lines = append(lines, "- "+activityio.HistoryLine(s.Stage, s.Round, s.Attempt, fmt.Sprint(f)))
			}
			open = append(open, standing{gate, lines})
		case "checkin":
			if s.Reason != "" {
				checkin = note{text: s.Reason}
			}
		case "handover":
			if s.Handover != "" {
				handover = note{text: s.Handover}
			}
		case "session_start":
			checkin.since++
			handover.since++
		default:
			for _, stage := range s.settles(s.Step) {
				settle(stage)
			}
		}
	}
	for _, s := range open {
		stages = append(stages, s.lines...)
	}
	for _, n := range []struct {
		kind string
		note
	}{{"check-in", checkin}, {"handover", handover}} {
		if n.text == "" {
			continue
		}
		if n.since > 0 {
			n.kind += ", " + textutil.Plural(n.since, "session", "sessions") + " started since"
		}
		notes = append(notes, "- "+n.kind+": "+n.text)
	}
	return reviews, stages, notes
}

// gateRow is what a gate's or a session's timeline line says of its end.
type gateRow struct {
	State, Outcome           string
	Findings, Cheats, Images []any
	Migrations               []string
	Exit                     *int
	NotReproduced            string `json:"not_reproduced"`
	StartFailed              any    `json:"start_failed"`
	Skipped, Escalate        any
}

// settles are the stages whose open findings the line of step ends: those
// whose gate it says ran and found nothing.
func (g gateRow) settles(step string) []string {
	if g.StartFailed != nil || g.Skipped != nil || g.Escalate != nil {
		return nil
	}
	switch step {
	case "checks":
		if g.State == string(activityio.ChecksSuccess) {
			return []string{policy.StageChecks}
		}
	case "gate_reproduction":
		if g.Exit != nil && *g.Exit == 0 || g.Exit == nil && g.NotReproduced != "" {
			return []string{policy.StageReproduction}
		}
	case "gate_policy":
		var out []string
		if g.Outcome != policy.OutcomeForbidden && len(g.Cheats)+len(g.Images) == 0 {
			out = append(out, policy.StagePolicy)
		}
		if len(g.Migrations) == 0 {
			out = append(out, policy.StageMigration)
		}
		return out
	case "gate_criteria":
		if len(g.Findings) == 0 {
			return []string{gateresults.GateCriteria}
		}
	case "session_end":
		if g.Outcome == string(activityio.OutcomePushed) {
			return []string{gateresults.GateSession}
		}
	}
	return nil
}

// labelledFindings are a session's findings as its brief lists them, each
// open review finding with its id in brackets before it.
func labelledFindings(findings []string, open map[string]string) []string {
	out := slices.Clone(findings)
	for i, f := range out {
		if id := carddigest.FindingID(f); open[id] == f {
			out[i] = "[" + id + "] " + f
		}
	}
	return out
}

// FindingAnswers are the answers the open review findings got since the
// newest model review that gave a verdict, by finding id, oldest first:
// the next review's evidence on its last round's findings.
func FindingAnswers(timeline []byte) map[string][]FindingAnswerStep {
	out := map[string][]FindingAnswerStep{}
	for _, line := range bytes.Split(timeline, []byte("\n")) {
		var l struct {
			Step    string `json:"step"`
			Verdict string `json:"verdict"`
			FindingAnswerStep
		}
		if json.Unmarshal(line, &l) != nil {
			continue
		}
		switch {
		case l.Step == "model_review" && l.Verdict != "":
			out = map[string][]FindingAnswerStep{}
		case l.Step == StepFindingAnswer:
			out[l.Finding] = append(out[l.Finding], l.FindingAnswerStep)
		}
	}
	return out
}

// unansweredRefusal is the refusal of a session's hand-in while an open
// review finding of the card's timeline has no answer since the review
// that raised it: each such finding by its id, and the call that answers
// it. "" when every open finding has an answer, or none stands.
func unansweredRefusal(timeline []byte) string {
	order, texts := ReviewFindingsOf(timeline)
	answered := FindingAnswers(timeline)
	var lines []string
	for _, id := range order {
		if len(answered[id]) == 0 {
			lines = append(lines, "- ["+id+"] "+textutil.Truncate(texts[id], 200))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "The review findings below have no answer, and the next review reads only the answers. Call " + policy.ToolAnswerFinding + " for each:\n" + strings.Join(lines, "\n")
}

// HandInHandler is POST /internal/hand-in, the gateway's read for GET
// /worker/hand-in: {"text"}, the refusal of the hand-in of the body's
// task_id's session (unansweredRefusal), "" for none.
func HandInHandler(objects interface {
	Get(ctx context.Context, key string) ([]byte, error)
}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TaskID string `json:"task_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || in.TaskID == "" {
			http.Error(w, "the body names no task_id", http.StatusBadRequest)
			return
		}
		tl, err := objects.Get(r.Context(), "sessions/"+in.TaskID+"/timeline.jsonl")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"text": unansweredRefusal(tl)}) // #nosec G104 -- best-effort response write
	}
}

// refutationsField is the optional refutations of a check-in's or a rung's
// answer: the one place its description and its shape are written.
type refutationsField struct {
	Refutations []answers.Refutation `json:"refutations,omitempty" desc:"your word that an open review finding is wrong, shown by evidence. The review rules on it"`
}

// RefutationsProperty is the refutations property of the answer schemas:
// the check-in's, rung 1's and the project agent's answer on a case.
var RefutationsProperty = prompts.AnswerTool(reflect.TypeFor[refutationsField]()).Parameters["properties"].(map[string]any)["refutations"]

// storeRefutations puts the refutations a check-in or a rung answered on
// the card's timeline, each a finding_answer step by by, in session when
// a check-in gave them, for the next review to judge.
func storeRefutations(ctx context.Context, tl *Timeline, taskID, by, session string, steps []FindingAnswerStep) error {
	for _, step := range steps {
		step.By, step.Session = by, session
		if err := tl.Append(ctx, taskID, StepFindingAnswer, step.detail()); err != nil {
			return err
		}
	}
	return nil
}

// openReviewFindings are the open review findings of a case's facts by id,
// with their texts, as a rung's refutation names them.
func openReviewFindings(f cases.CaseFacts) map[string]string {
	open := make(map[string]string, len(f.ReviewFindings))
	for _, id := range f.ReviewFindings {
		open[id] = f.FindingTexts[id]
	}
	return open
}

// actRefutations reads the refutations of the answer in on case c of card
// t on the case's tools, as rung 1's are read, and stores them by the
// answer's author: the actions they add to the answer's step, or the
// refusal that names what a readable one holds. Rung 1 files its own.
func (r *ladder) actRefutations(ctx context.Context, t kernel.Task, repo kernel.Repo, c cases.Case, f cases.CaseFacts, in ActInput) ([]cases.CaseAction, error) {
	if in.Rung < 2 {
		return nil, ErrActRefused("Refutations come with the project agent's or a human's answer: rung 1 files its own.")
	}
	tools := &CaseTools{r: r, t: t, c: c, f: f, repo: repo}
	defer tools.close()
	steps, refused := readRefutations(ctx, tools, r.scrub, openReviewFindings(f), in.Refutations)
	if len(refused) > 0 {
		return nil, agentRefused(strings.Join(refused, " "))
	}
	if err := storeRefutations(ctx, r.timeline, t.ID, in.By, "", steps); err != nil {
		return nil, err
	}
	return r.refutationDid(steps), nil
}

// refutedAnswer is a refutation as the finding answer it files.
func refutedAnswer(r answers.Refutation) answers.FindingAnswer {
	return answers.FindingAnswer{Finding: r.Finding, Answer: FindingRefuted, Evidence: r.Evidence, Why: r.Why}
}

// readRefutations reads the evidence of each refutation a check-in or a
// rung answered on tools: the steps to store, or the refusals, which name
// the field the refutations stand in.
func readRefutations(ctx context.Context, tools podTools, scrub func(string) string, open map[string]string, refutations []answers.Refutation) ([]FindingAnswerStep, []string) {
	var steps []FindingAnswerStep
	var refused []string
	for _, r := range refutations {
		step, faults := ReadFindingAnswer(ctx, tools, scrub, "refutations", "the statement", open, refutedAnswer(r))
		steps, refused = append(steps, step), append(refused, faults...)
	}
	if len(refused) > 0 {
		return nil, refused
	}
	return steps, nil
}

// ReadFindingAnswer checks a's answer to one of the open review findings
// and reads its evidence on tools, keeping what code read: the step to
// store, or the refusals that name what a readable answer holds. tool
// names the filing the refusals open with, and where the open findings
// stand with their ids named before them.
func ReadFindingAnswer(ctx context.Context, tools podTools, scrub func(string) string, tool, where string, open map[string]string, a answers.FindingAnswer) (FindingAnswerStep, []string) {
	text, ok := open[a.Finding]
	if !ok {
		ids := slices.Sorted(func(yield func(string) bool) {
			for id := range open {
				if !yield(id) {
					return
				}
			}
		})
		if len(ids) == 0 {
			return FindingAnswerStep{}, []string{tool + ": this card has no open review finding to answer. Carry on with the card."}
		}
		return FindingAnswerStep{}, []string{fmt.Sprintf("%s: %q is the id of no open review finding of this card. The open ones are %s, each named before its finding in %s.", tool, a.Finding, textutil.AndList(ids), where)}
	}
	var refused []string
	switch {
	case a.Answer != FindingFixed && a.Answer != FindingRefuted:
		refused = append(refused, fmt.Sprintf("%s: `answer` is %q. It is fixed, when your change addresses the finding, or refuted, when the finding is wrong.", tool, a.Answer))
	case a.Answer == FindingRefuted && len(a.Evidence) == 0:
		refused = append(refused, tool+": a refutation carries the evidence that shows the finding wrong, one to three items. "+evidenceKindsText)
	case len(a.Evidence) > answers.MaxFindingEvidence:
		refused = append(refused, fmt.Sprintf("%s: %d evidences; give at most %d, the ones that show it.", tool, len(a.Evidence), answers.MaxFindingEvidence))
	}
	if strings.TrimSpace(a.Why) == "" {
		how := "how your change addresses the finding, or how the evidence shows it wrong"
		if a.Answer == FindingRefuted {
			how = "how the evidence shows it wrong"
		}
		refused = append(refused, tool+": `why` is empty. Say in one or two sentences "+how+".")
	}
	if len(refused) > 0 {
		return FindingAnswerStep{}, refused
	}
	step := FindingAnswerStep{Finding: a.Finding, Text: text, Answer: a.Answer, Evidence: a.Evidence, Why: strings.TrimSpace(a.Why)}
	for i, e := range a.Evidence {
		if fault := e.Fault(); fault != "" {
			refused = append(refused, fmt.Sprintf("%s: evidence %d: %s %s", tool, i+1, fault, evidenceKindsText))
			continue
		}
		read, err := readEvidence(ctx, tools, scrub, e)
		if err != nil {
			refused = append(refused, fmt.Sprintf("%s: evidence %d: %s", tool, i+1, err))
			continue
		}
		step.Read = append(step.Read, read)
	}
	if len(refused) > 0 {
		return FindingAnswerStep{}, refused
	}
	return step, nil
}

// fileFindingAnswer stores a running session's answer_finding filing on
// its card's timeline, its evidence read in the session's pod and record.
func (r *session) fileFindingAnswer(ctx context.Context, t kernel.Task, raw json.RawMessage) ([]string, error) {
	const tool = policy.ToolAnswerFinding
	var a answers.FindingAnswer
	if found := decodeFiling(tool, raw, &a); found != nil {
		return found, nil
	}
	r.liveMu.Lock()
	ls, live := r.live[t.ID]
	r.liveMu.Unlock()
	if !live || ls.worker.record == nil {
		return []string{tool + ": no session of this card runs here to read the evidence in: call it again in a moment"}, nil
	}
	tl, err := r.objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return nil, err
	}
	_, open := ReviewFindingsOf(tl)
	tools := &runnerTools{r: r, taskID: t.ID, ns: ls.worker.ns, pod: ls.worker.pod, token: ls.worker.token, head: ls.worker.head,
		parent: ls.worker.record(), ask: &gateresults.CheckInAsk{ParentSession: ls.worker.session}}
	step, refused := ReadFindingAnswer(ctx, tools, r.scrub, tool, "your brief", open, a)
	if len(refused) > 0 {
		return refused, nil
	}
	step.By, step.Session = gateresults.ByAgent, ls.worker.session
	return nil, r.timeline.Append(ctx, t.ID, StepFindingAnswer, step.detail())
}

// lateFindings are the follow-ups of the review rounds on timeline that
// could hold only what a fix changed, each once: faults of code that an
// earlier round had read, which held no merge.
func lateFindings(timeline []byte) []string {
	var out []string
	for line := range bytes.SplitSeq(timeline, []byte("\n")) {
		var s struct {
			Step      string   `json:"step"`
			Since     string   `json:"since"`
			FollowUps []string `json:"follow_ups"`
		}
		if json.Unmarshal(line, &s) != nil || s.Step != "model_review" || s.Since == "" {
			continue
		}
		for _, f := range s.FollowUps {
			if f = textutil.OneLine(sanitize.Inbound(f)); f != "" && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// lateFindingsID is the id of the card that lists merged card id's late
// findings.
func lateFindingsID(id string) string {
	sum := sha256.Sum256([]byte("late findings " + id))
	return "t-" + hex.EncodeToString(sum[:6])
}

// lateFindingsMarker marks the issue of that card, so a filing that stopped
// between the issue and its row finds it again.
func lateFindingsMarker(id string) string {
	return fmt.Sprintf("<!-- factoryd late findings of %s -->", id)
}

// stepLateFindings opens the timeline of a card of late findings and names
// the merged card they are of.
const stepLateFindings = "late_findings"

// carryLateFindings marks card to, which goes on for card from, as a card
// of late findings when from is one.
func (tl *Timeline) carryLateFindings(ctx context.Context, from, to string) error {
	of, err := tl.Objects.Get(ctx, "sessions/"+from+"/timeline.jsonl")
	if err != nil {
		return fmt.Errorf("the timeline of %s: %w", from, err)
	}
	step := alerts.LastStep(of, stepLateFindings)
	if len(step) == 0 {
		return nil
	}
	if _, err := tl.AppendOnce(ctx, to, stepLateFindings, map[string]any{"of": step["of"]}); err != nil {
		return fmt.Errorf("record %s: %w", stepLateFindings, err)
	}
	return nil
}

// lateFindingsProject is the project that takes a card of card t's late
// findings, timeline t's; false for a project with no direct track, and for
// a t that is such a card itself, so one follows a merge and no second.
func lateFindingsProject(ctx context.Context, store interface {
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
}, t kernel.Task, timeline []byte) (kernel.Project, bool, error) {
	if len(alerts.LastStep(timeline, stepLateFindings)) > 0 {
		return kernel.Project{}, false, nil
	}
	p, ok, err := store.ProjectByRepository(ctx, t.Repository)
	if err != nil {
		return kernel.Project{}, false, err
	}
	_, tracked := plans.TrackClass(p, policy.TrackDirect)
	return p, ok && tracked, nil
}

// fileLateFindings files one direct card in merged card t's project that
// lists its late findings (lateFindings), none for none and where the
// project takes none (lateFindingsProject) or t is a canary card; a retry
// files none twice.
func (r *flow) fileLateFindings(ctx context.Context, t kernel.Task) error {
	if t.Source == kernel.SourceCanary {
		return nil
	}
	tl, err := r.objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return fmt.Errorf("the timeline of %s: %w", t.ID, err)
	}
	found := lateFindings(tl)
	if len(found) == 0 {
		return nil
	}
	p, takes, err := lateFindingsProject(ctx, r.store, t, tl)
	if err != nil || !takes {
		return err
	}
	id := lateFindingsID(t.ID)
	if _, ok, err := r.store.Task(ctx, id); err != nil || ok {
		return err
	}
	b := lateFindingsBrief(t, found)
	card, err := plans.FileEntry(p, kernel.Task{ID: id, RiskClass: "standard", Source: kernel.SourceRework, Objective: alerts.IssueObjective(b.Title, b.Body),
		BudgetEUR: policy.CardBudget(r.cfg.Policy().Document.Budget, p.Budget, policy.TrackDirect, 0)})
	if err != nil {
		return err
	}
	marker := lateFindingsMarker(t.ID)
	all, err := r.forgejo.Issues(ctx, p.Repo().Owner, p.Repo().Name)
	if err != nil {
		return fmt.Errorf("search the issues: %w", err)
	}
	var stranded int64
	for _, is := range all {
		if is.Poster.UserName != r.forgejo.BotUser || !strings.Contains(is.Body, marker) {
			continue
		}
		// a row the store refused closed its issue
		closed, err := r.forgejo.IssueClosed(ctx, p.Repo().Owner, p.Repo().Name, is.Index)
		if err != nil {
			return err
		}
		if !closed {
			stranded = is.Index
		}
	}
	if _, err := r.timeline.AppendOnce(ctx, id, stepLateFindings, map[string]any{"of": t.ID}); err != nil {
		return fmt.Errorf("record %s: %w", stepLateFindings, err)
	}
	b.Body += "\n" + marker
	_, _, err = fileStarted(brief.WithoutTry(ctx), r.store, r.forgejo, r.cfg.Workflows, r.timeline, p, b, []string{"bug"}, card, stranded)
	return err
}

// lateFindingsBrief is the brief of the card that lists found, merged card
// t's late findings.
func lateFindingsBrief(t kernel.Task, found []string) brief.Text {
	return brief.Text{
		Title:   fmt.Sprintf("Fix the faults that a later review of #%d found", t.PRNumber),
		Why:     "A later review found these faults in code that is on main now.",
		Summary: fmt.Sprintf("It checks %s against main and fixes each one that stands. A fix comes with a test where a test can show the fault.", textutil.Plural(len(found), "review finding", "review findings")),
		Body: fmt.Sprintf("Pull request #%d is merged. It got more than one model review. A later review found the faults below in code that an earlier one had read, so they did not hold the merge.\n\n"+
			"Your goal: main holds none of these faults.\n\n"+
			"1. Check each finding against the code on main. A finding can be wrong, or a later commit has fixed it.\n"+
			"2. Fix each one that stands. Add a test that fails without the fix, where a test can show it.\n"+
			"3. If no finding stands, call `request_close` with your evidence for each.\n"+
			"4. In your last message, say of each finding whether you fixed it or why it does not stand.\n\n"+
			"## Findings\n\n- %s\n", t.PRNumber, strings.Join(found, "\n- ")),
	}
}
