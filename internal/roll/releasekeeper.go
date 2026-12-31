package roll

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// Hold is what holds a project's production now: the groups open on main,
// since the clock's start. DeployNow is the commit an approver's Deploy
// now released, DeployAt its press, zero when no window stands.
type Hold struct {
	Since     time.Time
	Groups    []gateresults.Group
	DeployNow string
	DeployAt  time.Time
}

func (h Hold) Held() bool { return len(h.Groups) > 0 }

// HoldAskAfter is how long production waits on open plans before the
// keeper asks a person, and again after each ask (decision 5).
const HoldAskAfter = 6 * time.Hour

// promoteJob is the job of a project's main run that asks /release and
// rolls prod (the template's ci.yml).
const promoteJob = "promote"

// ReplanChoice reads a replan answer's value: the plan, and whether its
// merged cards come off main first.
func ReplanChoice(value string) (plan string, takeOff bool, ok bool) {
	answer, plan, _ := strings.Cut(value, ":")
	if plan == "" || answer != factoryd.AnswerReplanOnTop && answer != factoryd.AnswerTakeOffMain {
		return "", false, false
	}
	return plan, answer == factoryd.AnswerTakeOffMain, true
}

// ReleaseStore is what the ReleaseKeeper reads and writes.
type ReleaseStore interface {
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
	OpenGroups(ctx context.Context) (map[string][]gateresults.Group, error)
	Release(ctx context.Context, repository string) (factoryd.Release, error)
	Releases(ctx context.Context) ([]factoryd.Release, error)
	PutReleaseHold(ctx context.Context, repository string, since, asked, was, wasHeld time.Time) (bool, error)
	SetDeployNow(ctx context.Context, repository, commit string, since time.Time, ended kernel.Event) error
	EndReleaseHold(ctx context.Context, repository string, ended kernel.Event) error
	ClearToldHeld(ctx context.Context, repository, commit string) error
	FixesMergedSince(ctx context.Context, repository string, since time.Time) ([]kernel.Task, error)
	NewestAskCase(ctx context.Context, taskID string) (cases.Case, error)
	SetAskInfo(ctx context.Context, taskID, source, info string) error
	SetCaseFacts(ctx context.Context, id int64, facts map[string]any) error
	PlanCards(ctx context.Context, plan string) ([]kernel.Task, error)
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	ChainCard(ctx context.Context, repository, source string) (kernel.Task, bool, error)
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
	CreateTask(ctx context.Context, t kernel.Task) error
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	EndClosed(ctx context.Context, id string, from []string, reason string) error
}

// ReleaseKeeper keeps production's hold while a plan is open on main, for
// the factory's own repository Own and for each project whose CI asks
// /release: the hold's clock, a person asked after HoldAskAfter or at once
// when a fix merges, the hold's end once no plan is open, a promote job
// told held run again, and Deploy now.
type ReleaseKeeper struct {
	Store    ReleaseStore
	Forgejo  *forge.Forgejo
	Timeline *factoryd.Timeline
	Own      kernel.Repo
	Now      func() time.Time
}

// Pass keeps the hold of Own and of every project whose CI asked /release.
// One repository's error is logged and the rest go on; the errors are
// joined.
func (k *ReleaseKeeper) Pass(ctx context.Context) error {
	rows, err := k.Store.Releases(ctx)
	if err != nil {
		return err
	}
	all, err := k.Store.OpenGroups(ctx)
	if err != nil {
		return err
	}
	own := k.Own.String()
	kept := map[string]factoryd.Release{own: {Repository: own}}
	for _, r := range rows {
		if r.Repository == own || !r.AsksAt.IsZero() {
			kept[r.Repository] = r
		}
	}
	var errs []error
	for _, repository := range slices.Sorted(maps.Keys(kept)) {
		if err := k.keep(ctx, kept[repository], all[repository]); err != nil {
			log.Printf("release keeper: %s: %v", repository, err)
			errs = append(errs, fmt.Errorf("%s: %w", repository, err))
		}
	}
	return errors.Join(errs...)
}

