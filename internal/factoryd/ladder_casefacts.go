package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// lastSession is the newest of sessions at head, as the timeline's steps
// read it, without its cost; nil for none.
func lastSession(steps []carddigest.DigestStep, sessions []*cardfaces.DigestSession, head string) *cases.LastSessionFacts {
	if len(sessions) == 0 {
		return nil
	}
	s := sessions[len(sessions)-1]
	out := &cases.LastSessionFacts{Pushed: s.Commit != ""}
	before := ""
	for _, st := range steps {
		switch {
		case st.Kind != "review" && st.Kind != "audit" || st.Commit == "":
		case st.Commit != head:
			before = st.Commit
		case !slices.Contains(out.Judged, st.Kind):
			out.Judged = append(out.Judged, st.Kind)
		}
	}
	if s.Commit != "" && s.Commit == head && before != "" {
		out.Review, out.Audit = newestOfKind(steps, before, "review").Findings, newestOfKind(steps, before, "audit").Findings
	}
	return out
}

// atCaseOf is atCase with the policy's reading: on a merge approval, the
// classes the policy keeps a human on, read from the policy version the
// class came from (the one the card's run pinned); a version that cannot be
// read is named in Partial and leaves the answer to the human. A plan's
// wait on its failed card lists the card as the case's one dependency, so
// its retry and close apply as a dependent's do.
func (r *ladder) atCaseOf(ctx context.Context, f *cases.CaseFacts, t kernel.Task, c cases.Case) {
	f.AtCase(c)
	f.HumanClasses = nil
	if cases.PlanWaitCase(c, t) {
		if d, err := r.depFactOf(ctx, c.StateKey); err != nil {
			f.Partial = append(f.Partial, "dependencies")
		} else {
			f.Dependencies = []cases.DepFact{d}
		}
	}
	f.HandedUp = ""
	if c.Kind != casekinds.CaseMergeApproval {
		return
	}
	r.approvedOn(ctx, f, c)
	if c.ID != 0 {
		steps, err := r.store.CaseSteps(ctx, c.ID)
		if err != nil {
			f.Partial = append(f.Partial, partialCaseSteps+": "+r.scrub(activityio.ErrMessage(err)))
		}
		f.HandedUp = handedUpWhy(steps)
	}
	pin, _ := sessionfacts.ToInt(c.Facts["policy_version"])
	v, err := r.pinnedVersion(ctx, int64(pin))
	if err != nil {
		f.Partial = append(f.Partial, cases.PartialHumanClasses+": "+r.scrub(activityio.ErrMessage(err)))
		return
	}
	f.HumanClasses = v.Document.Risk.HumanClasses()
}

// partialCaseSteps names the read of a merge case's steps that failed,
// which leaves its face's why line to the line of no hand-up.
const partialCaseSteps = "case steps"

// handedUpWhy is how the factory agent's newest step of steps, a merge
// case's, left the case to the human: in the factory's words, the agent's
// own are its view on the face. "" when no step of rung 2 ended handed up.
func handedUpWhy(steps []cases.CaseStep) string {
	for k := len(steps) - 1; k >= 0; k-- {
		s := steps[k]
		switch {
		case s.Rung != 2 || s.Outcome != cases.StepHandedUp:
			continue
		case strings.HasPrefix(s.Found, markProviderRefused):
			return "The factory agent did not judge it: the model provider refused."
		case unanswered(s.Found) || strings.Contains(s.Found, expiredMark) || stillWaits(s.Found) != "":
			lead, _ := StepWords(s)
			return lead
		}
		return "The factory agent handed it to a human."
	}
	return ""
}

// approvedOn reads f.ApprovedOn for stored merge case c: the newest
// earlier case of its key that rung 2's approve_merge resolved. A case of
// that key opens again only when its merge did not land. A read that
// fails is named in Partial (cases.PartialApprovedCases).
func (r *ladder) approvedOn(ctx context.Context, f *cases.CaseFacts, c cases.Case) {
	f.ApprovedOn = 0
	if c.ID == 0 {
		return
	}
	ofTask, err := r.store.CasesOf(ctx, c.TaskID)
	if err != nil {
		f.Partial = append(f.Partial, cases.PartialApprovedCases+": "+r.scrub(activityio.ErrMessage(err)))
		return
	}
	for _, e := range ofTask {
		if e.ID < c.ID && e.Kind == c.Kind && e.StateKey == c.StateKey && e.Status == cases.CaseResolved && e.Resolution != nil &&
			e.Resolution.By == kernel.ChatUser && e.Resolution.Action == cases.ActApproveMerge {
			f.ApprovedOn = e.ID
		}
	}
}

