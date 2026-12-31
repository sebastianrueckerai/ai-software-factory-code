package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"go.temporal.io/sdk/activity"
)

// RolloutChecks judge the factory after a rollout of its own or of a
// part's move: the platform alerts that fired since, and the dependency
// probes, whose one pass answers each failing probe with its error.
type RolloutChecks struct {
	Alerts AlertRowReader
	Probe  func(ctx context.Context) []string
}

// rollWatchStrikes is how many reads in a row a smoke check must fail
// before the watch counts it: the factory's own pods restart in a roll.
const rollWatchStrikes = 2

// WatchRoll is the watch time that follows a confirmed rollout: from the
// time it was confirmed until window passed, the smoke checks and the
// alerts of the factory's namespace first raised in that time
// (AwaitAlertJudgment, whose wait for the intake's judgment of a held
// firing outlasts the window). It answers at once what it finds; an alert
// row that does not read counts nothing.
func (r *roll) WatchRoll(ctx context.Context, taskID string, from time.Time, window time.Duration) (cases.RollWatched, error) {
	until, strikes := from.Add(window), 0
	namespaces := []string{r.cfg.FactoryNamespace}
	for {
		if why := r.rollSmoke(ctx); why != "" {
			if strikes++; strikes >= rollWatchStrikes {
				return cases.RollWatched{Why: why}, nil
			}
		} else {
			strikes = 0
		}
		if r.Rollout != nil && r.Rollout.Alerts != nil {
			counted, _, err := countedAlert(ctx, r.Rollout.Alerts, namespaces, from, until, false)
			if err != nil {
				log.Printf("roll %s: watch: %v", taskID, err)
			} else if counted != nil {
				return cases.RollWatched{Why: afterRollout(*counted)}, nil
			}
		}
		now := time.Now()
		if !now.Before(until) {
			break
		}
		activity.RecordHeartbeat(ctx)
		if err := Pause(ctx, min(RollPoll, until.Sub(now))); err != nil {
			return cases.RollWatched{}, err
		}
	}
	if r.Rollout == nil || r.Rollout.Alerts == nil {
		return cases.RollWatched{}, nil
	}
	counted, why, err := AwaitAlertJudgment(ctx, r.Rollout.Alerts, namespaces, from, until, false)
	if err != nil && ctx.Err() == nil {
		log.Printf("roll %s: watch: %v", taskID, err)
		return cases.RollWatched{}, nil
	}
	if counted != nil {
		why = afterRollout(*counted)
	}
	return cases.RollWatched{Why: why}, err
}

// afterRollout is why a, which counts against a rollout, fails it.
func afterRollout(a alerts.Alert) string {
	return fmt.Sprintf("the alert “%s” of namespace %s fired after the rollout: %s", a.Source, a.Detail["namespace"], a.Detail["summary"])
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
	if r.Rollout != nil && r.Rollout.Probe != nil {
		if failing := r.Rollout.Probe(ctx); len(failing) > 0 {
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
// revert goes to a pull request of the bot, which is checked and merged as
// factory-merge, which merged the roll. why, the roll's failure, is its
// text.
func (r *roll) RevertRoll(ctx context.Context, taskID string, pr int64, why string) (cases.RollReverted, error) {
	defer beatUntilDone(ctx, "revert")()
	_, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return cases.RollReverted{}, err
	}
	rolled, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return cases.RollReverted{}, err
	}
	if !rolled.Merged || rolled.MergeCommit == "" {
		return cases.RollReverted{Why: fmt.Sprintf("pull request #%d is not merged, so there is no merge to revert", pr)}, nil
	}
	p, ok, err := r.store.ProjectByRepository(ctx, repo.String())
	if err != nil {
		return cases.RollReverted{}, err
	}
	token := r.forgejo.Access(p).Merge
	if !ok || token == "" {
		return cases.RollReverted{Why: "the factory holds no merge token for " + repo.String() + ": its project file names none, or its registration has not run"}, nil
	}
	title := fmt.Sprintf("Revert the roll of pull request #%d", pr)
	body := fmt.Sprintf("The roll's merge %s did not hold: %s. This pull request reverts it, so main pins the previous images again.", textutil.ShortSHA(rolled.MergeCommit), why)
	state, stuck, err := LandRevert(ctx, r.forgejo, r.forgejo.As(gateresults.MergeUser, token), r.store, repo, rolled.MergeCommit, RevertBranch(kernel.SourceRoll, rolled.MergeCommit), title, body, "roll", func(int64) {})
	if err != nil {
		return cases.RollReverted{}, err
	}
	return cases.RollReverted{PR: state.Number, Why: stuck}, nil
}

// RevertBranch is the fork's branch of the revert of merge, the merge of a
// roll or of a part's move by the source of its card.
func RevertBranch(source, merge string) string {
	if source == kernel.SourcePart {
		return "factory/part-return-" + textutil.ShortSHA(merge)
	}
	return "factory/roll-revert-" + textutil.ShortSHA(merge)
}

// KeepRoll closes pull request pr, the revert of the task's merge, a roll's or
// a part's move, and deletes its branch, as a human chose to keep the change.
// pr is 0 when the revert opened none or broke off before it could name it, so
// it is looked up by its branch. Why says what stands in the way, "" once the
// change is kept.
func (r *roll) KeepRoll(ctx context.Context, taskID string, pr int64) (string, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return "", err
	}
	fork := r.forgejo.Fork(repo)
	if pr == 0 && t.PRNumber != 0 {
		merged, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
		if errors.Is(err, kernel.ErrNotFound) { // a Forgejo restored from before the merge
			return "", nil
		}
		if err != nil {
			return "", err
		}
		revert, err := r.forgejo.FindPullRequestByHead(ctx, repo.Owner, repo.Name, kernel.MainBranch, fork, RevertBranch(t.Source, merged.MergeCommit))
		if err != nil {
			return "", err
		}
		if revert != nil {
			pr = revert.Number
		}
	}
	if pr == 0 {
		return "", nil
	}
	state, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	switch {
	case err != nil:
		return "", err
	case state.Merged:
		return fmt.Sprintf("pull request #%d merged meanwhile, so main pins the previous images again: Merge the revert waits for them to run", pr), nil
	case state.State == "open":
		if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, pr, "A human kept the change, so this revert closes without a merge."); err != nil {
			return "", err
		}
		if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, pr); err != nil {
			return "", err
		}
		r.stopClosedPullRequest(ctx, repo, taskID, state)
	}
	if state.HeadRepo != fork.String() {
		return "", nil
	}
	return "", r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, state.Head)
}

