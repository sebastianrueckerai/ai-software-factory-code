package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The activities of the trial loop of a bump card.
const (
	ActivityBumpPlan  = "BumpPlan"
	ActivityBumpTrial = "BumpTrial"
	ActivityBumpLand  = "BumpLand"
	ActivityBumpClose = "BumpClose"
	ActivityBumpEnd   = "BumpEnd"
)

// bumpBuilds bounds the builds of one group's trial: a green trial whose
// base main moved past is built again from the current main.
const bumpBuilds = 3

// bumpPlanTimeout is the plan's timeout: one run of the bump pod.
func bumpPlanTimeout() time.Duration { return bumpDeadline + 2*upstreamStartGrace + 5*time.Minute }

// BumpPlan is what the trial loop tries on the current main: each group
// the lookup moves there, in the lookup's order, the groups that wait for
// a member, and the earlier drops of a group at the version it moves to
// again. A group that waits for a member and has no other newer version
// that each member has does not move, so it is no group of the plan.
type BumpPlan struct {
	Groups  []bump.Move
	Waiting []string
	Again   []BumpDrop
}

// BumpTrial is one group's trial: a pull request from main that moves the
// group alone. Base is main's head whose files the lookup read, Head the
// commit the checks judge. Skip says why the group is not tried: the
// lookup moves nothing of it on the current main.
type BumpTrial struct {
	Move       bump.Move
	PR         int64
	Head, Base string
	Skip       string
}

// BumpLanded is a trial's merge: Merged, or Moved, main's head when main
// moved since the trial's base, or Why it did not merge.
type BumpLanded struct {
	Merged     bool
	Moved, Why string
}

// BumpDrop is a group the trial loop dropped: its move, the pull request
// that tried it alone, and its checks that failed after their one re-run.
// Main keeps the group's old version. At is when the loop's end recorded
// it.
type BumpDrop struct {
	bump.Move
	PR     int64
	Checks []FailedCheck
	At     time.Time
}

// BumpOutcome is the end of a trial loop: the bump's pull request with
// every group and its checks that failed, the groups merged and dropped,
// each group not tried to the end with why, the groups that wait for a
// member, and the earlier drops of the versions tried again. Stop is why
// the loop ended early, Final the decision on the card that stopped it,
// "" for a failure.
type BumpOutcome struct {
	PR          int64
	Red         []FailedCheck
	Merged      []BumpTrial
	Dropped     []BumpDrop
	Skipped     []string
	Waiting     []string
	Again       []BumpDrop
	Final, Stop string
}

// bumpSteps are the trial loop's steps in the world, each one activity of
// the card's run (cardBumpSteps). stopped is a decision on the card.
type bumpSteps interface {
	close(pr int64, why string) error
	plan() (BumpPlan, error)
	open(group string) (BumpTrial, error)
	checks(head string) (ChecksResult, error)
	rerun(head string) (string, error)
	land(tr BumpTrial, head string) (BumpLanded, error)
	stopped() (final, why string, ok bool)
}

// bumpLoop is the trial loop of the bump's pull request pr, whose checks
// red failed after their one re-run. It closes pr and deletes its branch,
// so main never holds the move, reads the plan on the current main, and
// tries each group of the plan alone (trialGroup), one after the other,
// each from the main the one before left. A decision on the card ends the
// loop before the next group, and so does a pull request the factory
// cannot close.
func bumpLoop(s bumpSteps, pr int64, red []FailedCheck) BumpOutcome {
	o := BumpOutcome{PR: pr, Red: red}
	if err := s.close(pr, fmt.Sprintf("The checks %s failed after one re-run. The factory closes this pull request and tries each group alone on the current main.", checkNames(red))); err != nil {
		o.Stop = fmt.Sprintf("the factory could not close pull request #%d: %s", pr, errMessage(err))
		return o
	}
	plan, err := s.plan()
	if err != nil {
		o.Stop = "the lookup on the current main did not run: " + errMessage(err)
		return o
	}
	o.Waiting, o.Again = plan.Waiting, plan.Again
	for _, m := range plan.Groups {
		if final, why, ok := s.stopped(); ok {
			o.Final, o.Stop = final, why
			return o
		}
		if !trialGroup(s, m.Group, &o) {
			return o
		}
	}
	return o
}