// CardFacts are the facts card t's own record holds under policy v, with
// the next session on model, the card's own when "": its pull request,
// stage, sessions, agent time, money and state, and none a reader of its
// events, timeline or checks would add.
func CardFacts(t kernel.Task, v policy.Version, model string) cases.CaseFacts {
	_, project, _ := v.ProjectOf(t.Repository)
	f := cases.CaseFacts{PR: t.PRNumber, PROpen: t.PRNumber > 0 && t.Status != "merged" && !kernel.Final(t.Status), Stage: t.Gate,
		Attempts: t.Usage.Attempts, SessionCap: SessionCap(t, v.Document.Limits.Sessions) + t.Usage.SessionsAdded(),
		AgentTimeS: t.Usage.AgentTime.Seconds(), Model: sessionfacts.SessionModel(v.Document, t, cmp.Or(model, t.ModelAlias)),
		BudgetEUR: t.BudgetEUR, SpentEUR: t.EnforcedSpent(), LeftEUR: t.Left(), ReserveEUR: v.Document.Limits.GateReserve(), CeilingEUR: cmp.Or(t.CeilingEUR, CardCeiling(v.Document, project)),
		Planner: t.Track == policy.TrackPlan, Running: t.Status == "running", Autonomy: project.AutonomyState(), NoIssue: t.IssueNumber == 0 && t.Status == "queued" && !kernel.IsReport(t), Report: kernel.IsReport(t), Part: t.Source == kernel.SourcePart,
		PosterGrant: t.Usage.PosterAttempts < activityio.MaxPosterAttempts, DayCapEUR: v.Document.Budget.DayEUR, MonthCapEUR: v.Document.Budget.MonthEUR,
		SpendShare: v.Document.Limits.NoPushShare()}
	if _, eur := v.ProjectCap(t.Repository); !math.IsInf(eur, 1) {
		f.ProjectCapEUR = eur
	}
	if kernel.Final(t.Status) {
		f.Final = t.Status
	}
	if gateresults.InPlan(t) {
		f.Plan = gateresults.GroupOf(t)
	}
	return f
}

