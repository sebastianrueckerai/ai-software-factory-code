package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os/exec"
	pathpkg "path"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// humanOnlyReasons are the reason kinds of a check-in's hand to the human
// that no rung decides; a goal conflict only below full auto, where the
// project agent decides it.
var humanOnlyReasons = map[string]string{
	sessionfacts.CheckGoalConflict: "the check-in names a goal conflict",
	sessionfacts.CheckAccess:       "the card needs access the factory lacks",
}

// humanOnly says whether case c skips the rungs' decision, and why in
// words: a kind rung 2 only analyses, or a fact only a human decides on.
func humanOnly(c cases.Case, f cases.CaseFacts) (bool, string) {
	if row := cases.KindRow(c.Kind); row.Rung2 == cases.Rung2Analyses {
		return true, row.Rung2Why
	}
	switch c.Kind {
	case casekinds.CaseCheckinHuman:
		kind, _ := c.Facts["reason_kind"].(string)
		if kind == sessionfacts.CheckOutside && f.RerunOnHead {
			return true, "the head's red checks ran again once and failed again, so the cause outside the repository is a human's to fix"
		}
		if kind == sessionfacts.CheckGoalConflict && f.Autonomy == policy.AutonomyFullAuto {
			return false, ""
		}
		why, ok := humanOnlyReasons[kind]
		return ok, why
	case casekinds.CaseMonitorFlag:
		if c.Facts["flag"] == "faced_unjudged" {
			return true, "only a commit fixes the door"
		}
	case casekinds.CaseBudgetFloor:
		if slices.Contains(f.Partial, "pool") {
			return true, "the pool could not be read, so the card's need of money cannot be weighed against it"
		}
		// the board's room on the live facts, whatever the case stored,
		// weighed as Act weighs rung 2's answer
		if room := cases.RoomFor(f, 1, true); cases.DrawWithin(f, 2, room) != "" {
			return true, fmt.Sprintf("a room of 1 session's worth draws %s from the pool, which holds %s", drawWords(room.Draw()), drawText(f.PoolLeft))
		}
	}
	return false, ""
}

// rungRefusal is why rung may take no action on case c at facts f: rung
// 2 on a case it only analyses (humanOnly), "" otherwise. The rung's
// statement, its offers on the climb and Act all read it.
func rungRefusal(c cases.Case, f cases.CaseFacts, rung int) string {
	if human, why := humanOnly(c, f); human && rung == 2 {
		return fmt.Sprintf("This ask is the human's by its kind (%s): hand it up with `hand_up`, your analysis and the answer you suggest.", why)
	}
	return ""
}

const stepCut = 300

// RungStatement is what a rung receives for case c, built by code: the
// problem, the money, the digest, the plan, the earlier steps and the
// actions of rung with the refusals of those it may not take.
func (r *ladder) RungStatement(c cases.Case, f cases.CaseFacts, digest string, steps []cases.CaseStep, rung int) string {
	return r.statementOf(c, f, digest, steps, rung, nil)
}

