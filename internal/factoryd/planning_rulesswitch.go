package factoryd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// RulesFileOf is the rule file the project of repository names in its
// architect block, "" for none.
func RulesFileOf(v policy.Version, repository string) string {
	if _, p, ok := v.ProjectOf(repository); ok && p.Architect != nil {
		return p.Architect.File
	}
	return ""
}

// rulesSwitchID is the id of plan root's switch card of key: the plan's
// revision at its start, or the architect's case inside it.
func rulesSwitchID(root, key string) string {
	sum := sha256.Sum256([]byte(kernel.SourceRulesSwitch + " " + root + " " + key))
	return "t-" + hex.EncodeToString(sum[:6])
}

// RulesSwitchCard is the brief of the card of switch pull request number,
// which adds plan to the off list of file under rules.
func RulesSwitchCard(plan, file string, rules []string, number int64) brief.Text {
	b := cases.SourceBriefs[kernel.SourceRulesSwitch](cases.BriefFacts{Name: plan})
	b.Body = fmt.Sprintf("factoryd opened pull request #%d: it adds the plan to the list off of %s under %s. Its merge switches these structure rules off for the plan's cards, "+
		"and the architect's audit at the plan's end switches them on again.\n", number, file, strings.Join(rules, ", "))
	return b
}

// rulesSwitches are the open switch cards of plan root t that each card of
// revision p waits on: the rules p switches off that neither main's rule
// file nor an open switch holds for t get a new switch card, keyed by
// revision. A revision that switches no rule off waits on none, and ends
// the rules of an earlier one (rulesEnded).
func (r *planning) rulesSwitches(ctx context.Context, t kernel.Task, repo kernel.Repo, revision int, p plans.Plan) ([]kernel.Task, error) {
	if p.Spec == nil || len(p.Spec.RulesOff) == 0 {
		return nil, r.rulesEnded(ctx, t)
	}
	file := RulesFileOf(r.cfg.Policy(), t.Repository)
	if file == "" {
		return nil, fmt.Errorf("plan %s switches structure rules off, and its project names no rule file", t.ID)
	}
	held, open, err := r.heldOff(ctx, t, repo, file)
	if err != nil {
		return nil, err
	}
	var missing []string
	if !slices.Contains(held, plans.RulesAll) {
		missing = slices.DeleteFunc(slices.Clone(p.Spec.RulesOff), func(rule string) bool { return slices.Contains(held, rule) })
	}
	if len(missing) == 0 {
		return open, nil
	}
	sw, _, err := r.openRulesSwitch(ctx, t, repo, file, missing, rulesSwitchID(t.ID, fmt.Sprintf("revision %d", revision)), true)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(open, func(k kernel.Task) bool { return k.ID == sw.ID }) {
		open = append(open, sw)
	}
	return open, nil
}

// heldOff are the rules plan root t holds off, in file on main or on the
// head of one of its switch cards that are not done, and those cards.
func (r *planning) heldOff(ctx context.Context, t kernel.Task, repo kernel.Repo, file string) ([]string, []kernel.Task, error) {
	b, err := r.forgejo.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, file)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, nil, err
	}
	var held []string
	if err == nil {
		off, err := codehealth.RulesOff(b)
		if err != nil {
			return nil, nil, err
		}
		held = codehealth.HeldBy(off, t.ID)
	}
	open, err := r.openSwitches(ctx, t.ID)
	if err != nil {
		return nil, nil, err
	}
	fork := r.forgejo.Fork(repo)
	for _, k := range open {
		b, err := r.forgejo.FileAt(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(k), file)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		off, err := codehealth.RulesOff(b)
		if err != nil {
			return nil, nil, err
		}
		held = append(held, codehealth.HeldBy(off, t.ID)...)
	}
	return held, open, nil
}