// tripFacts reads every fact of card t on head, the head of the card's
// newest gate_head row when head is "", with the next session on model,
// the card's last session's when model is "", and names the readers that
// failed in Partial, their facts left zero. It fails only when ctx ends,
// since facts read past that are no facts.
func (r *ladder) tripFacts(ctx context.Context, t kernel.Task, head, model string) (cases.CaseFacts, error) {
	v := r.cfg.Policy()
	f := CardFacts(t, v, model)
	f.Head = head
	esc := v.EscalationOf(t.Repository)
	var reran []string
	var pushed string
	var newest *cardfaces.DigestSession
	var refused cardfaces.LineMark
	// the readers in order, each after the head the events name
	readers := []factReader{
		{"events", func() error {
			events, err := r.store.TaskEvents(ctx, t.ID, carddigest.CardDigestEvents)
			if err == nil {
				f.EventFacts(events)
			}
			return err
		}},
		{cases.PartialTimeline, func() error {
			tl, err := r.objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
			if err == nil {
				lines, sessions := LineSteps(r.Scrub, tl)
				f.Findings, reran = headFindings(lines, f.Head), rerunHeads(tl)
				f.FindingTexts, f.FindingOrder = headFindingTexts(lines, f.Head, f.Findings)
				review, audit := newestOfKind(lines, f.Head, "review"), newestOfKind(lines, f.Head, "audit")
				f.ReviewFindings, f.AuditFindings, f.AuditConfirmable = review.Findings, audit.Findings, audit.AtFile
				// a finding a human overruled stands no more
				overruled := OverruledFindings(tl)
				ended := func(id string) bool { return overruled[id] }
				f.ReviewFindings, f.Findings = slices.DeleteFunc(f.ReviewFindings, ended), slices.DeleteFunc(f.Findings, ended)
				pushed = pushedCommit(tl)
				refused = cardfaces.NewestLine(tl, cardfaces.StepProviderRefused)
				if f.PROpen {
					f.MergeConflict = standingConflict(tl, f.Head)
				}
				if f.LastSession = lastSession(lines, sessions, f.Head); f.LastSession != nil {
					newest = sessions[len(sessions)-1]
				}
			}
			return err
		}},
		{"last session", func() error {
			if newest == nil {
				return nil
			}
			w, err := r.store.SpendAndCallsBetween(ctx, t.ID, newest.Start, cmp.Or(newest.End, time.Now()))
			f.LastSession.CostEUR, f.LastSession.NotRun = w.EUR, cardfaces.NotRunOf(newest, w)
			return err
		}},
		{cases.PartialFreeze, func() error {
			var err error
			f.FreezeCard, f.NoFreeze, err = r.freezeCardOf(ctx, t, refused, !slices.Contains(f.Partial, cases.PartialTimeline))
			return err
		}},
		{"checks", func() error {
			if f.Head == "" {
				return nil
			}
			on, err := r.checksHead(ctx, t.ID, f.Head)
			if err != nil {
				return err
			}
			if on != f.Head {
				f.ChecksHead = on
			}
			res, err := r.HeadChecks(ctx, t.ID, on)
			if err == nil {
				f.Checks, f.NoRunner = checksWord(res.State), res.NoRunner
			}
			if err != nil || f.Checks != "pending" {
				return err
			}
			// an interim commit starts no checks ([skip ci], wipMessage):
			// its checks are none, not pending. A head whose kind cannot be
			// read keeps them pending.
			if repo, err := kernel.SplitRepo(t.Repository); err == nil {
				if wip, _, err := r.wipCommit(ctx, repo, on); err == nil && wip {
					f.Checks = ""
				}
			}
			return nil
		}},
		{"live session", func() error {
			// the card keeps its status while a rung works, so the status
			// alone no longer says a session runs: its live row does
			if !f.Running {
				return nil
			}
			_, live, err := r.store.LiveSession(ctx, t.ID)
			if err == nil {
				f.Running = live
			}
			return err
		}},
		{"checks_log", func() error {
			if f.Checks != "red" || f.Head == "" {
				return nil
			}
			repo, err := kernel.SplitRepo(t.Repository)
			if err != nil {
				return err
			}
			f.FailedTests, _ = r.failedTests(ctx, t, repo, cmp.Or(f.ChecksHead, f.Head))
			if len(f.FailedTests) == 0 {
				// every red job with an Actions run names itself, so none listed is a read that failed, or a red status that names no run
				return errors.New("the red checks' log could not be read")
			}
			return nil
		}},
		{"head_commits", func() error {
			if !f.PROpen || f.Head == "" || pushed == "" {
				return nil
			}
			repo, err := kernel.SplitRepo(t.Repository)
			if err != nil {
				return err
			}
			commits, err := r.forgejo.PullCommits(ctx, repo.Owner, repo.Name, t.PRNumber)
			if err != nil {
				return err
			}
			f.HeadCommits = commitsAfter(commits, f.Head, pushed, r.Scrub)
			return nil
		}},
		{"config", func() error { return r.configFacts(ctx, t, &f) }},
		{"floor", func() error { return r.floorFacts(ctx, v, t, model, &f) }},
		{"month", func() error { return r.monthFacts(ctx, v, t, &f) }},
		{"review rows", func() error {
			if !f.PROpen {
				return nil
			}
			_, err := CheckMergeApproval(ctx, r.store, func(context.Context, int64) (policy.Version, bool) { return v, true }, 0, t.ID, kernel.ChatUser)
			var unread *gateresults.UnreviewedMergeError
			if errors.As(err, &unread) {
				f.UnreadGates, err = unread.Stages, nil
			}
			return err
		}},
		{"criteria", func() error {
			if !kernel.IsPlanCard(t) {
				return nil
			}
			rev, ok, err := r.store.PlanRevision(ctx, t.Parent, 0)
			if err != nil || !ok {
				return err
			}
			var p plans.Plan
			if err := json.Unmarshal(rev.Plan, &p); err != nil {
				return err
			}
			f.Criteria = len(p.Criteria) > 0 && CriteriaCard(p, t.PlanKey)
			if !CriteriaCard(p, t.PlanKey) {
				return nil
			}
			proofs, err := r.store.PlanProofs(ctx, t.Parent)
			for _, pp := range proofs {
				if pp.Origin == gateresults.ProofOriginHoldout && pp.State == gateresults.ProofOpened && !pp.Met {
					f.OpenHoldouts = append(f.OpenHoldouts, pp.Idx)
				}
			}
			return err
		}},
		{"branch", func() (err error) {
			f.BranchHead, err = r.workAhead(ctx, t)
			f.BranchRead = err == nil
			return err
		}},
		{"dependencies", func() (err error) {
			if f.Dependencies, err = r.depFacts(ctx, t.ID); err != nil {
				return err
			}
			waiters, err := r.store.Dependents(ctx, t.ID)
			f.Waiters = LiveDependents(waiters)
			return err
		}},
		{"cases", func() error {
			ofTask, err := r.store.CasesOf(ctx, t.ID)
			f.RerunOnHead = f.Head != "" && (slices.Contains(reran, f.Head) || (err == nil && slices.ContainsFunc(ofTask, func(c cases.Case) bool {
				return c.Resolution != nil && c.Resolution.Action == cases.ActRerunChecks && c.Facts["head"] == f.Head
			})))
			f.WaitedOnHead = f.Head != "" && err == nil && slices.ContainsFunc(ofTask, func(c cases.Case) bool {
				return c.Resolution != nil && c.Resolution.Action == cases.ActWaitChecks && c.Facts["head"] == f.Head
			})
			return err
		}},
		{"open criteria", func() error {
			if f.Plan == "" {
				return nil
			}
			rev, ok, err := r.store.PlanRevision(ctx, f.Plan, 0)
			if err != nil || !ok {
				return err
			}
			var p plans.Plan
			if err := json.Unmarshal(rev.Plan, &p); err != nil {
				return err
			}
			open, err := PlanOpenCriteria(ctx, r.store, f.Plan, p)
			f.OpenCriteria = len(open)
			return err
		}},
		{cases.PartialHold, func() (err error) {
			f.Hold, err = r.holdFact(ctx, t)
			return err
		}},
		{cases.PartialPlanHold, func() error {
			if f.Plan == "" {
				return nil
			}
			cards, err := PlanWaits(ctx, r.store, f.Plan)
			if err != nil {
				return err
			}
			if i := slices.IndexFunc(cards, kernel.Task.Held); i >= 0 {
				f.PlanHold, err = r.holdFact(ctx, cards[i])
			}
			return err
		}},
		{"siblings", func() error {
			if f.Plan == "" {
				return nil
			}
			plan, ok, err := r.store.Task(ctx, f.Plan)
			if err == nil && !ok {
				err = kernel.ErrNotFound
			}
			if err != nil {
				return err
			}
			cards, err := PlanWaits(ctx, r.store, f.Plan)
			if err != nil {
				return err
			}
			f.PlanIssue, f.PlanName, f.PlanStatus = int64(plan.IssueNumber), plan.PlanName, plan.Status
			for _, c := range cards {
				if c.ID != t.ID {
					f.Siblings = append(f.Siblings, cases.SiblingFact{Issue: int64(c.IssueNumber), Key: c.PlanKey, Status: c.Status})
				}
			}
			slices.SortFunc(f.Siblings, func(a, b cases.SiblingFact) int { return cmp.Compare(a.Issue, b.Issue) })
			return nil
		}},
		{"pool", func() error {
			drawn, err := r.store.PoolDrawn(ctx, t.Repository, time.Now())
			if err == nil {
				f.PoolLeft = esc.Pool.Minus(drawn)
			}
			return err
		}},
		{"card draw", func() error {
			drawn, err := r.store.CardDrawn(ctx, t.ID)
			if err == nil {
				f.CardDrawLeft = esc.CardDraw.Minus(drawn)
			}
			return err
		}},
	}
	err := readFacts(ctx, &f, readers)
	return f, err
}