// trialGroup tries group alone and adds its end to o. A trial whose checks
// are red after their one re-run is closed and its group dropped (dropOf).
// A green one merges, unless main moved since its base: then it is closed
// and built again from the current main, at most bumpBuilds times. It
// answers false when a pull request does not close, which stops the loop.
func trialGroup(s bumpSteps, group string, o *BumpOutcome) bool {
	skip := func(why string) { o.Skipped = append(o.Skipped, group+": "+why) }
	for build := 1; ; build++ {
		tr, err := s.open(group)
		switch {
		case err != nil:
			skip("its pull request did not open: " + errMessage(err))
			return true
		case tr.Skip != "":
			skip(tr.Skip)
			return true
		}
		closed := func(why string) bool {
			if err := s.close(tr.PR, why); err != nil {
				o.Stop = fmt.Sprintf("the factory could not close pull request #%d: %s", tr.PR, errMessage(err))
				return false
			}
			return true
		}
		res, head, err := trialChecks(s, tr.Head)
		switch {
		case err != nil:
			skip(fmt.Sprintf("the checks of pull request #%d did not settle: %s", tr.PR, errMessage(err)))
			return closed("The checks of this pull request did not settle. The factory closes it, and main keeps the old version.")
		case res.State == ChecksFailure:
			o.Dropped = append(o.Dropped, dropOf(tr, res.Failed))
			return closed(fmt.Sprintf("The checks %s failed after one re-run. The factory drops this group, and main keeps the old version.", checkNames(res.Failed)))
		case res.State != ChecksSuccess:
			skip(fmt.Sprintf("the checks of pull request #%d did not finish", tr.PR))
			return closed("The checks of this pull request did not finish. The factory closes it, and main keeps the old version.")
		}
		l, err := s.land(tr, head)
		switch {
		case err != nil:
			skip(fmt.Sprintf("pull request #%d did not merge: %s", tr.PR, errMessage(err)))
			return closed("This pull request did not merge. The factory closes it, and main keeps the old version.")
		case l.Merged:
			o.Merged = append(o.Merged, tr)
			return true
		case l.Moved != "" && build < bumpBuilds:
			if !closed(fmt.Sprintf("Main moved from %s to %s while the checks ran. The factory builds the trial again from the current main, so the checks run on the main it merges into.", ShortSHA(tr.Base), ShortSHA(l.Moved))) {
				return false
			}
		case l.Moved != "":
			skip(fmt.Sprintf("main moved under each of its %d trials", bumpBuilds))
			return closed(fmt.Sprintf("Main moved from %s to %s while the checks ran, as under each of the %d trials of this group. The factory closes this pull request, and the next bump tries the group again.", ShortSHA(tr.Base), ShortSHA(l.Moved), bumpBuilds))
		default:
			skip(fmt.Sprintf("pull request #%d did not merge: %s", tr.PR, l.Why))
			return closed("This pull request did not merge: " + l.Why)
		}
	}
}

// trialChecks waits for the checks of head and runs red ones once more:
// the result, and the head it judged.
func trialChecks(s bumpSteps, head string) (ChecksResult, string, error) {
	res, err := s.checks(head)
	if err != nil || res.State != ChecksFailure {
		return res, head, err
	}
	if head, err = s.rerun(head); err != nil {
		return res, head, err
	}
	res, err = s.checks(head)
	return res, head, err
}

// dropOf is the typed fact of a dropped group: trial tr's move and pull
// request, and its checks red after their one re-run. A card that adapts
// the code to the move is filed from it.
func dropOf(tr BumpTrial, red []FailedCheck) BumpDrop {
	return BumpDrop{Move: tr.Move, PR: tr.PR, Checks: red}
}

// retried are the drops of drops whose group moves to the dropped version
// again in moves.
func retried(moves []bump.Move, drops []BumpDrop) []BumpDrop {
	var out []BumpDrop
	for _, d := range drops {
		if slices.ContainsFunc(moves, func(m bump.Move) bool { return m.Group == d.Group && m.To == d.To }) {
			out = append(out, d)
		}
	}
	return out
}