// statementOf is RungStatement, with the ask's own choices in place of the
// action table when choices is not nil: a case whose answer is one of its
// ask's choices, not an action of the card's.
func (r *ladder) statementOf(c cases.Case, f cases.CaseFacts, digest string, steps []cases.CaseStep, rung int, choices []cases.QuestionChoice) string {
	f.AtCase(c)
	cut := func(s string) string { return textutil.Truncate(r.Scrub.String(s), stepCut) }
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line("%s", r.Scrub.String(c.Problem))
	if f.Flag == "opened_proof_red_twice" {
		_, missing := cardfaces.RedTwice(cases.Facts{Case: c})
		for _, m := range missing {
			line("On two versions: %s", r.Scrub.String(m))
		}
	}
	if f.MergeConflict != "" {
		line("The pull request does not merge into main: %s. Neither reverify nor route_approval clears it: %s, or the card closes as superseded.",
			cut(f.MergeConflict), cases.ConflictFit(f))
	} else if opened, _ := c.Facts["merge_conflict"].(string); opened != "" && f.PROpen && !slices.Contains(f.Partial, cases.PartialTimeline) {
		line("The merge conflict standing when this case opened no longer stands: the pull request's head moved since.")
	}
	if why, _ := c.Facts["closed_why"].(string); why != "" {
		line("The dependency was closed: %s", cut(why))
	}
	if at, note := earlierNote(c); at != "" {
		line(ReturnedAlert+" A note closed an earlier case of it on %s: %s", at, textutil.Truncate(textutil.OneLine(r.Scrub.String(note)), 1200))
	}
	if judged, _ := c.Facts["judgment"].(string); judged != "" {
		line("%s", r.Scrub.String(judged))
	}
	if c.Kind == casekinds.CaseRollHeld {
		rollHeldLines(c, line)
	}
	// the board's figures: a session's worth on this card, and the money a room of 1 adds
	est, room := cases.SessionEstimate(f), cases.RoomFor(f, 1, true)
	var need string
	if room.EUR > 0 {
		need = fmt.Sprintf("; a room of 1 session's worth needs %s EUR more", textutil.EUR(room.EUR))
	}
	line("Money: budget %s, spent %s, left %s EUR, ceiling %s EUR; card draw left %s; pool left %s; the project has %s EUR left this month; a session's worth is about %s and %s EUR%s.",
		textutil.EUR(f.BudgetEUR), textutil.EUR(f.SpentEUR), textutil.EUR(f.LeftEUR), textutil.EUR(f.CeilingEUR), drawText(f.CardDrawLeft), drawText(f.PoolLeft),
		textutil.EUR(max(0, f.MonthLeftEUR)), cases.MinutesWord(est.Time), textutil.EUR(est.EUR), need)
	line("%s", r.Scrub.String(digest))
	if d := f.Death; d != nil && d.Rule == kube.RuleMemoryLimit {
		line("The sandbox killed the last session for its memory (%s, exit code %d) while it ran: %s", cut(d.Reason), d.ExitCode, cut(d.LastCommand))
	} else if d != nil && d.Class != kube.DeathUnknown {
		line("%s", lastSessionEnded(*d, cut))
	}
	if len(f.Findings) > 0 {
		line("Findings on the head:")
		for _, id := range findingsInOrder(f) {
			mark := ""
			if slices.Contains(f.ReviewFindings, id) {
				mark = " (review)"
			}
			line("- %s%s: %s", id, mark, cut(f.FindingTexts[id]))
		}
	}
	if len(f.FailedTests) > 0 {
		line("%s", r.Scrub.String(ChecksLog(f, 0)))
	}
	if len(f.HeadCommits) > 0 {
		line("Commits on the head after the newest session's push, oldest first:")
		for _, c := range f.HeadCommits {
			line("- %s", cut(c))
		}
	} else if slices.Contains(f.Partial, "head_commits") {
		line("The commits on the head could not be read.")
	}
	switch {
	case f.Plan == "":
		line("This card is in no plan.")
	case slices.Contains(f.Partial, "siblings"):
		line("The card's plan and its other cards could not be read.")
	default:
		line("Plan #%d %s, %s", f.PlanIssue, f.PlanName, f.PlanStatus)
		for _, s := range f.Siblings {
			line("#%d %s: %s", s.Issue, s.Key, s.Status)
		}
	}
	for _, s := range steps {
		line("Rung %d, %s: outcome %s, decision %s, grounds %s, found %s", s.Rung, cut(s.Actor), cut(s.Outcome), cut(s.Decision), cut(s.Grounds), cut(s.Found))
	}
	if choices != nil {
		line("The ask's choices:")
		for _, ch := range choices {
			line("- %s: %s", cut(ch.Value), cut(ch.Label))
		}
		return b.String()
	}
	if why := rungRefusal(c, f, rung); why != "" {
		line("No action is offered: %s", why)
		return b.String()
	}
	for _, a := range cases.Actions {
		if !a.Rungs[rung] {
			continue
		}
		fr := f.ForRung(rung)
		why := a.OfferRefusal(fr, rung)
		room, drawn := a.HandoverDraw(f, rung)
		switch {
		case why != "":
			line("- %s: not offered: %s", a.Name, why)
		case drawn:
			line("- %s, with a draw of 1 session's worth and money %t: the cap is reached", a.Name, room.Money)
		case a.Name == cases.ActSettle && f.Flag == "proof_cannot_pass" && len(f.Holdouts) > 0:
			line("- %s, which keeps every test that its `holdouts` lists, ends the ask and changes no test. The list must hold every test of this ask.", a.Name)
		case a.Name == cases.ActDropPromise:
			line("- %s, which takes the extra promises its `holdouts` lists off the plan for good, each with its test. The tests it does not list stay.", a.Name)
		case a.Name == cases.ActReturnTest:
			line("- %s, which sends the tests of the extra promises its `holdouts` lists back to the prover with your note, once for each test: "+
				"the prover writes it again and the review model judges it again. The tests it does not list stay.", a.Name)
		case a.Name == cases.ActExtend:
			if why := a.Refusal(fr, rung, cases.Resolution{Action: a.Name, Args: cases.Probe(a, fr).Args}); why != "" {
				line("- %s, with money false: with money true, %s", a.Name, why)
			} else {
				line("- %s", a.Name)
			}
		default:
			line("- %s", a.Name)
		}
	}
	return b.String()
}

// StatementOffers says statement, statementOf's, offers action: its line
// is the action alone, or the action with what it takes.
func StatementOffers(statement, action string) bool {
	for line := range strings.SplitSeq(statement, "\n") {
		if line == "- "+action || strings.HasPrefix(line, "- "+action+", ") {
			return true
		}
	}
	return false
}

// answersByChoices says case c is answered by one of its ask's choices:
// a human card's kinds and a plan's questions.
func answersByChoices(c cases.Case) bool {
	return cases.ChoiceKind(c.Kind) || planAsk(c)
}

// caseAsk is the newest question_asked of case c, read through the events
// the face reads its ask from; false when it has none.
func (r *ladder) CaseAsk(ctx context.Context, c cases.Case) (cases.CaseAsk, bool) {
	return CaseAskIn(ctx, r.store, c)
}

// CaseAskIn is case c's ask row among the asks events holds.
func CaseAskIn(ctx context.Context, events interface {
	TaskEventsOfKind(ctx context.Context, id, kind string, limit int) ([]kernel.Event, error)
}, c cases.Case) (cases.CaseAsk, bool) {
	rows, err := events.TaskEventsOfKind(ctx, c.TaskID, kernel.EventQuestionAsked, 50)
	if err != nil {
		log.Printf("case %d: its ask: %v", c.ID, err)
		return cases.CaseAsk{}, false
	}
	for _, e := range rows {
		if id, _ := sessionfacts.ToInt(e.Detail["case_id"]); int64(id) == c.ID {
			return cases.CaseAsk{At: e.At, Detail: e.Detail}, true
		}
	}
	return cases.CaseAsk{}, false
}