// keep is one repository's pass over its row as read: the hold while
// groups are open on its main, else its end where a clock runs (the ask
// closed first, so a failed close leaves the hold for the next pass; one
// Forgejo refuses for good does not, and its card ends closed), then a
// promote job to run again. A promote job told held runs again once no
// group is open, or while one is when its commit is Deploy now's; at the
// hold's end an empty ToldHeld is unknown (a failed ask record leaves it
// unwritten), so the newest run's promote job runs again. Own's roll is
// the roller's.
func (k *ReleaseKeeper) keep(ctx context.Context, row factoryd.Release, groups []gateresults.Group) error {
	// at Postgres's precision, so a time this pass writes reads back equal
	now, repository := k.Now().Truncate(time.Microsecond), row.Repository
	var err error
	ended := false
	switch {
	case len(groups) > 0:
		err = k.hold(ctx, row, groups, now)
	case !row.HeldSince.IsZero():
		const gone = "No plan is open on main any more, so production goes ahead. Closing this issue."
		if err := k.withdrawAsk(ctx, repository, gone); err != nil {
			return err
		}
		if err := k.closeAsk(ctx, repository, gone); factoryd.ForgejoTerminal(err) {
			log.Printf("release keeper: %s: Forgejo refused the ask's close for good: %v; the hold ends without it", repository, err)
		} else if err != nil {
			return err
		}
		if err := k.Store.EndReleaseHold(ctx, repository, released(repository, "closed", row.HeldSince, now, kernel.FactoryDecider, kernel.ViaFactoryd, "", "")); err != nil {
			return err
		}
		ended = true
	}
	switch {
	case repository == k.Own.String(), row.ToldHeld == "" && !ended, len(groups) > 0 && row.ToldHeld != row.DeployNow:
		return err
	}
	return errors.Join(err, k.promoteAgain(ctx, repository, row.ToldHeld, len(groups) > 0))
}