// triedAgain names each earlier drop of a version that a bump tries
// again, "" for none.
func triedAgain(again []BumpDrop) string {
	if len(again) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nTried again: an earlier trial loop dropped these versions. The factory tries the same version again only by its checks, with no session, and that costs one run of the checks:\n")
	for _, d := range again {
		fmt.Fprintf(&b, "- %s: dropped on %s, after the checks %s failed on pull request #%d\n", moveText(d.Move), d.At.UTC().Format(time.DateOnly), checkNames(d.Checks), d.PR)
	}
	return strings.TrimRight(b.String(), "\n")
}

// bumpNote is a bump's routine run note in one line: the groups that
// moved, the groups dropped with their failed checks, the groups not
// tried to the end, the groups that wait for a member, and the versions
// tried again.
func bumpNote(moved []bump.Move, dropped []BumpDrop, skipped, waiting []string, again []BumpDrop) string {
	var parts []string
	add := func(head string, lines []string) {
		if len(lines) > 0 {
			parts = append(parts, head+strings.Join(lines, ", "))
		}
	}
	var m, d, a []string
	for _, mv := range moved {
		m = append(m, moveText(mv))
	}
	for _, dr := range dropped {
		d = append(d, fmt.Sprintf("%s (the checks %s failed on #%d)", moveText(dr.Move), checkNames(dr.Checks), dr.PR))
	}
	for _, dr := range again {
		a = append(a, moveText(dr.Move))
	}
	add("moved ", m)
	add("dropped ", d)
	add("not tried to the end: ", skipped)
	add("waiting for a member: ", waiting)
	add("tried again by one run of the checks, with no session: ", a)
	if len(parts) == 0 {
		return "moved no group"
	}
	return strings.Join(parts, "; ")
}

// moveText is move m as a report names it: the group, or the pin of a
// line of no group without its version, then its versions, or a new digest
// at the same version.
func moveText(m bump.Move) string {
	name, _ := strings.CutSuffix(m.Group, m.From)
	name = cmp.Or(strings.TrimRight(name, " :"), m.Group)
	if m.From == m.To {
		return name + " " + m.To + ": a new digest"
	}
	return name + " " + m.From + " → " + m.To
}

// checkNames are the names of checks, quoted and joined.
func checkNames(checks []FailedCheck) string {
	if len(checks) == 0 {
		return "of the head"
	}
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = fmt.Sprintf("%q", c.Name)
		if c.OnMain {
			names[i] += " (it fails on main too)"
		}
	}
	return strings.Join(names, ", ")
}

// Text is o as a report: what the loop did with the bump's pull request,
// each group it merged, each group it dropped with its failed checks,
// each group not tried to the end, each group that waits for a member, and
// each version tried again. With tails each failed check of a dropped
// group follows with its log's last lines.
func (o BumpOutcome) Text(tails bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The checks %s of pull request #%d, which moved every group, failed after one re-run. The factory closed it and deleted its branch. Then it tried each group alone on the current main, one after the other.\n", checkNames(o.Red), o.PR)
	if o.Stop != "" {
		fmt.Fprintf(&b, "\nThe trial loop stopped before its end: %s.\n", o.Stop)
	}
	var merged, dropped []string
	for _, tr := range o.Merged {
		merged = append(merged, fmt.Sprintf("%s, pull request #%d", moveText(tr.Move), tr.PR))
	}
	for _, d := range o.Dropped {
		dropped = append(dropped, fmt.Sprintf("%s, pull request #%d: the checks %s failed after one re-run", moveText(d.Move), d.PR, checkNames(d.Checks)))
	}
	for _, part := range []struct {
		head  string
		lines []string
	}{
		{"Merged, each alone", merged},
		{"Dropped, so main keeps the old version", dropped},
		{"Not tried to the end, so main keeps the old version", o.Skipped},
		{"A group moves only to a version that each of its lines has. These groups wait for a line", o.Waiting},
	} {
		if len(part.lines) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s:\n", part.head)
		for _, l := range part.lines {
			b.WriteString("- " + l + "\n")
		}
	}
	text := strings.TrimSpace(b.String()) + triedAgain(o.Again)
	if tails {
		for _, d := range o.Dropped {
			for _, c := range d.Checks {
				if c.Tail != "" {
					text += fmt.Sprintf("\n\nThe last lines of the log of check %q of %s:\n\n```text\n%s\n```", c.Name, d.Group, strings.TrimRight(c.Tail, "\n"))
				}
			}
		}
	}
	return text
}