// rollHeldLines writes the held roll's plans, as the case's facts hold them,
// and the hold's start.
func rollHeldLines(c cases.Case, line func(string, ...any)) {
	var held []plans.HoldPlan
	if raw, err := json.Marshal(c.Facts["plans"]); err == nil {
		_ = json.Unmarshal(raw, &held)
	}
	if since, _ := c.Facts["held_since"].(string); since != "" {
		line("Production has been held since %s.", since)
	}
	for _, p := range held {
		waits := "waits for the plan to close"
		if len(p.WaitsOn) > 0 {
			on := make([]string, len(p.WaitsOn))
			for i, w := range p.WaitsOn {
				on[i] = fmt.Sprintf("#%d %s", w.Issue, w.Status)
			}
			waits = "waits on " + strings.Join(on, ", ")
		}
		line("Plan #%d: %d of %d cards merged; %s.", p.Issue, p.Merged, p.Total, waits)
	}
}

// findingsInOrder are f's finding ids in the order the gates raised them,
// the ids the order does not hold last.
func findingsInOrder(f cases.CaseFacts) []string {
	out := slices.Clone(f.FindingOrder)
	for _, id := range f.Findings {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return slices.DeleteFunc(out, func(id string) bool { return !slices.Contains(f.Findings, id) })
}

// failedLine is one failed test as a line of the checks log.
func failedLine(t gateresults.FailedTest) string {
	name := t.Test
	if name == "" {
		name = t.Job
	}
	if t.Package != "" {
		name += " (" + t.Package + ")"
	}
	return "- " + name + ": " + t.Kind
}

// ChecksLogCut is the most characters of the checks log a session's note
// carries.
const ChecksLogCut = 800

// ChecksLog lists the tests the red checks on f's head failed, cut at n
// characters (0 for no cut).
func ChecksLog(f cases.CaseFacts, n int) string {
	lines := []string{fmt.Sprintf("The checks on %s are red:", f.Head[:min(8, len(f.Head))])}
	for _, t := range f.FailedTests {
		lines = append(lines, failedLine(t))
	}
	out := strings.Join(lines, "\n")
	if n > 0 {
		return textutil.Truncate(out, n)
	}
	return out
}

// sessionActions are the actions that start a session, whose note the
// session reads.
var sessionActions = []string{cases.ActResume, cases.ActContinue, cases.ActHandover, cases.ActExtend}

// The parts of a session's note that code writes are bounded: at most
// leadFindings findings of leadFindingCut characters lead it, the checks
// log ends at checksLogCut and the death line at KillCut. The note of the
// answer, from whichever rung or the human, keeps the room that is left
// inside the run's cut of an answer at MaxAnswer (and is cut at the
// handover cap), so the code-written parts are never cut.
const (
	leadFindings   = 5
	leadFindingCut = 200
	KillCut        = 400
)

// handoverCap is the cap of a note that starts a session.
func (r *ladder) handoverCap() int {
	if r.cfg.Policy == nil {
		return policy.DefaultCheckinHandoverChars
	}
	return r.cfg.Policy().Document.Limits.CheckinHandoverCap()
}

// sessionParts are the parts of a session's note that code writes: those
// before the answer's note (a rung's kept findings, the first as the
// session's one job) and those after it (the red checks' log and how the
// last session's pod ended). Every finding of the facts is kept: the
// review rules on a refutation, not the rung. No model writes them. Both are empty for an action that starts no session.
func (r *ladder) sessionParts(f cases.CaseFacts, in ActInput) (before, after []string) {
	if !slices.Contains(sessionActions, in.Res.Action) {
		return nil, nil
	}
	if in.Rung == 1 || in.Rung == 2 {
		var kept []string
		for _, id := range findingsInOrder(f) {
			text := f.FindingTexts[id]
			if text == "" {
				continue
			}
			if len(kept) < leadFindings {
				kept = append(kept, textutil.Truncate(r.scrub(text), leadFindingCut))
			}
		}
		if len(kept) > 0 {
			lead := "Your one job: " + kept[0]
			if len(kept) > 1 {
				lead += "\nThen, in order:\n- " + strings.Join(kept[1:], "\n- ")
			}
			before = append(before, lead)
		}
	}
	if f.Checks == "red" && len(f.FailedTests) > 0 {
		after = append(after, r.scrub(ChecksLog(f, ChecksLogCut)))
	}
	if d := f.Death; d != nil && d.Rule == kube.RuleMemoryLimit {
		after = append(after, textutil.Truncate(r.scrub("The sandbox killed the last session for its memory while it ran: "+d.LastCommand), KillCut))
	} else if d != nil && d.Class != kube.DeathUnknown {
		after = append(after, textutil.Truncate(lastSessionEnded(*d, r.scrub), KillCut))
	}
	return before, after
}

// lastSessionEnded names how the last session ended, and the command it
// ran when one is known, passed through text.
func lastSessionEnded(d kube.DeathRecord, text func(string) string) string {
	if d.LastCommand == "" {
		return "The last session ended: " + d.Short() + "."
	}
	return "The last session ended: " + d.Short() + " while it ran: " + text(d.LastCommand)
}

// sessionNote is the note a session started by in.Res reads: the parts
// code writes before it, the answer's own note cut to the room those parts
// leave, then the parts after it.
func (r *ladder) sessionNote(f cases.CaseFacts, in ActInput) string {
	if !slices.Contains(sessionActions, in.Res.Action) {
		return in.Res.Note
	}
	before, after := r.sessionParts(f, in)
	if note := in.Res.Note; strings.TrimSpace(note) != "" {
		fixed := 2 * (len(before) + len(after))
		for _, p := range slices.Concat(before, after) {
			fixed += len(p)
		}
		room := activityio.MaxAnswer - fixed - len("…")
		before = append(before, textutil.Truncate(note, max(0, min(r.handoverCap(), room))))
	}
	return strings.Join(slices.Concat(before, after), "\n\n")
}

// caseEvidence are the tools rung 1 may call: the check-in's, without the
// ones that need the session's workspace.
func CaseEvidence() []CheckinTool {
	return append(slices.DeleteFunc(slices.Clone(CheckinTools), func(t CheckinTool) bool { return t.Name == "git_log" }),
		CheckinTool{Name: "manual", Description: "Learn about the factory you work in: the card flow, the card states, the gates and how a plan becomes a feature."})
}

// CaseTools answers rung 1's tools from factoryd's own reads: the card's
// records and the repository through the forge, with no pod.
type CaseTools struct {
	r    *ladder
	t    kernel.Task
	c    cases.Case
	f    cases.CaseFacts
	repo kernel.Repo

	once     sync.Once
	session  string
	record   []byte
	recErr   error
	checkout struct {
		once    sync.Once
		dir     string
		refs    []namedRef
		commits map[string]string // each ref's short commit, by its name
		cleanup func()
		err     error
	}
}

func (p *CaseTools) close() {
	if p.checkout.cleanup != nil {
		p.checkout.cleanup()
	}
}

// newestRecord is the card's newest session's record.
func (p *CaseTools) newestRecord(ctx context.Context) ([]byte, error) {
	p.once.Do(func() {
		sessions, err := p.r.store.RecentSessions(ctx, p.t.ID, time.Now().Add(time.Minute), 1)
		switch {
		case err != nil:
			p.recErr = err
		case len(sessions) == 0:
			p.recErr = errors.New("the card has no session record")
		default:
			p.session = sessions[0].ID
			p.record, p.recErr = p.r.objects.Get(ctx, "sessions/"+p.t.ID+"/"+p.session+".jsonl")
		}
	})
	return p.record, p.recErr
}

func (p *CaseTools) Tool(ctx context.Context, name string, args map[string]any) (string, bool, error) {
	out, err := p.read(ctx, name, args)
	if err != nil {
		return "", false, err
	}
	out, cut := worker.CutToolOutput(p.r.scrub(out))
	return out, cut, nil
}

func (p *CaseTools) read(ctx context.Context, name string, args map[string]any) (string, error) {
	switch name {
	case "transcript_search", "transcript_read":
		rec, err := p.newestRecord(ctx)
		if err != nil {
			return "", err
		}
		lines := recordLines(rec)
		if name == "transcript_read" {
			from, to := max(argInt(args["from"]), 1), min(argInt(args["to"]), len(lines))
			if from > to {
				return "", fmt.Errorf("the session's record holds %d lines", len(lines))
			}
			return strings.Join(lines[from-1:to], "\n"), nil
		}
		query, _ := args["query"].(string)
		var found []string
		for _, l := range lines {
			if query != "" && strings.Contains(l, query) {
				found = append(found, l)
			}
		}
		if len(found) == 0 {
			return fmt.Sprintf("no line of the record holds %q (the match is exact and case-sensitive)", query), nil
		}
		return strings.Join(found, "\n"), nil
	case "card_facts":
		d, err := p.r.CardDigest(ctx, p.t.ID)
		facts, _ := toJSON(p.f)
		return cardfaces.DigestText(p.r.Scrub, d, err) + "\n" + string(facts), nil
	case "card_step":
		return p.cardStep(ctx, argInt(args["step"]))
	case "cluster_facts":
		_, _ = p.newestRecord(ctx) // the newest session's ID stands whether or not its record read
		return cardClusterFacts(ctx, p.r.clusterFacts(), p.t.ID, p.session, args, time.Now())
	case "gates":
		events, err := p.r.store.TaskEvents(ctx, p.t.ID, 300)
		if err != nil {
			return "", err
		}
		var lines []string
		seen := map[string]bool{}
		for _, e := range events {
			if !slices.Contains([]string{kernel.EventGateHead, kernel.EventModelReview, kernel.EventGateAudit}, e.Kind) || seen[e.Kind] {
				continue
			}
			seen[e.Kind] = true
			b, _ := toJSON(e.Detail)
			lines = append(lines, fmt.Sprintf("%s at %s: %s", e.Kind, e.At.UTC().Format(time.RFC3339), b))
		}
		if len(lines) == 0 {
			return "no gate has judged the card yet", nil
		}
		return strings.Join(lines, "\n"), nil
	case "read_file":
		return p.readFile(ctx, args)
	case "grep":
		return p.grep(ctx, args)
	case "manual":
		return manual.Text(), nil
	case answers.EvidenceLineTool, answers.EvidenceAbsentTool, answers.EvidenceTextAbsentTool:
		return p.fileEvidence(ctx, name, args)
	case answers.EvidenceRecordTool:
		rec, err := p.newestRecord(ctx)
		if err != nil {
			return "", err
		}
		return recordRead(rec, args)
	case answers.EvidenceStepTool:
		return p.cardStep(ctx, argInt(args["step"]))
	case answers.EvidenceCheckTool:
		check, _ := args["check"].(string)
		return p.r.checkEvidence(ctx, p.t, p.f.Head, check)
	}
	return "", fmt.Errorf("%s is not a tool of this conversation", name)
}

// cardStep is step n of the card as card_step shows it, with the newest
// session's record as the step's transcript read.
func (p *CaseTools) cardStep(ctx context.Context, n int) (string, error) {
	return p.r.CardStep(ctx, p.t.ID, n, "card_facts", func(session string, _ int) string {
		if _, err := p.newestRecord(ctx); err == nil && session == p.session {
			return "transcript_read (the newest session's record)"
		}
		return ""
	})
}

// fileEvidence reads a verdict's file evidence in the checkout: a line of
// a file at a ref, a path absent at a ref, or a text in no file at a ref.
func (p *CaseTools) fileEvidence(ctx context.Context, name string, args map[string]any) (string, error) {
	if err := p.fetch(ctx); err != nil {
		return "", err
	}
	ref, _ := args["ref"].(string)
	i := slices.IndexFunc(p.checkout.refs, func(n namedRef) bool { return n.Name == ref })
	if i < 0 {
		return "", fmt.Errorf("ref %q is not searched here: use head or main", ref)
	}
	sha, err := forge.GitRun(ctx, p.checkout.dir, "", nil, grepLimits, "rev-parse", "--verify", p.checkout.refs[i].Rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("read the commit of %s: %w", ref, err)
	}
	at := worker.EvidenceRef{Name: ref, Sha: strings.TrimSpace(sha)}
	path, _ := args["path"].(string)
	switch name {
	case answers.EvidenceLineTool:
		n, _ := strconv.Atoi(fmt.Sprint(args["line"]))
		out, _, err := worker.EvidenceLineAt(ctx, p.evidenceGit, path, n, at)
		return out, err
	case answers.EvidenceAbsentTool:
		return worker.EvidenceAbsentAt(ctx, p.evidenceGit, path, at)
	default:
		text, _ := args["text"].(string)
		return worker.EvidenceTextAbsentAt(ctx, p.evidenceGit, path, text, at)
	}
}

// fetch brings the checkout of the head and main in, once.
func (p *CaseTools) fetch(ctx context.Context) error {
	p.checkout.once.Do(func() {
		var pr int64
		if p.f.PR > 0 && p.f.Head != "" {
			pr = p.f.PR
		}
		p.checkout.dir, p.checkout.refs, p.checkout.cleanup, p.checkout.err = CheckoutRefs(ctx, p.r.forgejo, p.repo, pr, p.f.Head)
		p.checkout.commits = map[string]string{}
		for _, n := range p.checkout.refs {
			if p.checkout.err != nil {
				return
			}
			var sha string
			sha, p.checkout.err = forge.GitRun(ctx, p.checkout.dir, "", nil, grepLimits, "rev-parse", n.Rev)
			p.checkout.commits[n.Name] = textutil.ShortSHA(strings.TrimSpace(sha))
		}
	})
	if p.checkout.err != nil {
		return fmt.Errorf("the repository could not be fetched: %w", p.checkout.err)
	}
	return nil
}

// evidenceGit is the checkout's git for the reads of a verdict's file
// evidence.
func (p *CaseTools) evidenceGit(ctx context.Context, args ...string) (string, int, error) {
	out, err := forge.GitRun(ctx, p.checkout.dir, "", nil, grepLimits, args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out, exit.ExitCode(), err
	}
	return out, 0, err
}

// readFile reads a file of the repository at the case's head, at main's
// head commit when the case has none, under a first line that names the
// path and the commit it read.
func (p *CaseTools) readFile(ctx context.Context, args map[string]any) (string, error) {
	raw, _ := args["path"].(string)
	path := pathpkg.Clean(strings.TrimPrefix(raw, "/workspace/"))
	if path == "." || path == ".." || strings.HasPrefix(path, "../") || strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("%q is no path inside the repository", raw)
	}
	name, ref := "head", p.f.Head
	if ref == "" {
		main, err := p.r.forgejo.BranchHeadSHA(ctx, p.repo.Owner, p.repo.Name, kernel.MainBranch)
		if err != nil {
			return "", fmt.Errorf("read the head of %s: %w", kernel.MainBranch, err)
		}
		name, ref = kernel.MainBranch, main
	}
	b, err := p.r.forgejo.FileAt(ctx, p.repo.Owner, p.repo.Name, ref, path)
	if err != nil {
		return "", fmt.Errorf("read %s at %s: %w", path, ref, err)
	}
	return fmt.Sprintf("%s at %s %s:\n%s", path, name, textutil.ShortSHA(ref), b), nil
}