// hold starts the clock of row's hold at the first merge unless it runs,
// and asks a person: a standing ask that has its issue hears of each new
// fix; else a new ask is filed once a fix merged, or once HoldAskAfter
// passed since the clock's start and since the last ask or its close. The
// ask's time is written first, only where the row's ask and clock are
// still the ones this pass read, and the ask goes out only where that write
// landed, so a Deploy now or another pass meanwhile wins. An ask that does
// not go out puts its time back; a note Forgejo refuses for good keeps it,
// so the next comes HoldAskAfter later, not each minute. A new ask whose
// time is gone from the row once filed was overtaken by a Deploy now, and
// closes.
func (k *ReleaseKeeper) hold(ctx context.Context, row factoryd.Release, groups []gateresults.Group, now time.Time) error {
	repository, since := row.Repository, row.HeldSince
	if since.IsZero() {
		since = groups[0].FirstMerge
		if since.IsZero() {
			since = now
		}
		if landed, err := k.Store.PutReleaseHold(ctx, repository, since, row.AskedAt, row.AskedAt, row.HeldSince); err != nil || !landed {
			return err
		}
	}
	card, filed, err := k.Store.ChainCard(ctx, repository, kernel.SourceProductionHeld)
	if err != nil {
		return err
	}
	standing := filed && !kernel.Final(card.Status)
	from := since
	if row.AskedAt.After(from) {
		from = row.AskedAt
	}
	fixes, err := k.Store.FixesMergedSince(ctx, repository, from)
	if err != nil {
		return err
	}
	last := row.AskedAt
	if filed && card.FinishedAt != nil && card.FinishedAt.After(last) {
		last = *card.FinishedAt
	}
	due := now.Sub(since) >= HoldAskAfter && (last.IsZero() || now.Sub(last) >= HoldAskAfter)
	if standing {
		if err := k.refreshFacts(ctx, card, groups, since); err != nil {
			return err
		}
	}
	if len(fixes) == 0 && (standing || !due) {
		return nil
	}
	p, err := k.project(ctx, repository)
	if err != nil {
		return err
	}
	repo := p.Repo()
	var q cases.HumanQuestion
	var held []plans.HoldPlan
	if !standing {
		if q, held, err = k.question(ctx, p.Name, since, now, groups, fixes); err != nil {
			return err
		}
	}
	if landed, err := k.Store.PutReleaseHold(ctx, repository, since, now, row.AskedAt, since); err != nil || !landed {
		return err
	}
	switch {
	case standing && card.IssueNumber != 0:
		comment := "Fixes " + fixRefs(fixes) + " merged too and wait for production."
		if len(fixes) == 1 {
			comment = "Fix " + fixRefs(fixes) + " merged too and waits for production."
		}
		err = k.Forgejo.CommentOnce(ctx, repo.Owner, repo.Name, card.IssueNumber, comment)
	case standing:
		// a card that waits for its face has no issue to say it on
	default:
		_, err = factoryd.EscalateToHumanWith(ctx, k.Store, k.Forgejo, repo, q, "the production hold", kernel.Task{Source: kernel.SourceProductionHeld},
			HoldFacts(held, since))
	}
	if factoryd.ForgejoTerminal(err) {
		log.Printf("release keeper: %s: Forgejo refused the standing ask's note for good: %v; the next ask comes after %s", repository, err, hours(HoldAskAfter))
		return nil
	}
	if err != nil {
		// a stop cancels ctx between the write and the filing; the time goes back all the same
		if _, undo := k.Store.PutReleaseHold(context.WithoutCancel(ctx), repository, since, row.AskedAt, now, since); undo != nil {
			log.Printf("release keeper: %s: put the ask's time back: %v", repository, undo)
		}
		return err
	}
	if standing {
		return nil
	}
	fresh, err := k.Store.Release(ctx, repository)
	if err != nil || fresh.AskedAt.Equal(now) {
		return err
	}
	sent := "main"
	if fresh.DeployNow != "" {
		sent = "main at commit " + textutil.ShortSHA(fresh.DeployNow)
	}
	overtaken := "Deploy now sent " + sent + " to production while this ask was filed. Closing this issue."
	if err := k.withdrawAsk(ctx, repository, overtaken); err != nil {
		return err
	}
	return k.closeAsk(ctx, repository, overtaken)
}

// refreshFacts writes the hold as it stands now on the facts of the standing
// ask's live case, so a plan that joined the hold is named there and on the ask's face.
func (k *ReleaseKeeper) refreshFacts(ctx context.Context, card kernel.Task, groups []gateresults.Group, since time.Time) error {
	c, err := k.Store.NewestAskCase(ctx, card.ID)
	if err != nil || c.ID == 0 {
		return err
	}
	plans, err := k.holdPlans(ctx, groups)
	if err != nil {
		return err
	}
	err = k.Store.SetCaseFacts(ctx, c.ID, HoldFacts(plans, since))
	if errors.Is(err, kernel.ErrNotFound) {
		return nil // the case ended since the read: nothing to refresh
	}
	if err != nil {
		return err
	}
	return k.Store.SetAskInfo(ctx, card.ID, kernel.SourceProductionHeld, holdInfo(plans))
}

// question is the hold's ask on project name (HoldQuestion), over the
// open plans of groups as the hold stands.
func (k *ReleaseKeeper) question(ctx context.Context, name string, since, now time.Time, groups []gateresults.Group, fixes []kernel.Task) (cases.HumanQuestion, []plans.HoldPlan, error) {
	plans, err := k.holdPlans(ctx, groups)
	if err != nil {
		return cases.HumanQuestion{}, nil, err
	}
	return HoldQuestion(name, since, now, groups, fixes, plans), plans, nil
}