// note is o as its routine run's note: the trial loop's stop, then
// bumpNote over the groups merged.
func (o BumpOutcome) note() string {
	moved := make([]bump.Move, len(o.Merged))
	for i, tr := range o.Merged {
		moved[i] = tr.Move
	}
	note := fmt.Sprintf("the checks %s of #%d failed after one re-run, so each group was tried alone: ", checkNames(o.Red), o.PR) + bumpNote(moved, o.Dropped, o.Skipped, o.Waiting, o.Again)
	if o.Stop != "" {
		note += "; the trial loop stopped: " + o.Stop
	}
	return note
}

// end is how the card of o's loop ends: as the decision that stopped it,
// failed when a step failed, done when a group merged, else closed.
func (o BumpOutcome) end() (final, reason string) {
	names := func(n int, of func(int) string) string {
		out := make([]string, n)
		for i := range out {
			out[i] = of(i)
		}
		return strings.Join(out, ", ")
	}
	merged := names(len(o.Merged), func(i int) string { return o.Merged[i].Move.Group })
	dropped := names(len(o.Dropped), func(i int) string { return o.Dropped[i].Group })
	switch {
	case o.Final != "":
		return o.Final, o.Stop
	case o.Stop != "":
		return "failed", "the trial loop stopped: " + o.Stop
	case len(o.Merged) > 0 && len(o.Dropped) > 0:
		return "done", fmt.Sprintf("the trial loop merged %s and dropped %s", merged, dropped)
	case len(o.Merged) > 0:
		return "done", "the trial loop merged " + merged
	case len(o.Dropped) > 0:
		return "closed", "the trial loop merged no group and dropped " + dropped
	}
	return "closed", "the trial loop merged no group"
}

// cardBumpSteps are the trial loop's steps as activities of the card's
// run, each with its own bound: the loop as a whole has none.
type cardBumpSteps struct{ t *taskRun }

func (s cardBumpSteps) bounded(timeout time.Duration) workflow.Context {
	return workflow.WithActivityOptions(s.t.ctx, followOptions(timeout, 0))
}

func (s cardBumpSteps) close(pr int64, why string) error {
	return workflow.ExecuteActivity(s.t.short, ActivityBumpClose, s.t.taskID, pr, why).Get(s.t.ctx, nil)
}

func (s cardBumpSteps) plan() (BumpPlan, error) {
	var p BumpPlan
	err := workflow.ExecuteActivity(s.bounded(bumpPlanTimeout()), ActivityBumpPlan, s.t.taskID).Get(s.t.ctx, &p)
	return p, err
}

func (s cardBumpSteps) open(group string) (BumpTrial, error) {
	var tr BumpTrial
	err := workflow.ExecuteActivity(s.bounded(routineRunBound()), ActivityBumpTrial, s.t.taskID, group).Get(s.t.ctx, &tr)
	return tr, err
}

func (s cardBumpSteps) checks(head string) (ChecksResult, error) {
	var res ChecksResult
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(s.t.ctx, s.t.checksOptions()), ActivityWaitChecks, s.t.taskID, head).Get(s.t.ctx, &res)
	return res, err
}

func (s cardBumpSteps) rerun(head string) (string, error) {
	err := workflow.ExecuteActivity(s.t.short, ActivityRerunChecks, s.t.taskID, head).Get(s.t.ctx, &head)
	return head, err
}

func (s cardBumpSteps) land(tr BumpTrial, head string) (BumpLanded, error) {
	var l BumpLanded
	err := workflow.ExecuteActivity(s.bounded(followWaitTimeout()), ActivityBumpLand, s.t.taskID, tr, head).Get(s.t.ctx, &l)
	return l, err
}

func (s cardBumpSteps) stopped() (string, string, bool) { return s.t.decided() }

// bumpTrials runs the trial loop of the bump card, whose pull request's
// checks failed after their one re-run (bumpLoop), records its end
// (BumpEnd) and ends the card. No session starts.
func (t *taskRun) bumpTrials() (string, error) {
	o := bumpLoop(cardBumpSteps{t}, t.pr.Number, t.bumpRed)
	if err := workflow.ExecuteActivity(t.short, ActivityBumpEnd, t.taskID, o).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the end of the trial loop", "task", t.taskID, "error", err)
	}
	return t.finish(o.end())
}