// factReader is a reader of a card's facts, named in Partial when it
// fails.
type factReader struct {
	name string
	read func() error
}

// readFacts runs readers in order and names each that fails in f's
// Partial. It fails only when ctx ends, since facts read past that are no
// facts.
func readFacts(ctx context.Context, f *cases.CaseFacts, readers []factReader) error {
	for _, rd := range readers {
		if err := ctx.Err(); err != nil {
			return err
		}
		if rd.read() != nil {
			f.Partial = append(f.Partial, rd.name)
		}
	}
	return ctx.Err()
}

// configFacts sets f's agent-time cap, its own cap and the least a
// session needs from card t's config.
func (r *ladder) configFacts(ctx context.Context, t kernel.Task, f *cases.CaseFacts) error {
	tc, err := r.TaskConfig(ctx, t.ID, 0)
	if err != nil {
		return err
	}
	f.AgentTimeCapS, f.OwnTimeS = (tc.AgentTime + t.Usage.TimeAdded()).Seconds(), tc.AgentTime.Seconds()
	f.SessionLeastS = min(cases.MinSession, tc.AgentTime).Seconds()
	return nil
}

// floorFacts sets f's floor of card t's next session on model, the card's
// own when "", under v, and the cap wait the run's floor would ask.
func (r *ladder) floorFacts(ctx context.Context, v policy.Version, t kernel.Task, model string, f *cases.CaseFacts) error {
	if r.cfg.Prices == nil {
		f.FloorEUR, f.FloorFree = v.Document.Budget.SessionFloor(f.Model != "" && r.frontier(f.Model)), true
		return nil
	}
	// the model the next session opens on, resolved as the run resolves
	// it; only none at all falls back to the policy's floor
	m := sessionfacts.SessionModel(v.Document, t, cmp.Or(model, t.ModelAlias))
	if m == "" {
		f.FloorEUR = v.Document.Budget.SessionFloor(false)
		return nil
	}
	n, err := r.needOf(ctx, v, t, m, true)
	if err == nil && n.unread != "" {
		err = errors.New(n.unread)
	}
	f.FloorEUR = n.eur
	if err != nil {
		return err
	}
	// the run's own floor, whose caps bind before the card's budget
	floor, err := r.Funding(ctx, t.ID, m)
	if d := floor.Decision; d != "" && err == nil {
		_, state, _ := strings.Cut(floor.Why, "\n")
		f.CapTurn = money.CapTurn(d, time.Now())
		f.CapWait, _, _ = strings.Cut(money.CapWaitReason(d, money.CapFloor(d), state, f.CapTurn), "\n")
		f.CapDecision = d
	}
	return err
}