// HoldQuestion is the hold's ask on project name: after its hours, or
// naming the fixes merged while held first; the open plans with what each
// waits on; wait, deploy anyway, and the two replans of groups[0], the
// plan that holds longest (OpenGroups orders by first merge). Within
// MaxChoices, the other plans are named, to be replanned from their
// drawers.
func HoldQuestion(name string, since, now time.Time, groups []gateresults.Group, fixes []kernel.Task, held []plans.HoldPlan) cases.HumanQuestion {
	b := cases.SourceBriefs[kernel.SourceProductionHeld](cases.BriefFacts{Name: name})
	q := cases.HumanQuestion{
		Ask:     b.Title,
		Choices: []cases.QuestionChoice{{Value: factoryd.AnswerHoldWait, Label: cases.Choices(cases.KeyPark)[0].Label}, cases.Choices(cases.ActDeployNow)[0]},
	}
	why := []string{fmt.Sprintf("Production of %s has waited %s: %s.", name, hours(now.Sub(since)), factoryd.HoldReason(groups))}
	if len(fixes) > 0 {
		merged := "Fixes " + fixRefs(fixes)
		if len(fixes) == 1 {
			merged = "Fix " + fixRefs(fixes)
		}
		why = append(why, merged+" merged, but production is held.")
		for _, f := range fixes {
			what := "a red main"
			if f.Source == kernel.SourceAlert {
				what = "an alert"
			}
			why = append(why, fmt.Sprintf("#%d fixes %s.", f.IssueNumber, what))
		}
	}
	q.Why = b.Why
	for _, g := range groups[:1] {
		q.Choices = append(q.Choices,
			cases.QuestionChoice{Value: factoryd.AnswerReplanOnTop + ":" + g.Plan, Label: fmt.Sprintf("Replan plan #%d on top", g.Issue)},
			cases.QuestionChoice{Value: factoryd.AnswerTakeOffMain + ":" + g.Plan, Label: fmt.Sprintf("Take plan #%d off main and replan", g.Issue)})
	}
	q.Happened = fmt.Sprintf("Production of %s has waited %s: %s.", name, hours(now.Sub(since)), factoryd.HoldReason(groups))
	if len(held) == 1 {
		q.Happened = fmt.Sprintf("Production of %s has waited %s for %s, which has %d of %d cards merged.", name, hours(now.Sub(since)), cardfaces.PlanWords(held[0].Name, held[0].Issue), held[0].Merged, held[0].Total)
	}
	q.Waits = fmt.Sprintf("Production of %s stays held while %s.", name, factoryd.HoldReason(groups))
	q.Info = strings.Join(append(why, fmt.Sprintf("Merged is not live: while a plan is open on main, no merge of %s goes to production. Production has waited since %s.",
		name, q.Moments.Say(since, kernel.LayoutStamp))), " ") + "\n\n" + holdInfo(held)
	return q
}

// holdInfo is the ask's info: the open plans and what each waits on, what
// each answer does, and the plans beside the longest-held, which are
// replanned from their drawers.
func holdInfo(held []plans.HoldPlan) string {
	info := []string{"The open plans and what each waits on:"}
	var others []string
	for i, plan := range held {
		waits := "waits for the plan to close"
		if len(plan.WaitsOn) > 0 {
			on := make([]string, len(plan.WaitsOn))
			for i, w := range plan.WaitsOn {
				on[i] = fmt.Sprintf("#%d (%s)", w.Issue, w.Status)
			}
			waits = "waits on " + strings.Join(on, ", ")
		}
		info = append(info, fmt.Sprintf("- %s: %d of %d cards merged; %s.", cardfaces.PlanWords(plan.Name, plan.Issue), plan.Merged, plan.Total, waits))
		if i > 0 {
			others = append(others, fmt.Sprintf("#%d", plan.Issue))
		}
	}
	out := strings.Join(info, "\n") + "\n\nNot now keeps production held, and this card waits for your answer. " +
		"Deploy now sends main as it is to production, half-built plans included. Replan on top plans the rest again on top of what is merged. " +
		"Take it off main and replan reverts the plan's merged cards first, so production goes ahead without them."
	switch len(others) {
	case 0:
	case 1:
		out += "\n\nPlan " + others[0] + " is open on main too: replan it from its drawer."
	default:
		out += "\n\nPlans " + textutil.AndList(others) + " are open on main too: replan them from their drawers."
	}
	return out
}