// bumpCard is the routine run that filed t, and whether t is the card of
// a routine of pass bump.
func (r *Runner) bumpCard(ctx context.Context, t Task) (RoutineRun, bool, error) {
	if t.Source != SourceRoutine {
		return RoutineRun{}, false, nil
	}
	run, ok, err := r.store.RoutineRunOfTask(ctx, t.ID)
	if err != nil || !ok {
		return run, false, err
	}
	rt, ok := r.cfg.Policy().Routine(run.Project, run.Routine)
	return run, ok && rt.Pass == policy.PassBump, nil
}

// bumpOf is bump card taskID: its task, repository and routine run.
func (r *Runner) bumpOf(ctx context.Context, taskID string) (Task, Repo, RoutineRun, error) {
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return Task{}, Repo{}, RoutineRun{}, err
	}
	run, ok, err := r.bumpCard(ctx, t)
	switch {
	case err != nil:
		return Task{}, Repo{}, RoutineRun{}, err
	case !ok:
		return Task{}, Repo{}, RoutineRun{}, terminalError("task %s is no card of a routine of pass bump", taskID)
	case r.Upstream == nil:
		return Task{}, Repo{}, RoutineRun{}, terminalError("the bump runs in the upstream pod, and this factoryd has none")
	}
	return t, repo, run, nil
}

// BumpPlan reads the plan of bump card taskID's trial loop on the current
// main: the lookup over main's files in the bump pod, and the routine's
// earlier drops of the versions it moves to. It copies nothing: each trial
// copies its own group's new pins, which the store holds already from the
// copy before the bump's pull request when the version is the same.
func (r *Runner) BumpPlan(ctx context.Context, taskID string) (BumpPlan, error) {
	_, repo, run, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return BumpPlan{}, err
	}
	_, main, err := r.bumpMain(ctx, repo)
	if err != nil {
		return BumpPlan{}, err
	}
	files := map[string][]byte{}
	for _, path := range bump.Files {
		files[path] = main[path]
	}
	res, err := r.Upstream.Bump(ctx, files, nil, "")
	if err != nil {
		return BumpPlan{}, err
	}
	drops, err := r.Routines.BumpDrops(ctx, run.Project, run.Routine)
	if err != nil {
		return BumpPlan{}, err
	}
	return BumpPlan{Groups: res.Report.Groups, Waiting: res.Report.Waiting, Again: retried(res.Report.Groups, drops)}, nil
}

// BumpTrial opens the trial of group on the current main for bump card
// taskID: the lookup that moves the group alone, with the copy of its new
// pins into the store (bumpLookup), its commit on the card's branch of the
// bot's fork, and its pull request. A pull request that an earlier attempt
// left open on the branch is closed first. A lookup that moves nothing of
// the group skips it.
func (r *Runner) BumpTrial(ctx context.Context, taskID, group string) (BumpTrial, error) {
	t, repo, _, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return BumpTrial{}, err
	}
	base, main, err := r.bumpMain(ctx, repo)
	if err != nil {
		return BumpTrial{}, err
	}
	l, err := r.bumpLookup(ctx, main, group)
	if err != nil {
		return BumpTrial{}, err
	}
	tr := BumpTrial{Move: bump.Move{Group: group}, Base: base}
	if len(l.want) == 0 {
		tr.Skip = "on main " + ShortSHA(base) + " " + noMove(l.refused, l.findings)
		return tr, nil
	}
	if i := slices.IndexFunc(l.res.Report.Groups, func(m bump.Move) bool { return m.Group == group }); i >= 0 {
		tr.Move = l.res.Report.Groups[i]
	}
	fork, branch := r.forgejo.Fork(repo), taskBranch(t)
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return BumpTrial{}, err
	}
	if left, err := r.forgejo.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, fork, branch); err != nil {
		return BumpTrial{}, err
	} else if left != nil {
		if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, left.Number); err != nil {
			return BumpTrial{}, err
		}
	}
	if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return BumpTrial{}, err
	}
	if err := r.forgejo.SyncFork(ctx, fork); err != nil {
		return BumpTrial{}, err
	}
	changes, err := fileChanges(ctx, r.forgejo, fork, prBase, l.want, nil)
	if err != nil {
		return BumpTrial{}, err
	}
	title := "Move " + moveText(tr.Move) + ", alone"
	if tr.Head, err = r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, prBase, branch, Attribution{Role: "routine", Task: t.ID}, title, changes); err != nil {
		return BumpTrial{}, err
	}
	text := fmt.Sprintf("The checks of pull request #%d, which moved every group, failed after one re-run. This pull request tries one group alone on main %s: %s. The factory merges it when its checks pass after at most one re-run. Else it closes it, and main keeps the old version.\n\n%s\n\nOpened by the factory for card #%d.",
		t.PRNumber, ShortSHA(base), moveText(tr.Move), l.text(), t.IssueNumber)
	pr, err := r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, prBase, title, r.untrusted(t, text))
	if err != nil {
		return BumpTrial{}, errors.Join(err, r.forgejo.DeleteBranch(context.WithoutCancel(ctx), fork.Owner, fork.Name, branch))
	}
	tr.PR = pr.Number
	return tr, nil
}