// openSwitches are plan root's switch cards that are not done or closed.
func (r *planning) openSwitches(ctx context.Context, root string) ([]kernel.Task, error) {
	children, err := r.store.TasksByParent(ctx, root)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(children, func(k kernel.Task) bool {
		return k.Source != kernel.SourceRulesSwitch || kernel.Final(k.Status)
	}), nil
}

// openRulesSwitch opens the pull request that adds plan root t to the off
// list of file under rules, from main's file, and files its card id
// through FileFactoryPRTask: no model takes part. The id is fixed by its
// caller, so a retry finds the card, the pull request or the branch it
// left, and a card that ended without its merge stands for its
// replacement (switchEnd). With poke, a card it files tells the human's
// inbox; filed says this call filed the card.
func (r *planning) openRulesSwitch(ctx context.Context, t kernel.Task, repo kernel.Repo, file string, rules []string, id string, poke bool) (k kernel.Task, filed bool, err error) {
	if k, ok, err := r.store.Task(ctx, id); err != nil || ok {
		if err != nil {
			return k, false, err
		}
		k, err = r.switchEnd(ctx, k)
		return k, false, err
	}
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil {
		return kernel.Task{}, false, err
	}
	if !ok {
		return kernel.Task{}, false, fmt.Errorf("no project has the repository %s", t.Repository)
	}
	fork, branch := r.forgejo.Fork(repo), sessionfacts.TaskBranch(kernel.Task{ID: id})
	main, err := r.forgejo.DefaultBranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return kernel.Task{}, false, err
	}
	pr, err := r.forgejo.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, fork, branch)
	if err != nil {
		return kernel.Task{}, false, err
	}
	if pr == nil {
		switch _, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch); {
		case errors.Is(err, kernel.ErrNotFound):
			if err := r.commitSwitch(ctx, t, repo, fork, branch, file, rules); err != nil {
				return kernel.Task{}, false, err
			}
		case err != nil:
			return kernel.Task{}, false, err
		}
		body := fmt.Sprintf("The plan #%d breaks these structure rules on purpose: %s. This pull request adds it to the list off of %s.", t.IssueNumber, strings.Join(rules, ", "), file)
		created, err := r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, RulesSwitchCard(planName(t), file, rules, 0).Title, body)
		if err != nil {
			return kernel.Task{}, false, err
		}
		pr = &created
	}
	b := RulesSwitchCard(planName(t), file, rules, pr.Number)
	k, _, err = FileFactoryPRTask(ctx, r.store, r.forgejo, r.cfg.Workflows, r.timeline, r.cfg.Policy().Document.Budget, p, b, nil, kernel.Task{
		ID: id, RiskClass: "standard", Objective: alerts.IssueObjective(b.Title, b.Body), SHA: main, Source: kernel.SourceRulesSwitch, Parent: t.ID,
	}, pr.Number, "")
	if err != nil {
		return kernel.Task{}, false, err
	}
	if poke {
		r.timeline.RecordRow(ctx, k.ID, kernel.EventCardFiled, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{
			"plan": t.ID, "poke": fmt.Sprintf("The plan %q switches off structure rules: %s.", planName(t), strings.Join(rules, ", "))})
	}
	return k, true, nil
}

// commitSwitch writes the file of the fork's main, synced with main just
// before, with plan root t under rules on a new branch of the bot's fork.
func (r *planning) commitSwitch(ctx context.Context, t kernel.Task, repo, fork kernel.Repo, branch, file string, rules []string) error {
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return err
	}
	if err := r.forgejo.SyncFork(ctx, fork); err != nil {
		return err
	}
	b, err := r.forgejo.FileAt(ctx, fork.Owner, fork.Name, kernel.MainBranch, file)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return err
	}
	next, err := codehealth.SwitchOff(b, t.ID, rules)
	if err != nil {
		return fmt.Errorf("%s on main: %w", file, err)
	}
	changes, err := r.forgejo.FileChanges(ctx, fork, kernel.MainBranch, map[string][]byte{file: next}, nil)
	if err != nil {
		return err
	}
	_, err = r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, kernel.MainBranch, branch, forge.Attribution{Role: kernel.SourceRulesSwitch, Task: t.ID},
		"Switch off "+strings.Join(rules, ", ")+" for plan #"+fmt.Sprint(t.IssueNumber), changes)
	return err
}