// holdPlans are the open plans of groups as the hold stands: each one's
// merged and total cards and the cards it waits on, by issue.
func (k *ReleaseKeeper) holdPlans(ctx context.Context, groups []gateresults.Group) ([]plans.HoldPlan, error) {
	held := make([]plans.HoldPlan, len(groups))
	for i, g := range groups {
		cards, err := factoryd.PlanWaits(ctx, k.Store, g.Plan)
		if err != nil {
			return nil, err
		}
		cards = slices.DeleteFunc(cards, func(c kernel.Task) bool { return c.Status == "merged" || c.Status == "done" || c.Status == "closed" })
		slices.SortFunc(cards, func(a, b kernel.Task) int { return cmp.Compare(a.IssueNumber, b.IssueNumber) })
		merged, total := g.Merged()
		held[i] = plans.HoldPlan{Issue: g.Issue, Name: g.Name, Merged: merged, Total: total, WaitsOn: make([]plans.HoldWait, len(cards))}
		for j, c := range cards {
			held[i].WaitsOn[j] = plans.HoldWait{Issue: c.IssueNumber, Status: c.Status}
		}
	}
	return held, nil
}

// HoldFacts are the facts of the roll-held case: the plans and the hold's start.
func HoldFacts(held []plans.HoldPlan, since time.Time) map[string]any {
	return map[string]any{"plans": held, "held_since": since.UTC().Format(time.RFC3339)}
}

// fixRefs are the fixes' issues as a person reads them: "#40 and #41".
func fixRefs(fixes []kernel.Task) string {
	refs := make([]string, len(fixes))
	for i, f := range fixes {
		refs[i] = fmt.Sprintf("#%d", f.IssueNumber)
	}
	return textutil.AndList(refs)
}

// hours is d in whole hours: "1 hour", "6 hours".
func hours(d time.Duration) string { return textutil.Plural(int(d/time.Hour), "hour", "hours") }

// promoteAgain runs a promote job again once its run finished, so it asks
// /release again and promotes; told is the commit a promote job was told
// held. While held, told is Deploy now's commit: its newest run's job runs,
// wherever main moved since. Once the hold ended, only main's newest run's
// does: a newer commit clears told, since its own run asks, and an empty
// told is unknown, so the newest run's job runs. A told commit with no run
// is cleared, and so is one whose run is not promotable: a repair or the next
// commit asks for itself. Forgejo without a re-run, or refusing it for good, is logged
// and clears told; another failure keeps it for the next pass.
func (k *ReleaseKeeper) promoteAgain(ctx context.Context, repository, told string, held bool) error {
	p, runs, err := k.pushRuns(ctx, repository)
	if err != nil {
		return err
	}
	if held {
		runs = slices.DeleteFunc(runs, func(r forge.ActionRun) bool { return r.CommitSHA != told })
	}
	run := newestMain(runs)
	switch {
	case told != "" && (run == nil || run.CommitSHA != told):
		return k.Store.ClearToldHeld(ctx, repository, told)
	case run == nil || !run.Finished():
		return nil
	}
	may, err := k.promotable(ctx, p, *run)
	if err != nil {
		return err
	}
	if may {
		err = k.rerunPromote(ctx, p, *run)
	} else {
		log.Printf("release keeper: %s: run %d is red or its roll of prod was taken back: production waits for main's next run", repository, run.ID)
	}
	if errors.Is(err, forge.ErrNoRerun) || errors.Is(err, kube.ErrRefused) {
		log.Printf("release keeper: %s: %v: production waits for main's next run", repository, err)
	} else if err != nil {
		return err
	}
	if told == "" {
		return nil
	}
	return k.Store.ClearToldHeld(ctx, repository, told)
}