// BumpLand merges trial tr of bump card taskID at head, the head its
// checks passed on, as factory-merge with the project's merge token, when
// main still stands at the trial's base, so the checks ran on the main the
// move merges into: else it answers main's new head, and the loop builds
// the trial again. It merges only on the project's merge rule auto. After
// the merge it deletes the branch.
func (r *Runner) BumpLand(ctx context.Context, taskID string, tr BumpTrial, head string) (BumpLanded, error) {
	t, repo, _, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return BumpLanded{}, err
	}
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil {
		return BumpLanded{}, err
	}
	token := r.forgejo.Access(p).Merge
	switch {
	case !ok || token == "":
		return BumpLanded{Why: "the factory holds no merge token for " + t.Repository}, nil
	case p.MergeRule != policy.MergeAuto:
		return BumpLanded{Why: "the project's merge rule is " + cmp.Or(p.MergeRule, policy.MergeHuman) + ", and the trial loop merges only on the rule auto"}, nil
	}
	now, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, prBase)
	if err != nil {
		return BumpLanded{}, fmt.Errorf("main's head: %w", err)
	}
	if now != tr.Base {
		return BumpLanded{Moved: now}, nil
	}
	why := r.forgejo.As(MergeUser, token).LandPullRequest(ctx, repo, tr.PR, Attribution{Role: "routine", Task: t.ID}, "Move "+moveText(tr.Move)+", alone", headVet(head))
	pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, tr.PR)
	if err != nil {
		return BumpLanded{}, err
	}
	if !pr.Merged {
		return BumpLanded{Why: cmp.Or(why, fmt.Sprintf("pull request #%d was closed without a merge", tr.PR))}, nil
	}
	fork := r.forgejo.Fork(repo)
	if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, taskBranch(t)); err != nil {
		log.Printf("task %s: delete the branch of merged trial #%d: %v", taskID, tr.PR, err)
	}
	return BumpLanded{Merged: true}, nil
}

// BumpClose closes pull request pr of bump card taskID with why as its
// comment, and deletes the card's branch on the bot's fork. A closed pull
// request and a gone branch are no error.
func (r *Runner) BumpClose(ctx context.Context, taskID string, pr int64, why string) error {
	t, repo, _, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return err
	}
	if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, pr, why); err != nil {
		return err
	}
	if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, pr); err != nil {
		return err
	}
	fork := r.forgejo.Fork(repo)
	return r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, taskBranch(t))
}

// BumpEnd records the end of bump card taskID's trial loop: its note as
// the routine run's note, and each dropped group in the routine's memory
// with its checks and their logs' last lines (EndBumpTrials), then the
// whole report with those lines as a comment on the card.
func (r *Runner) BumpEnd(ctx context.Context, taskID string, o BumpOutcome) error {
	t, repo, run, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return err
	}
	at := r.Clock()
	for i := range o.Dropped {
		o.Dropped[i].At = at
	}
	if err := r.Routines.EndBumpTrials(ctx, run.Project, run.Routine, run.Run, o.note(), o.Dropped); err != nil {
		return err
	}
	return r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, t.IssueNumber, r.untrusted(t, o.Text(true)))
}