// auditID is the id of the audit card of plan root after n audits of it.
func auditID(root string, n int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("architecture audit %s %d", root, n)))
	return "t-" + hex.EncodeToString(sum[:6])
}

// rulesEnded is the one place that files a plan's audit. It runs at the
// end of plan root's rules: the plan closed (closePlan, CloseHeldPlan), its
// root failed, a revision dropped them, its audit's work ended without
// switching them on, or its switch merged after the plan's end
// (rulesEndOf). Each switch card of the plan that is still
// open closes. When main's rule file holds rules off for the plan, one
// card of the architect files on the direct track, below the plan's root,
// titled Architecture audit: and the plan's title: before its first
// session the architect audits the plan's end. A plan whose rules never
// reached main files no audit, nor does one whose audit's work is open.
// After rulesTries audits one card asks a human. A switch that merged and
// waits for its chain stays.
func (r *planning) rulesEnded(ctx context.Context, root kernel.Task) error {
	if RulesFileOf(r.cfg.Policy(), root.Repository) == "" {
		return nil
	}
	open, err := r.openSwitches(ctx, root.ID)
	if err != nil {
		return err
	}
	for _, sw := range open {
		if sw.Status == "merged" {
			continue
		}
		if err := CloseIssueAsFactory(ctx, r.store, r.forgejo, sw, fmt.Sprintf("The plan %q ended before this switch merged, so its rules stay on.", planName(root))); err != nil {
			return err
		}
	}
	held, err := r.heldOnMain(ctx, root)
	if err != nil || len(held) == 0 {
		return err
	}
	children, err := r.store.TasksByParent(ctx, root.ID)
	if err != nil {
		return err
	}
	audits := 0
	for _, k := range children {
		if !IsAuditCard(k) {
			continue
		}
		end, err := chainEnd(ctx, r.store, k, "")
		if err != nil || !kernel.Final(end.Status) {
			return err
		}
		audits++
	}
	if audits >= rulesTries {
		repo, err := kernel.SplitRepo(root.Repository)
		if err != nil {
			return err
		}
		file := RulesFileOf(r.cfg.Policy(), root.Repository)
		happened := fmt.Sprintf("The audit of the plan %q ended %d times, and these structure rules are still off for it: %s.", planName(root), audits, strings.Join(held, ", "))
		_, err = r.fileRulesStuck(ctx, root, repo, rulesSwitchID(root.ID, "audits"), RulesStuckQuestion(planName(root), happened,
			fmt.Sprintf("%s In %s, remove `%s` from every list under off, and remove a key whose list is then empty, as one commit on main, and say that you did it. Or file the work as a card.",
				happened, file, root.ID)))
		return err
	}
	p, ok, err := r.store.ProjectByRepository(ctx, root.Repository)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no project has the repository %s", root.Repository)
	}
	title := "Architecture audit: " + planName(root)
	b := brief.Text{Title: title, Body: fmt.Sprintf("The plan %q ended with structure rules off: %s. Before this card's first session the architect audits what the plan left, and its audit becomes this card's brief.",
		planName(root), strings.Join(held, ", "))}
	_, _, err = FileAgentTask(ctx, r.store, r.forgejo, r.cfg.Workflows, r.timeline, p, b, nil, kernel.Task{
		ID: auditID(root.ID, audits), RiskClass: "standard", Source: kernel.SourceArchitect, Parent: root.ID, Objective: alerts.IssueObjective(b.Title, b.Body),
		BudgetEUR: policy.CardBudget(r.cfg.Policy().Document.Budget, p.Budget, policy.TrackDirect, 0)})
	return err
}

