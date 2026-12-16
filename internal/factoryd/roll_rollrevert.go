package factoryd

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"go.temporal.io/sdk/activity"
)

const (
	ActivityWatchRoll  = "WatchRoll"
	ActivityRevertRoll = "RevertRoll"
)

// rollWatchStrikes is how many reads in a row a smoke check must fail
// before the watch counts it: the factory's own pods restart in a roll.
const rollWatchStrikes = 2

// RollWatched is what a roll's watch time found. Why is empty when the
// roll held.
type RollWatched struct{ Why string }

// RollReverted is what the revert of a roll's merge came to: PR, the pull
// request that reverts it, and Why, what stands in the way when that pull
// request did not merge.
type RollReverted struct {
	PR  int64
	Why string
}

// WatchRoll is the watch time that follows a confirmed rollout: from the
// time it was confirmed until window passed, the smoke checks and the
// alerts of the factory's namespace. It answers at once what it finds.
func (r *roll) WatchRoll(ctx context.Context, taskID string, from time.Time, window time.Duration) (RollWatched, error) {
	until, strikes := from.Add(window), 0
	for {
		if why := r.rollSmoke(ctx); why != "" {
			if strikes++; strikes >= rollWatchStrikes {
				return RollWatched{Why: why}, nil
			}
		} else {
			strikes = 0
		}
		if r.Follow != nil && r.Follow.Alerts != nil {
			fired, err := platformAlertsSince(ctx, r.Follow.Alerts, []string{r.cfg.FactoryNamespace}, from)
			if err != nil {
				log.Printf("roll %s: watch: %v", taskID, err)
			} else if len(fired) > 0 {
				a := fired[0]
				return RollWatched{Why: fmt.Sprintf("the alert “%s” of namespace %s fired after the rollout: %s", a.Source, a.Detail["namespace"], a.Detail["summary"])}, nil
			}
		}
		now := time.Now()
		if !now.Before(until) {
			return RollWatched{}, nil
		}
		activity.RecordHeartbeat(ctx)
		if err := r.pause(ctx, min(rollPoll, until.Sub(now))); err != nil {
			return RollWatched{}, err
		}
	}
}

// rollSmoke is the factory's smoke check: why it does not answer, "" when
// the gateway answers its health path through its Service and the
// dependency probes pass. A model call is no part of it: a provider that
// has no credit is no fault of a roll.
func (r *roll) rollSmoke(ctx context.Context) string {
	if r.supervisor != nil && r.supervisor.GatewayURL != "" {
		if why := r.gatewayHealthy(ctx); why != "" {
			return why
		}
	}
	if r.Follow != nil && r.Follow.Probe != nil {
		if failing := r.Follow.Probe(ctx); len(failing) > 0 {
			return "a dependency does not answer: " + strings.Join(failing, "; ")
		}
	}
	return ""
}

func (r *roll) gatewayHealthy(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.supervisor.GatewayURL+"/healthz", nil) // #nosec G107 G704 -- the host is the configured GatewayURL
	if err != nil {
		return "the gateway's health request: " + err.Error()
	}
	hc := r.supervisor.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req) // #nosec G704 -- the host is the configured GatewayURL
	if err != nil {
		return "the gateway does not answer its health path: " + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("the gateway answers its health path with %d", resp.StatusCode)
	}
	return ""
}

// RevertRoll takes the merged pull request pr of the roll task back: the
// revert goes to a pull request of the bot, which is checked and merged.
// why, the roll's failure, is its text.
func (r *roll) RevertRoll(ctx context.Context, taskID string, pr int64, why string) (RollReverted, error) {
	_, repo, err := r.task(ctx, taskID)
	if err != nil {
		return RollReverted{}, err
	}
	rolled, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return RollReverted{}, err
	}
	if !rolled.Merged || rolled.MergeCommit == "" {
		return RollReverted{Why: fmt.Sprintf("pull request #%d is not merged, so there is no merge to revert", pr)}, nil
	}
	title := fmt.Sprintf("Revert the roll of pull request #%d", pr)
	body := fmt.Sprintf("The roll's merge %s did not hold: %s. This pull request reverts it, so main pins the previous images again.", textutil.ShortSHA(rolled.MergeCommit), why)
	state, stuck, err := r.landRevert(ctx, repo, rolled.MergeCommit, "factory/roll-revert-"+textutil.ShortSHA(rolled.MergeCommit), title, body, "roll", func(int64) {})
	if err != nil {
		return RollReverted{}, err
	}
	return RollReverted{PR: state.Number, Why: stuck}, nil
}