// grep searches the checkout of the head and main, or of main alone for a
// case with no pull request, for a fixed string as a whole word, under a
// first line that names the commit of each ref it searched.
func (p *CaseTools) grep(ctx context.Context, args map[string]any) (string, error) {
	pattern, _ := args["pattern"].(string)
	if pattern == "" {
		return "", errors.New("grep needs a pattern")
	}
	ref, _ := args["ref"].(string)
	prefix, _ := args["path"].(string)
	if err := p.fetch(ctx); err != nil {
		return "", err
	}
	refs := p.checkout.refs
	if ref != "" {
		if refs = slices.DeleteFunc(slices.Clone(refs), func(n namedRef) bool { return n.Name != ref }); len(refs) == 0 {
			return "", fmt.Errorf("ref %q is not searched here: use head or main", ref)
		}
	}
	at := make([]string, len(refs))
	for i, n := range refs {
		at[i] = n.Name + " " + p.checkout.commits[n.Name]
	}
	lines := []string{"at " + textutil.AndList(at) + ":"}
	hits, err := gitGrep(ctx, p.checkout.dir, refs, pattern)
	if err != nil && !errors.Is(err, errNoMatch) {
		return "", err
	}
	for _, h := range hits {
		if strings.HasPrefix(h.Path, prefix) {
			lines = append(lines, fmt.Sprintf("%s:%s:%d:%s", h.Ref, h.Path, h.Line, h.Text))
		}
	}
	if len(lines) == 1 {
		lines = append(lines, "no match")
	}
	return strings.Join(lines, "\n"), nil
}