// monthFacts sets f's MonthLeftEUR from the headroom the gateway admits
// card t's calls against under v.
func (r *ladder) monthFacts(ctx context.Context, v policy.Version, t kernel.Task, f *cases.CaseFacts) error {
	_, free, err := r.store.Free(ctx, capsRequest(v, t), time.Now())
	if err == nil {
		f.MonthLeftEUR = min(free.Project, free.Month)
	}
	return err
}

// headFindingTexts maps each of ids, the finding ids headFindings named for
// head, to its text, and lists them in the order the gates raised them.
func headFindingTexts(steps []carddigest.DigestStep, head string, ids []string) (map[string]string, []string) {
	if len(ids) == 0 {
		return nil, nil
	}
	var newest []carddigest.DigestStep
	seen := map[string]bool{}
	for _, s := range slices.Backward(steps) {
		if s.Commit == head && !seen[s.Kind] && slices.Contains([]string{"checks", "proofs", "review", "audit"}, s.Kind) {
			seen[s.Kind] = true
			newest = append(newest, s)
		}
	}
	texts, order := map[string]string{}, []string{}
	for _, s := range slices.Backward(newest) {
		for _, text := range s.Texts {
			if id := carddigest.FindingID(text); slices.Contains(ids, id) && texts[id] == "" {
				texts[id] = text
				order = append(order, id)
			}
		}
	}
	return texts, order
}

// pushedCommit is the commit of the newest push the timeline records, ""
// for none.
func pushedCommit(tl []byte) string {
	lines := bytes.Split(tl, []byte("\n"))
	for _, raw := range slices.Backward(lines) {
		var l struct{ Step, Commit string }
		if json.Unmarshal(raw, &l) == nil && l.Step == "pushed" && l.Commit != "" {
			return l.Commit
		}
	}
	return ""
}

// commitsAfter are the commits of the pull request after the newest push,
// oldest first, as "<sha8> <author> <subject>": a list that holds the
// push ends there, one that does not (the push is no longer in the branch)
// lists none. Forgejo lists newest first; one that lists oldest first is
// read as it comes.
func commitsAfter(commits []forge.PRCommit, head, pushed string, scrub *redact.Scrubber) []string {
	if n := len(commits); n > 1 && commits[n-1].SHA == head {
		commits = slices.Clone(commits)
		slices.Reverse(commits)
	}
	i := slices.IndexFunc(commits, func(c forge.PRCommit) bool { return c.SHA == pushed })
	if i <= 0 {
		return nil
	}
	var out []string
	for _, c := range slices.Backward(commits[:i]) {
		out = append(out, scrub.String(fmt.Sprintf("%s %s %s", c.SHA[:min(8, len(c.SHA))], c.Author(), cases.FirstLineCut(c.Commit.Message))))
	}
	return out
}

// newestOfKind is head's newest step of kind (review, audit), none before
// one of that kind judged head.
func newestOfKind(steps []carddigest.DigestStep, head, kind string) carddigest.DigestStep {
	if head == "" {
		return carddigest.DigestStep{}
	}
	for _, s := range slices.Backward(steps) {
		if s.Commit == head && s.Kind == kind {
			return s
		}
	}
	return carddigest.DigestStep{}
}