// rulesTries is how often the factory writes a plan's switch, or files
// its audit, before a human gets the plan's rules.
const rulesTries = 3

// RulesStuckQuestion is the question of the human card of plan's rules,
// which the factory could not switch by itself: happened says what, info
// what the human does.
func RulesStuckQuestion(plan, happened, info string) cases.HumanQuestion {
	b := cases.SourceBriefs[kernel.SourceRulesStuck](cases.BriefFacts{Name: plan})
	return cases.HumanQuestion{Ask: b.Title, Why: b.Why, Info: info, Happened: happened, Choices: HumanDoneChoices,
		Waits: fmt.Sprintf("The structure rules of the plan %q wait for this card.", plan), Source: "factoryd"}
}

// fileRulesStuck files the human card id of plan root t's rules with q,
// once.
func (r *planning) fileRulesStuck(ctx context.Context, t kernel.Task, repo kernel.Repo, id string, q cases.HumanQuestion) (kernel.Task, error) {
	if k, ok, err := r.store.Task(ctx, id); err != nil || ok {
		return k, err
	}
	return EscalateToHuman(ctx, r.store, r.forgejo, repo, q, "factoryd", kernel.Task{ID: id, Source: kernel.SourceRulesStuck, Parent: t.ID})
}

// planRules are the structure rules plan root t switches off now: its
// newest revision's and those the architect switched off inside it.
func (r *planning) planRules(ctx context.Context, t kernel.Task) ([]string, error) {
	p, _, err := r.planAt(ctx, t.ID, 0)
	if err != nil {
		return nil, err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, err
	}
	var spec *plans.Spec
	if p != nil {
		spec = p.Spec
	}
	if s := withRules(spec, ArchitectRulesOf(tl)); s != nil {
		return s.RulesOff, nil
	}
	return nil, nil
}

// switchEnded runs when switch card sw ended failed or closed with
// reason: its replacement at plans.RetryID takes the cards that waited on
// it. A switch that no longer merges is written again from main as it is
// now, for the rules the plan still lacks, until the plan's switches
// ended rulesTries times. Then, or when a human closed it, one card asks
// a human for the plan's rules. A plan that holds its rules on main by
// now waits on nothing, and a plan that ended takes no replacement.
func (r *planning) switchEnded(ctx context.Context, sw kernel.Task, final, reason string) error {
	if k, ok, err := r.store.Task(ctx, plans.RetryID(sw.ID)); err != nil || ok {
		if err != nil {
			return err
		}
		return r.moveWaits(ctx, sw, k)
	}
	root, repo, err := r.Task(ctx, sw.Parent)
	if err != nil || kernel.Final(root.Status) {
		return err
	}
	file := RulesFileOf(r.cfg.Policy(), root.Repository)
	rules, err := r.planRules(ctx, root)
	if err != nil {
		return err
	}
	held, err := r.heldOnMain(ctx, root)
	if err != nil {
		return err
	}
	var missing []string
	if !slices.Contains(held, plans.RulesAll) {
		missing = slices.DeleteFunc(slices.Clone(rules), func(rule string) bool { return slices.Contains(held, rule) })
	}
	if len(missing) == 0 {
		return r.moveWaits(ctx, sw, kernel.Task{})
	}
	children, err := r.store.TasksByParent(ctx, root.ID)
	if err != nil {
		return err
	}
	ended := 0
	for _, k := range children {
		if k.Source == kernel.SourceRulesSwitch && (k.ID == sw.ID || k.Status == "failed" || k.Status == "closed") {
			ended++
		}
	}
	var next kernel.Task
	if final == "failed" && ended < rulesTries {
		next, _, err = r.openRulesSwitch(ctx, root, repo, file, missing, plans.RetryID(sw.ID), false)
	} else {
		happened := fmt.Sprintf("The switch of the plan %q ended %s: %s.", planName(root), final, strings.TrimSuffix(reason, "."))
		next, err = r.fileRulesStuck(ctx, root, repo, plans.RetryID(sw.ID), RulesStuckQuestion(planName(root), happened,
			fmt.Sprintf("%s The plan's cards wait until these structure rules are off for it: %s. In %s, add `%s` under each of them in the list off, as one commit on main, and say that you did it. Or close the plan.",
				happened, strings.Join(missing, ", "), file, root.ID)))
	}
	if err != nil {
		return err
	}
	return r.moveWaits(ctx, sw, next)
}