// rungResolution is the resolution answer a asks for: its decision with
// the arguments of the action's row, the draw as the room an extend gives
// or the room beside the decision.
func rungResolution(a RungAnswer) cases.Resolution {
	res := cases.Resolution{Action: a.Decision, Note: a.Note}
	switch {
	case a.Draw == nil:
	case a.Decision == cases.ActExtend:
		res.Args = map[string]any{"sessions": a.Draw.Sessions, "money": a.Draw.Money}
	default:
		res.Room = &cases.RoomAsk{Sessions: a.Draw.Sessions, Money: a.Draw.Money}
	}
	if a.Decision == cases.ActHandover {
		res.Args = map[string]any{"model": a.Model}
	}
	return res
}

// storeRungRefutations puts the refutations of a, rung 1's answer on case
// c, on the card's timeline for the next review to judge.
func (r *ladder) storeRungRefutations(ctx context.Context, c cases.Case, a RungAnswer) {
	if err := storeRefutations(ctx, r.timeline, c.TaskID, kernel.CheckinDecider, "", a.refuted); err != nil {
		log.Printf("case %d: rung 1's refutations: %v", c.ID, r.scrub(err.Error()))
	}
}

// refutationDid are refutations as steps' actions, by finding id.
func (r *ladder) refutationDid(refuted []FindingAnswerStep) []cases.CaseAction {
	var did []cases.CaseAction
	for _, step := range refuted {
		did = append(did, cases.CaseAction{Action: "refutation", Args: map[string]any{"id": step.Finding, "evidence": r.scrub(strings.Join(step.Read, "\n")), "why": r.scrub(step.Why)}})
	}
	return did
}