// headFindings are the sorted finding ids that head's newest checks, its
// newest criteria gate run, its newest review and its newest audit
// raised, of the timeline's steps in line order.
func headFindings(steps []carddigest.DigestStep, head string) []string {
	if head == "" {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	for _, s := range slices.Backward(steps) {
		if s.Commit != head || seen[s.Kind] || !slices.Contains([]string{"checks", "proofs", "review", "audit"}, s.Kind) {
			continue
		}
		seen[s.Kind] = true
		ids = append(ids, s.Findings...)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// stepChecksRerun is the timeline's line of a rerun of a head's checks:
// the head it ran again (commit) and the head the rerun made.
const stepChecksRerun = "checks_rerun"

// rerunHeads are the heads timeline tl ran the checks of again and the
// heads those reruns made.
func rerunHeads(tl []byte) []string {
	var heads []string
	for _, raw := range bytes.Split(tl, []byte("\n")) {
		var l struct{ Step, Commit, Head string }
		if json.Unmarshal(raw, &l) == nil && l.Step == stepChecksRerun {
			heads = append(heads, l.Commit, l.Head)
		}
	}
	return heads
}

// standingConflict is the refusal of timeline tl's newest merge conflict
// on head, "" for none. A push or a sync of main moves the run's head, so
// none stands on the new one; a head moved outside the run leaves the run
// on head, and the conflict stands no more: a reverify takes the moved
// head through the gates.
func standingConflict(tl []byte, head string) string {
	if head == "" {
		return ""
	}
	for _, raw := range slices.Backward(bytes.Split(tl, []byte("\n"))) {
		var l struct{ Step, Event, Commit, Head, Refusal string }
		if json.Unmarshal(raw, &l) != nil {
			continue
		}
		moved := l.Step == cases.StepMergeMovedHead || l.Step == alerts.StepEvent && l.Event == cases.StepMergeMovedHead
		switch {
		case moved && l.Head != "" && l.Head != head:
			return ""
		case l.Step == cases.StepMergeConflict && l.Commit == head:
			return l.Refusal
		}
	}
	return ""
}

// checksWord is a head's checks state as the facts name it.
func checksWord(s gateresults.ChecksState) string {
	switch s {
	case activityio.ChecksSuccess:
		return "green"
	case activityio.ChecksFailure:
		return "red"
	}
	return "pending"
}

// CardCeiling is the most the policy lets one card of project be funded
// to: task_max_eur, or the project's own when it is lower.
func CardCeiling(d policy.Document, p policy.ProjectConfig) float64 {
	if p.Budget != nil && p.Budget.TaskMaxEUR > 0 {
		return min(d.Budget.TaskMaxEUR, p.Budget.TaskMaxEUR)
	}
	return d.Budget.TaskMaxEUR
}

// depFacts are card id's dependencies that are not merged or done: an ended one
// with the reason of its task_ended row and the card it replaced when a
// retry filed it, a failed one with its replacement when a retry filed
// one (RetryID). An open one carries its plan mark, its status's start
// and, with a case at the human (a monitor flag's aside, which the card's run
// goes on beside), its problem and when the case opened.
func (r *ladder) depFacts(ctx context.Context, id string) ([]cases.DepFact, error) {
	deps, err := r.store.OpenDependencies(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []cases.DepFact
	for _, d := range deps {
		fact := cases.DepFact{TaskID: d.TaskID, Issue: d.Issue, Status: d.Status}
		if !kernel.Final(d.Status) {
			dep, _, err := r.store.Task(ctx, d.TaskID)
			if err != nil {
				return nil, err
			}
			fact.Plan = dep.Track == policy.TrackPlan
			started, err := r.store.TaskEventsOfKind(ctx, d.TaskID, kernel.EventTaskStatus, 1)
			if err != nil {
				return nil, err
			}
			if len(started) == 1 {
				fact.Since = &started[0].At
			}
			open, err := r.store.OpenCasesOf(ctx, d.TaskID)
			if err != nil {
				return nil, err
			}
			if i := slices.IndexFunc(open, func(c cases.Case) bool { return c.Status == cases.CaseAtHuman && c.Kind != casekinds.CaseMonitorFlag }); i >= 0 {
				fact.Ask, fact.Since = r.Scrub.String(textutil.Truncate(open[i].Problem, 300)), &open[i].OpenedAt
			}
		} else {
			events, err := r.store.TaskEvents(ctx, d.TaskID, carddigest.CardDigestEvents)
			if err != nil {
				return nil, err
			}
			if i := slices.IndexFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventTaskEnded }); i >= 0 {
				why, _ := events[i].Detail["reason"].(string)
				fact.Why = r.Scrub.String(why)
			}
			if i := slices.IndexFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventCardCreated }); i >= 0 {
				fact.RetryOf, _ = events[i].Detail["replaces"].(string)
			}
		}
		if d.Status == "failed" {
			_, retried, err := r.store.Task(ctx, plans.RetryID(d.TaskID))
			if err != nil {
				return nil, err
			}
			if retried {
				fact.Replaced = plans.RetryID(d.TaskID)
			}
		}
		out = append(out, fact)
	}
	return out, nil
}

