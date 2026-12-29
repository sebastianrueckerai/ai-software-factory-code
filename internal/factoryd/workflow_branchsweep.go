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
// salvage/<plan> since the plan closed.
func (r *forgeRun) branchOutlived(ctx context.Context, name string, now time.Time) (bool, error) {
	if plan, salvage := strings.CutPrefix(name, "salvage/"); salvage {
		at, closed, err := r.store.PlanClosed(ctx, plan)
		if err != nil || closed {
			return closed && now.Sub(at) >= BranchRetention, err
		}
		p, _, err := r.store.Task(ctx, plan)
		return p.Status == "closed" && p.FinishedAt != nil && now.Sub(*p.FinishedAt) >= BranchRetention, err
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