// answerFound is what an answer found: how it read the stop, and each
// refutation with its why and the evidence code read.
func (r *ladder) answerFound(a RungAnswer) string {
	parts := []string{"the stop reads as " + a.ReasonKind}
	for _, step := range a.refuted {
		parts = append(parts, "finding "+step.Finding+" refuted, "+r.scrub(step.Why)+": "+r.scrub(strings.Join(step.Read, "; ")))
	}
	return textutil.Truncate(r.scrub(strings.Join(parts, "; ")), 600)
}

// InProgress is the in-progress step of rung on steps, if any.
func InProgress(steps []cases.CaseStep, rung int) (cases.CaseStep, bool) {
	i := slices.IndexFunc(steps, func(s cases.CaseStep) bool { return s.Rung == rung && s.Outcome == cases.StepInProgress })
	if i < 0 {
		return cases.CaseStep{}, false
	}
	return steps[i], true
}

// rungWorks is the rung, 1 or 2, that holds the open case c with a step in
// progress, 0 for none.
func (r *ladder) rungWorks(ctx context.Context, c cases.Case) (int, error) {
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil || c.Status != cases.CaseOpen {
		return 0, err
	}
	for _, rung := range []int{1, 2} {
		if _, ok := InProgress(steps, rung); ok {
			return rung, nil
		}
	}
	return 0, nil
}

// startRung1 starts rung 1 on case c as a step in progress due after the
// rung's bound, and a goroutine that runs its conversation, once: a case
// that holds a step of rung 1 already starts none, and neither does a card
// whose cases hold limit steps of rung 1 (atLimit), nor one whose other
// case a rung works on (ErrCardRungHeld): the checks and the step are one
// write in the store.
func (r *ladder) startRung1(ctx context.Context, t kernel.Task, c cases.Case, limit int) (started, atLimit bool, err error) {
	lock, _ := r.caseLocks.LoadOrStore(c.ID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil || slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 1 }) {
		return false, false, err
	}
	due := time.Now().Add(r.cfg.Policy().WaitsOf(t.Repository).RungAnswer)
	id, atLimit, err := r.store.StartCardRung(ctx, t.ID, limit, cases.CaseStep{CaseID: c.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepInProgress, DueAt: &due})
	if err != nil || atLimit {
		return false, atLimit, err
	}
	r.rungs.Add(1)
	go func() {
		defer r.rungs.Done()
		ctx, cancel := r.rungContext(ctx)
		defer cancel()
		r.rung1(ctx, c.ID, id)
	}()
	return true, false, nil
}

// rungContext is ctx for a rung 1 conversation off its caller's path: it
// outlives ctx, and StopRungs or a pause of the work ends it.
func (r *ladder) rungContext(ctx context.Context) (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(metrics.Detached(ctx))
	stop := context.AfterFunc(r.rungStop, cancel)
	return c, func() { stop(); cancel() }
}

