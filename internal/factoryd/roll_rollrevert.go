package factoryd

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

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
