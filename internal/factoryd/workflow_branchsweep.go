package factoryd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// BranchRetention is how long a card's branch stays on the fork after the
// card ended without merging, for a refile to build on.
const BranchRetention = 30 * 24 * time.Hour

// SweepBranches deletes the factory/<id> branches on the bot's forks whose
// card ended BranchRetention ago or longer, and the salvage/<plan> branches
// of plans that closed (plan_closed) as long ago. Finish keeps the branch
// of a card whose work never merged. One project's error does not stop the
// others.
func (r *forgeRun) SweepBranches(ctx context.Context, now time.Time) error {
	var errs []error
	for name, p := range r.cfg.Policy().Tree.Projects {
		if err := r.sweepProjectBranches(ctx, p.Repository, now); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (r *forgeRun) sweepProjectBranches(ctx context.Context, repository string, now time.Time) error {
	repo, err := kernel.SplitRepo(repository)
	if err != nil {
		return err
	}
	fork := r.forgejo.Fork(repo)
	branches, err := forge.GetPages[struct{ Name string }](ctx, r.forgejo.Call, fmt.Sprintf("/api/v1/repos/%s/%s/branches?", fork.Owner, fork.Name))
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, b := range branches {
		outlived, err := r.branchOutlived(ctx, b.Name, now)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !outlived {
			continue
		}
		if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, b.Name); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// branchOutlived tells whether fork branch name has outlived
// BranchRetention: a card's factory/<id> since the card ended, a plan's
// salvage branches as salvageOutlived says.
func (r *forgeRun) branchOutlived(ctx context.Context, name string, now time.Time) (bool, error) {
	if rest, salvage := strings.CutPrefix(name, kernel.SalvageBranch("")); salvage {
		plan, _, _ := strings.Cut(rest, ".")
		return r.salvageOutlived(ctx, plan, now)
	}
	id, card := strings.CutPrefix(name, "factory/")
	if !card {
		return false, nil
	}
	t, found, err := r.store.Task(ctx, id)
	if err != nil || !found || !kernel.Final(t.Status) {
		return false, err
	}
	return t.FinishedAt != nil && now.Sub(*t.FinishedAt) >= BranchRetention, nil
}

// salvageOutlived tells whether plan closed and BranchRetention passed since,
// and since its last card ended: a stage that a closed plan left open ends its
// cards right after it saved their work.
func (r *forgeRun) salvageOutlived(ctx context.Context, plan string, now time.Time) (bool, error) {
	at, closed, err := r.store.PlanClosed(ctx, plan)
	if err != nil {
		return false, err
	}
	if !closed {
		p, _, err := r.store.Task(ctx, plan)
		if err != nil || p.Status != "closed" || p.FinishedAt == nil {
			return false, err
		}
		at = *p.FinishedAt
	}
	cards, err := r.store.PlanCards(ctx, plan)
	if err != nil {
		return false, err
	}
	for _, c := range cards {
		if c.FinishedAt != nil && c.FinishedAt.After(at) {
			at = *c.FinishedAt
		}
	}
	return now.Sub(at) >= BranchRetention, nil
}