// StopRungs ends this factoryd's rung 1 conversations and waits up to wait
// for them to return. A conversation ended so starts no write, and its
// step stays in progress for the next factoryd, which runs it again once
// it holds the work lock (ResumeRungs): the shutdown stops them before it
// releases that lock, so no step has two runners.
func (r *ladder) StopRungs(wait time.Duration) {
	r.stopRungs()
	done := make(chan struct{})
	go func() {
		r.rungs.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
		log.Printf("stop rungs: rung work still runs after %s", wait)
	}
}

// ResumeRungs runs again every rung 1 conversation, the check-in's or the
// architect's, that a factoryd which stopped left in progress within its due on an open
// case, as store reads them (the ladder's store, RungOneSteps), each on
// its own step: the step is the count the card's limit of rung 1 runs
// reads, so the run counts once. Main runs it each time the work starts,
// under the work lock that one factoryd holds at a time, so no runner of
// this process or of another runs such a step yet.
func (r *ladder) ResumeRungs(ctx context.Context, store interface {
	RungOneSteps(ctx context.Context) ([]cases.CaseStep, error)
}) {
	steps, err := store.RungOneSteps(ctx)
	if err != nil {
		log.Printf("resume rung 1: %v", r.scrub(err.Error()))
		return
	}
	for _, st := range steps {
		run := r.rung1
		if st.Actor == kernel.ArchitectDecider {
			run = r.architect
		}
		log.Printf("case %d: rung 1's step %d runs again after a restart", st.CaseID, st.ID)
		r.rungs.Add(1)
		go func() {
			defer r.rungs.Done()
			ctx, cancel := r.rungContext(ctx)
			defer cancel()
			run(ctx, st.CaseID, st.ID)
		}()
	}
}

// rung1 runs rung 1's conversation on case caseID, whose step stepID is in
// progress, and carries out its answer through Act. Whatever does not
// resolve the case ends the step handed up and climbs.
func (r *ladder) rung1(ctx context.Context, caseID, stepID int64) {
	defer func() {
		if p := recover(); p != nil {
			r.rung1Panicked(ctx, caseID, stepID, fmt.Sprint(p), debug.Stack())
		}
	}()
	r.rung1Run(ctx, caseID, stepID)
}

// rung1Panicked logs a panic of rung 1's conversation, scrubbed, with its
// stack, and hands the case up with it named, the stack left to the log: a
// goroutine's panic would stop factoryd.
func (r *ladder) rung1Panicked(ctx context.Context, caseID, stepID int64, what string, stack []byte) {
	what = r.scrub(what)
	log.Printf("case %d: rung 1 panicked: %s\n%s", caseID, what, stack)
	defer func() {
		if p := recover(); p != nil {
			log.Printf("case %d: rung 1's hand-up after its panic panicked: %s", caseID, r.scrub(fmt.Sprint(p)))
		}
	}()
	c, err := r.store.CaseByID(ctx, caseID)
	if err != nil {
		return
	}
	t, _, err := r.Task(ctx, c.TaskID)
	if err != nil {
		return
	}
	r.rungUp(ctx, t, c, cases.CaseFacts{}, stepID, RungOutcome{}, "", "", "rung 1 stopped on an internal error: "+what, nil)
}

func (r *ladder) rung1Run(ctx context.Context, caseID, stepID int64) {
	c, err := r.store.CaseByID(ctx, caseID)
	if err != nil || c.Status != cases.CaseOpen {
		return
	}
	t, repo, err := r.Task(ctx, c.TaskID)
	if err != nil {
		log.Printf("case %d: rung 1 reads its card: %v", caseID, r.scrub(err.Error()))
		return
	}
	var f cases.CaseFacts
	read := ctx
	// a case that ends while the rung runs ends its conversation before
	// the next call, the call in flight let finish
	ctx = WithCallStop(ctx, func() string {
		if k, err := r.store.CaseByID(read, caseID); err == nil && k.Status != cases.CaseOpen {
			return fmt.Sprintf("case %d is %s, so rung 1 made no call after it", caseID, k.Status)
		}
		return ""
	})
	out, err := func() (RungOutcome, error) {
		head, _ := c.Facts["head"].(string)
		model, _ := c.Facts["model"].(string)
		var err error
		if f, err = r.tripFacts(ctx, t, head, model); err != nil {
			return RungOutcome{}, err
		}
		r.atCaseOf(ctx, &f, t, c)
		return r.rungConversation(ctx, t, repo, c, f, stepID)
	}()
	if err != nil {
		r.rungUp(ctx, t, c, f, stepID, RungOutcome{}, "", "", "rung 1 could not run: "+r.scrub(err.Error()), nil)
		return
	}
	if out.End != RungAnswered {
		a := RungAnswer{}
		if out.Answer != nil {
			a = *out.Answer
		}
		found := out.Found
		if out.End == RungHandedUp {
			found = r.answerFound(a)
			r.storeRungRefutations(ctx, c, a)
		}
		r.rungUp(ctx, t, c, f, stepID, out, a.Recommendation.Action, r.scrub(a.Recommendation.Grounds), found, r.refutationDid(a.refuted))
		return
	}
	a := *out.Answer
	found := r.answerFound(a)
	res := rungResolution(a)
	r.storeRungRefutations(ctx, c, a)
	_, err = r.Act(ctx, ActInput{TaskID: t.ID, CaseID: c.ID, By: kernel.CheckinDecider, Via: kernel.ViaFactoryd, Rung: 1, Res: res,
		Read: kernel.NonNil(out.Read), Found: found, CostEUR: out.CostEUR, Did: r.refutationDid(a.refuted)})
	var refused ErrActRefused
	var ended ErrCaseEnded
	switch {
	case errors.As(err, &ended):
		// the case ended under the answer: its step keeps what the rung spent
		if err := r.store.EndCaseStep(ctx, cases.CaseStep{ID: stepID, Outcome: cases.StepWithdrawn, CostEUR: out.CostEUR}); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			log.Printf("case %d: rung 1's cost on its ended step: %v", c.ID, r.scrub(err.Error()))
		}
	case err == nil, errors.Is(err, kernel.ErrNotFound):
		return
	case errors.As(err, &refused):
		r.rungUp(ctx, t, c, f, stepID, out, a.Recommendation.Action, r.scrub(a.Recommendation.Grounds),
			found+"; rung 1's answer "+a.Decision+" was refused: "+r.scrub(err.Error()), r.refutationDid(a.refuted))
	default:
		r.rungUp(ctx, t, c, f, stepID, out, a.Recommendation.Action, r.scrub(a.Recommendation.Grounds),
			found+"; rung 1's answer "+a.Decision+" could not be carried out: "+r.scrub(err.Error()), r.refutationDid(a.refuted))
	}
}