// AlertRowReader reads the newest alerts row of kind of each fingerprint
// whose detail names namespace (PGStore.NewestAlertRows).
type AlertRowReader interface {
	NewestAlertRows(ctx context.Context, kind, namespace string) ([]alerts.Alert, error)
}

// PlatformAlertsSince are the alerts of namespaces first raised from since
// until before until that no one judged noise, firing now or resolved
// since, but one that judges no change (alerts.Alert.JudgesNoChange): an alert raised before
// since fired before the change judged, and a later firing of it never
// counts against it. An event that the alert intake put on the card of one
// raised before since, as the next failed run of the same CronJob, is such a
// later firing.
func PlatformAlertsSince(ctx context.Context, rows AlertRowReader, namespaces []string, since, until time.Time) ([]alerts.Alert, error) {
	all, err := rows.NewestAlertRows(ctx, alerts.AlertSigNoz, "")
	if err != nil {
		return nil, fmt.Errorf("alerts: %w", err)
	}
	before := map[string]bool{}
	for _, a := range all {
		if a.RaisedAt.Before(since) && a.Detail["issue"] != nil {
			before[a.TaskID] = true
		}
	}
	var out []alerts.Alert
	for _, a := range all {
		if a.Event() && before[a.TaskID] {
			continue
		}
		ns, _ := a.Detail["namespace"].(string)
		if slices.Contains(namespaces, ns) && !a.RaisedAt.Before(since) && a.RaisedAt.Before(until) && a.Verdict != alerts.VerdictNoise && !a.JudgesNoChange() {
			out = append(out, a)
		}
	}
	return out, nil
}

// countedAlert is the first of the PlatformAlertsSince alerts that counts
// against a rollout, nil for none, and held the firings among them that the
// alert intake has not judged yet (alerts.Alert.Held): they count once it files
// them and never once it judges them noise. One that a part's move holds is that
// move's, and never counts against a rollout.
//
// move asks for the move of a part. Its window holds an alert on a condition
// until the move is over, so that one never waits here: it counts while it
// fires. Only an event waits for the intake, whose word on it asks for no end of
// the move. One whose card the intake closed again, its cause gone, counts not.
func countedAlert(ctx context.Context, rows AlertRowReader, namespaces []string, since, until time.Time, move bool) (counted *alerts.Alert, held []alerts.Alert, err error) {
	fired, err := PlatformAlertsSince(ctx, rows, namespaces, since, until)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range fired {
		waits := a.Held()
		if move {
			if _, fires := FiringSince(a); !a.Event() && !fires || a.Event() && a.Detail["closed"] == "cleared" {
				continue
			}
			waits = a.Event() && a.Verdict == "" && a.Detail["issue"] == nil
		}
		if !waits {
			return &a, nil, nil
		}
		if a.Detail["part_move"] == nil {
			held = append(held, a)
		}
	}
	return nil, held, nil
}