// platformAlertsSince are the alerts of namespaces that began at or after
// since and no one judged noise, firing now or resolved since: a firing a
// rollout's window held is a row without a card, and counts.
func platformAlertsSince(ctx context.Context, rows AlertRowReader, namespaces []string, since time.Time) ([]Alert, error) {
	all, err := rows.NewestAlertRows(ctx, AlertSigNoz, "")
	if err != nil {
		return nil, fmt.Errorf("alerts: %w", err)
	}
	var out []Alert
	for _, a := range all {
		ns, _ := a.Detail["namespace"].(string)
		at, _ := a.Detail["starts_at"].(string)
		start, err := time.Parse(time.RFC3339, at)
		if err == nil && slices.Contains(namespaces, ns) && !start.Before(since) && a.Verdict != VerdictNoise {
			out = append(out, a)
		}
	}
	return out, nil
}

// landRevert takes the merge commit of repo's main back by a pull request of
// the bot from branch, merges it as role and answers the merged pull request.
// A revert already on a pull request of that branch is not made again. Why
// says what stands in the way when the pull request did not merge.
func (r *roll) landRevert(ctx context.Context, repo kernel.Repo, commit, branch, title, body, role string, opened func(number int64)) (forge.PullRequestRef, string, error) {
	fork := r.forgejo.Fork(repo)
	pr, err := r.forgejo.FindPullRequestByHead(ctx, repo.Owner, repo.Name, kernel.MainBranch, fork, branch)
	if err != nil {
		return forge.PullRequestRef{}, "", err
	}
	switch {
	case pr != nil && pr.Merged:
		return *pr, "", nil
	case pr != nil && pr.State != "open":
		return *pr, fmt.Sprintf("pull request #%d was closed without a merge", pr.Number), nil
	}
	// the revert is made again and pushed over the branch, so the head that
	// is checked and merged is the one read right after the push
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return forge.PullRequestRef{}, "", err
	}
	conflict, err := groupRevertBranch(ctx, r.forgejo, repo, []string{commit}, "", false, branch)
	if err != nil {
		return forge.PullRequestRef{}, "", err
	}
	if conflict != "" {
		return forge.PullRequestRef{}, "the revert of " + textutil.ShortSHA(conflict) + " conflicts with main, which moved on since the merge", nil
	}
	head, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch)
	if err != nil {
		return forge.PullRequestRef{}, "", err
	}
	if pr == nil {
		created, err := r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, title, body)
		if err != nil {
			return forge.PullRequestRef{}, "", err
		}
		pr = &created
	}
	opened(pr.Number)
	if why := r.approveRevert(ctx, repo, *pr, title); why != "" {
		return *pr, why, nil
	}
	why := r.forgejo.LandPullRequest(ctx, repo, pr.Number, forge.Attribution{Role: role}, title, headVet(head))
	state, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr.Number)
	if err != nil {
		return forge.PullRequestRef{}, "", err
	}
	if !state.Merged {
		return state, cmp.Or(why, fmt.Sprintf("pull request #%d was closed without a merge", pr.Number)), nil
	}
	return state, "", nil
}

// approveRevert is the gate's approval of a revert's pull request when
// main's protection asks for approvals, which a bot merge does not carry.
// Why names what stands in the way, "" when the merge needs no more.
func (r *roll) approveRevert(ctx context.Context, repo kernel.Repo, pr forge.PullRequestRef, subject string) string {
	need, err := r.forgejo.RequiredApprovals(ctx, repo, kernel.MainBranch)
	if err != nil {
		return fmt.Sprintf("the protection of %s's main did not read, so pull request #%d waits: %s. Merge it by hand", repo, pr.Number, err.Error())
	}
	if need == 0 {
		return ""
	}
	p, ok, err := r.store.ProjectByRepository(ctx, repo.String())
	if err != nil {
		return "the project of " + repo.String() + " did not read: " + err.Error()
	}
	gate := r.forgejo.Access(p).Gate
	if !ok || gate == "" {
		return fmt.Sprintf("the factory holds no gate token for %s, so pull request #%d cannot be approved: its project file names none, or its registration has not run. Approve and merge it by hand", repo, pr.Number)
	}
	body := "The factory's own revert: " + subject
	if err := r.forgejo.ApprovePullRequest(ctx, gate, repo.Owner, repo.Name, pr.Number, pr.HeadSHA, body); err != nil {
		return fmt.Sprintf("the gate's approval of pull request #%d as %s failed: %s. Approve and merge it by hand", pr.Number, GateUser, err.Error())
	}
	return ""
}

// headVet refuses a pull request whose head is not the commit the pass
// pushed: a push to the branch after the checks ran would ride in with them.
func headVet(want string) func(forge.PullRequestRef) string {
	return func(pr forge.PullRequestRef) string {
		if pr.HeadSHA != want {
			return fmt.Sprintf("the head of pull request #%d is %s, and the pass pushed %s: a push since then is not checked", pr.Number, textutil.ShortSHA(pr.HeadSHA), textutil.ShortSHA(want))
		}
		return ""
	}
}