// depFactOf is the failed card id as one dependency fact, read as depFacts
// reads an ended one: the plan's wait's own card.
func (r *ladder) depFactOf(ctx context.Context, id string) (cases.DepFact, error) {
	t, _, err := r.store.Task(ctx, id)
	if err != nil {
		return cases.DepFact{}, err
	}
	fact := cases.DepFact{TaskID: t.ID, Issue: t.IssueNumber, Status: t.Status, Title: brief.CardTitle(t)}
	events, err := r.store.TaskEvents(ctx, id, carddigest.CardDigestEvents)
	if err != nil {
		return cases.DepFact{}, err
	}
	if i := slices.IndexFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventTaskEnded }); i >= 0 {
		why, _ := events[i].Detail["reason"].(string)
		fact.Why = r.Scrub.String(why)
	}
	if t.Track == policy.TrackPlan {
		tl, err := r.timeline.Objects.Get(ctx, "sessions/"+id+"/timeline.jsonl")
		if err != nil {
			return cases.DepFact{}, fmt.Errorf("the timeline of %s: %w", id, err)
		}
		fact.Retried = alerts.LastStep(tl, plans.StepPlanRetried) != nil
	}
	if t.Status == "failed" {
		if _, retried, err := r.store.Task(ctx, plans.RetryID(id)); err != nil {
			return cases.DepFact{}, err
		} else if retried {
			fact.Replaced = plans.RetryID(id)
		}
	}
	return fact, nil
}

// checksHead is the head whose checks decide head's: the checked head the
// card's newest merge request names for head after the merge queue's cheap
// turn, whose green the merge gate reads too, else head itself.
func (r *ladder) checksHead(ctx context.Context, taskID, head string) (string, error) {
	a, ok, err := r.store.NewestApproval(ctx, taskID, kernel.ApprovalMerge)
	if err != nil || !ok {
		return head, err
	}
	var spec MergeSpec
	if json.Unmarshal(a.Spec, &spec) != nil || spec.HeadSHA != head {
		return head, nil
	}
	return cmp.Or(spec.CheckedHead, head), nil
}

// FactsAtCase are the facts Act judges case c of card t on: the card's facts
// read now, at the case's head and model, with the case's kind. c may be the
// zero Case, an answer with none.
func (r *ladder) FactsAtCase(ctx context.Context, t kernel.Task, c cases.Case) (cases.CaseFacts, error) {
	head, _ := c.Facts["head"].(string)
	model, _ := c.Facts["model"].(string)
	f, err := r.tripFacts(ctx, t, head, model)
	if err != nil {
		return cases.CaseFacts{}, err
	}
	r.atCaseOf(ctx, &f, t, c)
	f.RunGone = r.runGone(ctx, t)
	return f, nil
}

// runGoneStatuses are the statuses of a card whose workflow runs.
var runGoneStatuses = []string{"running", "in-review", "waiting-human", "waiting-deps"}

// runGone reports whether card t is live and runs a workflow of which none
// runs. A workflow that cannot be read is unknown: false, the error logged,
// and nothing else is told of it.
func (r *ladder) runGone(ctx context.Context, t kernel.Task) bool {
	if r.cfg.Workflows == nil || t.Kind == "human" || t.Kind == kernel.KindChat || !slices.Contains(runGoneStatuses, t.Status) {
		return false
	}
	alive, err := r.cfg.Workflows.Alive(ctx, t.ID)
	if err != nil {
		log.Printf("task %s: is its workflow alive: %s", t.ID, r.scrub(err.Error()))
		return false
	}
	return !alive
}