// AwaitAlertJudgment is the first alert of namespaces first raised from
// since until before until that counts against a rollout, or with move against
// the move of a part, nil when none does, once the alert intake judged every
// held firing among them (countedAlert). It reads again every RollPoll until
// then, the newest alerts.Alert.JudgedBy at the latest, when stuck names the
// firing still held.
func AwaitAlertJudgment(ctx context.Context, rows AlertRowReader, namespaces []string, since, until time.Time, move bool) (counted *alerts.Alert, stuck string, err error) {
	for {
		counted, held, err := countedAlert(ctx, rows, namespaces, since, until, move)
		if err != nil || counted != nil || len(held) == 0 {
			return counted, "", err
		}
		newest := slices.MaxFunc(held, func(a, b alerts.Alert) int { return a.JudgedBy().Compare(b.JudgedBy()) })
		if now := time.Now(); !now.Before(newest.JudgedBy()) {
			return nil, fmt.Sprintf("the alert “%s” of namespace %s, raised at %s, is still held at %s: the alert intake neither filed it nor judged it noise",
				newest.Source, newest.Detail["namespace"], alerts.Stamp(newest.RaisedAt), alerts.Stamp(now)), nil
		}
		activity.RecordHeartbeat(ctx)
		if err := Pause(ctx, RollPoll); err != nil {
			return nil, "", err
		}
	}
}

// LandRevert takes the merge commit of repo's main back by a pull request of
// the bot on f from branch, merges it on merger, the account that merged
// the commit, as role and answers the merged pull request; projects finds
// the project whose approvals main asks for.
// A revert already on a pull request of that branch is not made again. Why
// says what stands in the way when the pull request did not merge.
func LandRevert(ctx context.Context, f, merger *forge.Forgejo, projects interface {
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
}, repo kernel.Repo, commit, branch, title, body, role string, opened func(number int64)) (forge.PullRequestRef, string, error) {
	fork := f.Fork(repo)
	pr, err := f.FindPullRequestByHead(ctx, repo.Owner, repo.Name, kernel.MainBranch, fork, branch)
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
	if err := f.EnsureFork(ctx, repo); err != nil {
		return forge.PullRequestRef{}, "", err
	}
	conflict, err := GroupRevertBranch(ctx, f, repo, []string{commit}, "", false, branch)
	if err != nil {
		return forge.PullRequestRef{}, "", err
	}
	if conflict != "" {
		if pr == nil {
			pr = &forge.PullRequestRef{}
		}
		return *pr, "the revert of " + textutil.ShortSHA(conflict) + " conflicts with main, which moved on since the merge", nil
	}
	head, err := f.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch)
	if err != nil {
		return forge.PullRequestRef{}, "", err
	}
	if pr == nil {
		created, err := f.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, title, body)
		if err != nil {
			return forge.PullRequestRef{}, "", err
		}
		pr = &created
	}
	opened(pr.Number)
	// a pull request found before the push names the head it had then
	pr.HeadSHA = head
	if why, err := approveRevert(ctx, f, projects, repo, *pr, title); err != nil || why != "" {
		return *pr, why, err
	}
	why := merger.LandPullRequest(ctx, repo, pr.Number, forge.Attribution{Role: role}, title, HeadVet(head))
	state, err := f.PullRequestState(ctx, repo.Owner, repo.Name, pr.Number)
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
// Why names what stands in the way, "" when the merge needs no more; the
// error is a Forgejo or a database that is away.
func approveRevert(ctx context.Context, f *forge.Forgejo, projects interface {
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
}, repo kernel.Repo, pr forge.PullRequestRef, subject string) (string, error) {
	need, err := f.RequiredApprovals(ctx, repo, kernel.MainBranch)
	switch {
	case forge.Away(err):
		return "", err
	case err != nil:
		return fmt.Sprintf("the protection of %s's main did not read, so pull request #%d waits: %s. Merge it by hand", repo, pr.Number, err.Error()), nil
	case need == 0:
		return "", nil
	}
	p, ok, err := projects.ProjectByRepository(ctx, repo.String())
	if err != nil {
		return "", fmt.Errorf("the project of %s: %w", repo, err)
	}
	gate := f.Access(p).Gate
	if !ok || gate == "" {
		return fmt.Sprintf("the factory holds no gate token for %s, so pull request #%d cannot be approved: its project file names none, or its registration has not run. Approve and merge it by hand", repo, pr.Number), nil
	}
	body := "The factory's own revert: " + subject
	// Forgejo copies a push to the fork into repo a moment later and answers 500
	// until then. Another attempt pushes a new head, so the wait is here.
	err = forge.UntilBack(ctx, func() error {
		return f.ApprovePullRequest(ctx, gate, repo.Owner, repo.Name, pr.Number, pr.HeadSHA, body)
	})
	if forge.Away(err) {
		return "", err
	} else if err != nil {
		return fmt.Sprintf("the gate's approval of pull request #%d as %s failed: %s. Approve and merge it by hand", pr.Number, GateUser, err.Error()), nil
	}
	return "", nil
}

// HeadVet refuses a pull request whose head is not the commit the pass
// pushed: a push to the branch after the checks ran would ride in with them.
func HeadVet(want string) func(forge.PullRequestRef) string {
	return func(pr forge.PullRequestRef) string {
		if pr.HeadSHA != want {
			return fmt.Sprintf("the head of pull request #%d is %s, and the pass pushed %s: a push since then is not checked", pr.Number, textutil.ShortSHA(pr.HeadSHA), textutil.ShortSHA(want))
		}
		return ""
	}
}