// moveWaits has the cards that wait on card from wait on card to
// instead, in the store and on their issues: on nothing for a to with no
// id.
func (r *planning) moveWaits(ctx context.Context, from, to kernel.Task) error {
	deps, err := r.store.Dependents(ctx, from.ID)
	if err != nil {
		return err
	}
	repo, err := kernel.SplitRepo(from.Repository)
	if err != nil {
		return err
	}
	for _, d := range deps {
		if to.ID != "" {
			if err := r.store.AddTaskDeps(ctx, d.TaskID, []string{to.ID}); err != nil {
				return err
			}
		}
		if err := r.store.RemoveTaskDeps(ctx, d.TaskID, []string{from.ID}); err != nil {
			return err
		}
		if d.Issue == 0 {
			continue
		}
		if to.IssueNumber != 0 {
			if err := r.forgejo.SetIssueDependency(ctx, repo, d.Issue, to.IssueNumber, false); err != nil {
				log.Printf("task %s: issue #%d on #%d: %s", d.TaskID, d.Issue, to.IssueNumber, MaskedErr(err))
			}
		}
		if err := r.forgejo.SetIssueDependency(ctx, repo, d.Issue, from.IssueNumber, true); err != nil {
			log.Printf("task %s: issue #%d no longer on #%d: %s", d.TaskID, d.Issue, from.IssueNumber, MaskedErr(err))
		}
	}
	return nil
}

// switchEnd is the live end of switch k: its replacements followed while
// one ended without its merge.
func (r *planning) switchEnd(ctx context.Context, k kernel.Task) (kernel.Task, error) {
	for range rulesTries + 1 {
		if !kernel.Final(k.Status) || k.Status == "done" {
			return k, nil
		}
		next, ok, err := r.store.Task(ctx, plans.RetryID(k.ID))
		if err != nil || !ok {
			return k, err
		}
		k = next
	}
	return k, nil
}

// rulesEndOf ends the rules of the plan that card t, which ended in state
// final, ends them for (rulesEnded): a plan root that failed, a switch that
// merged after its plan closed, and the end of the audit's work, failed or
// closed, with no card that carries it on. A plan root's done is no end:
// it files each revision's cards so.
func (r *planning) rulesEndOf(ctx context.Context, t kernel.Task, final string) error {
	switch {
	case t.Track == policy.TrackPlan && final == "failed":
		return r.rulesEnded(ctx, t)
	case t.Track == policy.TrackPlan:
		return nil
	case t.Source == kernel.SourceRulesSwitch && final == "done":
		root, _, err := r.Task(ctx, t.Parent)
		if err != nil {
			return err
		}
		if _, closed, err := r.store.PlanClosed(ctx, root.ID); err != nil || !closed && root.Status != "failed" {
			return err
		}
		return r.rulesEnded(ctx, root)
	case final != "failed" && final != "closed":
		return nil
	}
	audit, ok, err := auditOf(ctx, r.store, t)
	if err != nil || !ok {
		return err
	}
	if end, err := chainEnd(ctx, r.store, t, ""); err != nil || end.ID != t.ID {
		return err
	}
	root, _, err := r.Task(ctx, audit.Parent)
	if err != nil {
		return err
	}
	return r.rulesEnded(ctx, root)
}