// JudgmentTask is the project's chat task of this month, which pays the
// judgment calls: rung 1's and the check-in moments'.
func (r *ladder) JudgmentTask(ctx context.Context, t kernel.Task) (kernel.Task, error) {
	return JudgmentTaskOf(ctx, r.store, r.cfg.Policy(), t.Repository, time.Now())
}

// JudgmentTaskOf is the chat task of repository's project for the month of
// at, in the version v: the judgment budget.
func JudgmentTaskOf(ctx context.Context, s interface {
	EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (kernel.Task, error)
}, v policy.Version, repository string, at time.Time) (kernel.Task, error) {
	name, project, ok := v.ProjectOf(repository)
	if !ok {
		return kernel.Task{}, fmt.Errorf("repository %s names no project: add the repository to a project in the policy", repository)
	}
	return s.EnsureChatTask(ctx, name, repository, v.Document.ChatOf(project).MonthlyEUR, at)
}

// rungConversation runs rung 1's conversation on case c: the statement
// from the card's facts, digest and steps, the check-in's alias and caps,
// and the calls booked on the project's chat task.
func (r *ladder) rungConversation(ctx context.Context, t kernel.Task, repo kernel.Repo, c cases.Case, f cases.CaseFacts, stepID int64) (RungOutcome, error) {
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return RungOutcome{}, err
	}
	steps = slices.DeleteFunc(steps, func(s cases.CaseStep) bool { return s.ID == stepID })
	d, derr := r.CardDigest(ctx, t.ID)
	chat, err := r.JudgmentTask(ctx, t)
	if err != nil {
		return RungOutcome{}, err
	}
	tools := &CaseTools{r: r, t: t, c: c, f: f, repo: repo}
	defer tools.close()
	out := r.Rung1Converse(ctx, r.Checkin, chat.ID, t, c, f, cardfaces.DigestText(r.Scrub, d, derr), steps, tools)
	for i := range out.Read {
		out.Read[i].Args = r.scrub(out.Read[i].Args)
	}
	return out, nil
}

// Rung1Converse is rung 1's conversation on case c once the card's reads
// are in: the statement from f, the card's digest and the earlier steps,
// the check-in's alias and caps under the policy in force, and the case's
// evidence tools answered by tools, the calls booked on chat task chatID.
func (r *ladder) Rung1Converse(ctx context.Context, chat checkinChat, chatID string, t kernel.Task, c cases.Case, f cases.CaseFacts, digest string, steps []cases.CaseStep, tools podTools) RungOutcome {
	limits := r.cfg.Policy().Document.Limits
	system, err := prompts.Build("case-checkin", nil)
	if err != nil {
		return RungOutcome{End: RungUnreadable, HandedUp: true, Found: "rung 1's prompt: " + err.Error()}
	}
	return r.runRung(ForCase(ForCard(ctx, t), c.ID), chat, chatID, r.callModel(t, policy.PurposeCheckin), f, 1, system,
		r.RungStatement(c, f, digest, steps, 1), CaseEvidence(), tools, limits.CheckinCallCap(), limits.CheckinTimeCap())
}

// rungUp ends rung 1's step stepID handed up, with the recommendation its
// answer made as the decision and grounds, and found as the rung found
// it, and climbs: the human is asked once, with the recommendation. A step
// that ended already (expired) was climbed from by its end.
func (r *ladder) rungUp(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts, stepID int64, out RungOutcome, decision, grounds, found string, did []cases.CaseAction) {
	found = textutil.Truncate(r.scrub(found), 1200)
	err := r.store.EndCaseStep(ctx, cases.CaseStep{ID: stepID, Outcome: cases.StepHandedUp, Found: found, Did: kernel.NonNil(did), Decision: decision,
		Grounds: textutil.Truncate(grounds, 1200), CostEUR: out.CostEUR, Read: kernel.NonNil(out.Read)})
	if errors.Is(err, kernel.ErrNotFound) {
		return
	}
	if err == nil {
		_, err = r.Climb(ctx, t, c, f, 1, found)
	}
	if err != nil {
		log.Printf("case %d: rung 1's hand-up: %v", c.ID, r.scrub(err.Error()))
	}
}
