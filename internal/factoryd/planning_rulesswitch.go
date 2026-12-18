package factoryd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
	sw, filed, err := r.openRulesSwitch(ctx, t, repo, file, missing, fmt.Sprintf("revision %d", revision))
	if err != nil {
		return nil, err
	}
	if filed {
		r.timeline.RecordRow(ctx, sw.ID, kernel.EventCardFiled, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{
			"plan": t.ID, "poke": fmt.Sprintf("The plan %q switches off structure rules: %s.", planName(t), p.Spec.RulesOffLine())})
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
// list of file under rules, from main's file, and files its card through
// FileFactoryPRTask: no model takes part. The card's id comes from t and
// key, so a retry finds the card, the pull request or the branch it left;
// filed says this call filed the card.
func (r *planning) openRulesSwitch(ctx context.Context, t kernel.Task, repo kernel.Repo, file string, rules []string, key string) (k kernel.Task, filed bool, err error) {
	id := rulesSwitchID(t.ID, key)
	if k, ok, err := r.store.Task(ctx, id); err != nil || ok {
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
	return k, err == nil, err
}

// commitSwitch writes main's file with plan root t under rules on a new
// branch of the bot's fork.
func (r *planning) commitSwitch(ctx context.Context, t kernel.Task, repo, fork kernel.Repo, branch, file string, rules []string) error {
	b, err := r.forgejo.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, file)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return err
	}
	next, err := codehealth.SwitchOff(b, t.ID, rules)
	if err != nil {
		return fmt.Errorf("%s on main: %w", file, err)
	}
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return err
	}
	if err := r.forgejo.SyncFork(ctx, fork); err != nil {
		return err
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

// rulesEnded runs at the end of plan root's rules: the plan ended done or
// closed, or a revision dropped them. Each switch card of the plan that is
// still open closes. When main's rule file holds rules off for the plan,
// one card of the architect files on the direct track, below the plan's
// root, titled Architecture audit: and the plan's title: before its first
// session the architect audits the plan's end. A plan whose rules never
// reached main files no audit, nor does one whose audit is open. A
// switch that merged and waits for its chain stays.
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
		if !kernel.Final(k.Status) {
			return nil
		}
		audits++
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