// promotable reports whether finished run may still go to prod: it is green, and
// the branch deploy does not say that its roll of prod was taken back. A run that
// a newer one overtook ends green after such a revert.
func (k *ReleaseKeeper) promotable(ctx context.Context, p kernel.Project, run forge.ActionRun) (bool, error) {
	if run.Status != "success" {
		return false, nil
	}
	repo := p.Repo()
	_, subject, err := k.Forgejo.LatestCommitSubject(ctx, repo.Owner, repo.Name, factoryd.DeployBranch, "deploy/prod")
	if errors.Is(err, kernel.ErrNotFound) { // prod was never rolled
		return true, nil
	}
	return err == nil && subject != factoryd.RevertedSubject("prod", run.CommitSHA), err
}

// rerunPromote re-runs run's promote job, and no other. A job list Forgejo
// does not serve (before Forgejo 17) answers ErrNoRerun; a run without a
// promote job has nothing to run again.
func (k *ReleaseKeeper) rerunPromote(ctx context.Context, p kernel.Project, run forge.ActionRun) error {
	repo, token := p.Repo(), k.Forgejo.Access(p).Actions
	jobs, err := k.Forgejo.ActionRunJobs(ctx, token, repo.Owner, repo.Name, run.ID)
	if errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("jobs of run %d of %s: %w: %v", run.ID, repo, forge.ErrNoRerun, err)
	}
	if err != nil {
		return err
	}
	i := slices.IndexFunc(jobs, func(j forge.ActionJob) bool { return j.Name == promoteJob })
	if i < 0 {
		log.Printf("release keeper: %s: run %d has no %s job to run again", repo, run.ID, promoteJob)
		return nil
	}
	return k.Forgejo.RerunActionJob(ctx, token, repo.Owner, repo.Name, jobs[i].ID)
}

// Hold is what holds repository's production now: zero unless it is Own
// or its CI asks /release, and a plan is open on its main. Since is the
// clock's start, the first merge until a pass wrote it.
func (k *ReleaseKeeper) Hold(ctx context.Context, repository string) (Hold, error) {
	row, err := k.Store.Release(ctx, repository)
	if err != nil || repository != k.Own.String() && row.AsksAt.IsZero() {
		return Hold{}, err
	}
	all, err := k.Store.OpenGroups(ctx)
	if err != nil || len(all[repository]) == 0 {
		return Hold{}, err
	}
	groups := all[repository]
	since := row.HeldSince
	if since.IsZero() {
		since = groups[0].FirstMerge
	}
	var pressed time.Time
	if row.DeployNow != "" {
		pressed = row.HeldSince
	}
	return Hold{Since: since, Groups: groups, DeployNow: row.DeployNow, DeployAt: pressed}, nil
}

// DeployNow releases main's newest push commit of held repository to
// production, by whom, via what and decided by whom: the commit, the
// clock's restart, the cleared ask and the ended hold's fact in one
// write, the standing ask closed. The roller, /release and the next Pass
// do the rest. A newest run that concluded red refuses
// (ErrMainRed); one still running is taken.
func (k *ReleaseKeeper) DeployNow(ctx context.Context, repository, by, via, decider string) (string, error) {
	h, err := k.Hold(ctx, repository)
	if err != nil {
		return "", err
	}
	if !h.Held() {
		return "", factoryd.ErrNotHeld
	}
	_, runs, err := k.pushRuns(ctx, repository)
	if err != nil {
		return "", err
	}
	head := newestMain(runs)
	if head == nil {
		return "", fmt.Errorf("main of %s has no push run, so no commit can go to production: push to main first", repository)
	}
	if head.Status == "failure" || head.Status == "cancelled" {
		return "", factoryd.ErrMainRed{Commit: head.CommitSHA}
	}
	now, commit := k.Now(), head.CommitSHA
	if err := k.Store.SetDeployNow(ctx, repository, commit, now, released(repository, "deploy_now", h.Since, now, by, via, commit, decider)); err != nil {
		return "", err
	}
	who := by
	if decider == "agent" {
		who = "The factory agent"
	}
	note := fmt.Sprintf("%s chose Deploy now: main at commit %s goes to production. Closing this issue.", who, textutil.ShortSHA(commit))
	if err := k.closeAsk(ctx, repository, note); err != nil {
		log.Printf("release keeper: %s: close the ask after Deploy now: %v", repository, err)
	}
	return commit, nil
}