// freezeCardOf is the freeze card of the provider freeze that holds card
// t, while its hold stands (FreezeCardHolds): t itself when it is one,
// else, while t waits on the provider-limit wait — its newest
// provider_refused line, refused, names a reset still ahead, which the
// undated ladder's never does — the card of the class the policy holds t
// under, its own repository's first; "" when no freeze holds t.
func (r *ladder) freezeCardOf(ctx context.Context, t kernel.Task, refused cardfaces.LineMark, read bool) (card, none string, err error) {
	if t.Source == kernel.SourceFreezeCard {
		if !FreezeCardHolds(t) {
			return "", FreezeEnded(t), nil
		}
		return t.ID, "", nil
	}
	if t.Status != "running" || t.Gate != gateresults.GateProvider || !read {
		return "", "", nil // an unread timeline is actRefusal's to name
	}
	due, now := refused.Time.Add(refused.Backoff()), time.Now()
	switch {
	case refused.Time.IsZero():
		return "", "the card waits on the provider, but its timeline records no provider refusal, so retry cannot tell a freeze from the ladder's backoff: " +
			"its wait ends by itself, or Retry now on its class's open freeze card ends a freeze", nil
	case refused.Backoff() <= carddigest.LadderBackoffMax:
		when := "by itself"
		if due.After(now) {
			when += " at " + alerts.Stamp(due)
		}
		return "", fmt.Sprintf("no provider freeze holds the card: its newest provider refusal named no reset beyond the ladder's longest backoff of %s, so its next session starts %s, and retry ends no freeze there",
			cases.MinutesWord(carddigest.LadderBackoffMax), when), nil
	case !now.Before(due):
		return "", fmt.Sprintf("no provider freeze holds the card any more: the reset %s its provider limit named passed, so its next session starts by itself, and retry has no freeze to end", alerts.Stamp(due)), nil
	}
	v := r.cfg.Policy()
	class, _ := v.Document.ProviderLimitOf(t.RequiredCapabilities)
	if class == "" {
		return "", "", nil
	}
	cards, err := OpenFreezeCards(ctx, r.store, class)
	if err != nil {
		return "", "", err
	}
	ownFirst := func(cards []kernel.Task) kernel.Task {
		if i := slices.IndexFunc(cards, func(c kernel.Task) bool { return c.Repository == t.Repository }); i >= 0 {
			return cards[i]
		}
		return cards[0]
	}
	holding := slices.DeleteFunc(slices.Clone(cards), func(c kernel.Task) bool { return !FreezeCardHolds(c) })
	switch {
	case len(holding) > 0:
		return ownFirst(holding).ID, "", nil
	case len(cards) > 0:
		return "", FreezeEnded(ownFirst(cards)), nil
	}
	return "", fmt.Sprintf("the card waits to the provider limit's reset %s, and no freeze card of the %s class stands open to end the freeze sooner: the card starts by itself at the reset",
		alerts.Stamp(due), class), nil
}

// PlanOpenCriteria are the criteria of plan id's p that a Close waives
// (closeOpen): the console and the rungs count them as the Close does.
func PlanOpenCriteria(ctx context.Context, store PlanVerdictReader, id string, p plans.Plan) ([]plans.PlanCriterion, error) {
	open, _, err := closeOpen(ctx, store, id, p)
	return open, err
}

// OpenFreezeCards lists the open freeze cards of class, every
// repository's.
func OpenFreezeCards(ctx context.Context, s interface {
	FreezeCards(ctx context.Context, status string) ([]kernel.Task, error)
}, class string) ([]kernel.Task, error) {
	open, err := s.FreezeCards(ctx, "waiting-human")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(open, func(t kernel.Task) bool { return !ObjectiveHasClassLine(t.Objective, class) }), nil
}

// FreezeEnded is why freeze card t holds no freeze a retry ends, and what
// follows: its freeze ended and the card is done, or its class resumed on
// its own and the card closes itself; "" while it holds.
func FreezeEnded(t kernel.Task) string {
	switch {
	case t.Status != "waiting-human":
		return fmt.Sprintf("the freeze of %s ended, the card is %s: nothing waits for a retry, and a new limit on the class opens a freeze card again", cases.ShownName(t), t.Status)
	case strings.Contains(t.Objective, FreezeResumedSentence):
		closes := "itself"
		if at, ok := FreezeResumeStamp(t.Objective); ok {
			closes += " at " + alerts.Stamp(at)
		}
		return fmt.Sprintf("the %s class resumed on its own and %s closes %s: nothing waits for a retry, its frozen cards wake once the class has run for five minutes, and a new limit opens a freeze card again",
			FreezeCardClass(t.Objective), cases.ShownName(t), closes)
	}
	return ""
}