// project is repository's project, an error without one.
func (k *ReleaseKeeper) project(ctx context.Context, repository string) (kernel.Project, error) {
	p, ok, err := k.Store.ProjectByRepository(ctx, repository)
	if err == nil && !ok {
		err = fmt.Errorf("no project has the repository %s", repository)
	}
	return p, err
}

// MainCommit is main's newest push commit of repository, "" without a
// push run. The panel compares a standing Deploy now with it.
func (k *ReleaseKeeper) MainCommit(ctx context.Context, repository string) (string, error) {
	_, runs, err := k.pushRuns(ctx, repository)
	if err != nil {
		return "", err
	}
	if head := newestMain(runs); head != nil {
		return head.CommitSHA, nil
	}
	return "", nil
}

// pushRuns are repository's project and its newest push runs, read with
// the project's Actions token.
func (k *ReleaseKeeper) pushRuns(ctx context.Context, repository string) (kernel.Project, []forge.ActionRun, error) {
	p, err := k.project(ctx, repository)
	if err != nil {
		return kernel.Project{}, nil, err
	}
	repo := p.Repo()
	runs, err := k.Forgejo.ActionRuns(ctx, k.Forgejo.Access(p).Actions, repo.Owner, repo.Name,
		url.Values{"event": {"push"}, "limit": {strconv.Itoa(forge.RunsPage)}})
	return p, runs, err
}

// withdrawAsk ends the live case of repository's standing ask for the
// reason comment gives, before closeAsk closes its issue: a cause that is
// gone, not a human's Deploy now.
func (k *ReleaseKeeper) withdrawAsk(ctx context.Context, repository, comment string) error {
	card, ok, err := k.Store.ChainCard(ctx, repository, kernel.SourceProductionHeld)
	if err != nil || !ok || kernel.Final(card.Status) {
		return err
	}
	return k.Timeline.WithdrawAsk(ctx, card, comment, nil)
}

// closeAsk closes repository's standing ask with comment, where one stands.
// An issue Forgejo refuses to close for good (deleted, refused) ends the
// card closed in the store all the same, for the comment's first sentence
// (cases.CloseBodyReason), so a later hold files its own asks; the refusal is
// still the error.
func (k *ReleaseKeeper) closeAsk(ctx context.Context, repository, comment string) error {
	card, ok, err := k.Store.ChainCard(ctx, repository, kernel.SourceProductionHeld)
	if err != nil || !ok || kernel.Final(card.Status) {
		return err
	}
	err = factoryd.CloseIssueAsFactory(ctx, k.Store, k.Forgejo, card, comment)
	if !factoryd.ForgejoTerminal(err) {
		return err
	}
	if end := k.Store.EndClosed(ctx, card.ID, []string{card.Status}, cases.CloseBodyReason(comment)); end != nil {
		return end
	}
	return err
}

// released is the end of repository's hold, held since since: how, by
// actor via via, and Deploy now's commit and who decided it. The fact's
// identity is the repository and the instant the hold began, so however
// often passes or retries write the same hold's end, one row stands;
// hours is the precise wait, never a truncated whole. The store writes
// it with the state it closes, in one transaction: a failed write
// changes neither, and the next pass or press records the hold's end as
// it then happens.
func released(repository, how string, since, now time.Time, actor, via, commit, decider string) kernel.Event {
	fact := metrics.HoldIntervalFact{Repository: repository, HeldSince: since, How: how, Hours: now.Sub(since).Hours()}
	event := fact.Event()
	event.At, event.Actor, event.Via = now, actor, via
	if commit != "" {
		event.Detail["commit"] = commit
	}
	if decider != "" {
		event.Detail["decider"] = decider
	}
	return event
}
